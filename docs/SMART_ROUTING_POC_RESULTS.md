# SMART ROUTING — Phase 1 PoC Results

Ngày chạy: 2026-11-26 · Plugin: `provider-hub-v0.3.0-dev.so` · Host: CLIProxyAPI **v8.1.4** (38fe9295) · Go 1.27.3

## Kết quả tổng quan

| Gate | Kết quả |
|---|---|
| Build `.so` (không đụng v0.2.4) | ✅ `provider-hub-v0.3.0-dev.so` (13.5 MB) |
| `go build ./...` / `go vet ./...` | ✅ clean |
| `go test -race ./...` | ✅ toàn bộ PASS (8 packages) |
| Routing PoC suite (`poc/tests/routing_poc.sh`) | ✅ **15/15 PASS** trên host v8.1.4 |
| Regression suite (`poc/tests/integration.sh`) | ✅ 104/106 — 1 fail T17m1 + 1 flake T17e, cả hai là fixture stateful của mock `cc-pause` trên :9903, không liên quan routing (xem §5) |

## Kiến trúc đã triển khai (Phương án B)

- Virtual alias publish qua `model.for_auth` dưới mọi instance đang bật: `<instance>/smart/<alias>`. Không dùng `model_router` capability (v8.1.4 không static-register auth_provider → `model.route` không khả dụng trên production).
- `Service.Execute`/`ExecuteStream` dispatch `*/smart/*` sang `internal/core/router`; mọi model khác đi đường executor upstream như cũ.
- Router gọi `host.model.execute` / `execute_stream` / `stream_read` / `stream_close` (wire snake_case, `host_callback_id` echo lại) với `entry_protocol=exit_protocol="openai"`; `path` forward từ `request_path` metadata.
- **Binding check tái sử dụng** `executor.CheckBinding` (tách từ `Prepare`) — credential vẫn bị gate instance/key/sig trước khi route.
- Fallback: 429 → cooldown `max(retry_after_seconds, 30s)`; 5xx/408/transport/stream-read error → 30s; 4xx khác → trả lỗi ngay (không fallback); cạn target → `all_targets_unavailable` 503 retryable.
- Stream: fallback chỉ **trước chunk đầu** (open fail hoặc first-read error → close host stream, cooldown, thử target sau); sau chunk đầu thì commit, lỗi giữa chừng → emit error doc + close error; `defer stream_close`.
- Cooldown state in-memory trong `router.Router` (per target model id), lộ ra `/status` qua `statusPayload.routing`.
- `reasoning` của target → `body.reasoning_effort` trước khi forward; response `model` rewrite về alias public.

## Phát hiện quan trọng trong PoC (root cause đã fix)

**`reasoning_effort` bị host strip cho model không khai báo `Thinking`.**
Luồng `prepareExecutorCall` (internal/pluginhost) gọi `thinking.ApplyThinkingWithModelInfoDoc`: khi published `ModelInfo.Thinking == nil` và body có reasoning config → `stripThinkingFieldsDoc` xoá `reasoning_effort`/`reasoning` (openai). Target `provider-b/m1` publish không capability → override bị nuốt trước khi tới plugin executor.
**Fix**: `catalog.ForAuth` khai báo `Thinking{Levels:[none minimal low medium high xhigh max], DynamicAllowed:true}` cho (a) virtual aliases và (b) upstream model nào là target có `reasoning` trong `routing.virtual-models`. Đã verify `reasoning_effort: "low"/"high"` tới mock upstream (R3/R4b).

## Chi tiết test (host v8.1.4, plugin v0.3.0-dev)

```
PASS  R1 publish ollama-cloud/smart/coding-auto
PASS  R1 publish provider-b/smart/coding-auto
PASS  R2 happy path routes to provider-b/m1
PASS  R2b response model is the public alias
PASS  R3 reasoning_effort=low forwarded to provider-b
PASS  R4 429 on provider-b falls back to ollama-cloud/m2
PASS  R4b fallback target carries reasoning_effort=high
PASS  R5 cooldown skips provider-b entirely
PASS  R6 cooldown persists past upstream recovery (<30s)
PASS  R7 cooldown expiry returns traffic to provider-b
PASS  R8 streaming via alias returns chunks
PASS  R9 stream open 429 falls back to ollama-cloud/m2
PASS  R10 all targets down -> retryable 503
PASS  R11 unknown alias rejected (status=400)
PASS  R12 nested host.model.execute re-enters provider-hub executor cleanly
```

Ghi chú:
- R11: host trả **400** (`model_not_found` tại provider resolution) trước khi tới plugin — alias lạ chưa từng publish thì host tự chặn; guard phía plugin (`model_not_found` 404) là defense-in-depth cho alias đã publish rồi bị tắt/xoá.
- Cooldown thực tế luôn **30s**: v8.1.4 không propagate `Retry-After` header qua error envelope (`modelExecutionError` chỉ giữ http_status); `retry_after_seconds` chỉ được tôn trọng khi host phát nó (hiếm). Recovery test ngủ 33s (R6/R7) là đúng contract hiện tại.
- R12 chứng minh nested target là provider-hub model (`ollama-cloud/m2`) re-enter executor của mình sạch sẽ — `SkipRouterPluginID` chỉ skip router capability, không skip executor.

## Unit coverage mới

- `internal/core/config/routing_test.go`: parse, defaults, reject (nested smart target, alias/instance/model collision, charset, reasoning), duplicate-target warning.
- `internal/core/router/router_test.go`: non-virtual passthrough, binding error, disabled routing/alias, prefix mismatch, success + wire-schema assert, 429 fallback + cooldown pinning, fatal 4xx, all-down 503, non-2xx envelope result, stream success/open-fallback/first-chunk fallback/post-commit error/all-down.
- `internal/core/routing_test.go`: `model.for_auth` publish alias, end-to-end `Service.Execute` qua `ModelCaller`, nil-caller `upstream_unavailable`, config reject ở service boundary.

## File thay đổi

- `internal/core/config/{config,routing}.go` + `routing_test.go` — schema `routing.virtual-models`, validation.
- `internal/core/upstream/{errors,host}.go` — `HostError` typed + `MethodHostModel*` canonical.
- `internal/cliproxy/{wire,bridge}.go` — constants alias, `EnvelopeError` + `retry_after_seconds`/`credential_scoped`, `Call` trả `*HostError`, `HostBridge.ModelCaller()`.
- `internal/core/types.go` + `service_test.go` + `cmd/hub-smoke` — `Host.ModelCaller()`.
- `internal/core/executor/{executor,stream}.go` — tách `CheckBinding`, export `RewriteChunkModel`.
- `internal/core/router/router.go` + `router_test.go` — router Phase 1.
- `internal/core/{service,models,manage}.go` + `catalog/catalog.go` — wiring, publish alias + Thinking declaration, `/status.routing`.
- `poc/host/config.yaml` + `poc/tests/routing_poc.sh` — PoC config + acceptance suite.
- `provider-hub-v0.3.0-dev.so` — build artifact.

## Còn lại / hạn chế đã biết (Phase 2+)

- Cooldown không đọc được upstream `Retry-After` (host không forward trên error path) → cố định 30s.
- Mid-stream error (sau commit) không có status → transient; không fallback được nữa (đúng spec).
- Alias `smart/<x>` chỉ resolvable khi `routing.virtual-models.<x>` configured; discovered upstream model tên `smart/*` sẽ bị router chặn trước (đã cấm qua validation cho alias trùng models[]; discovered names không thể cấm — ghi nhận).
- `hub-smoke`/test ngoài host: `ModelCaller()` nil → smart path trả `upstream_unavailable` (đúng).
- T17m1/T17e flake: fixture `cc-pause` per-threadId trên mock :9903 giữ state giữa các lần chạy integration.sh; không liên quan routing.
