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

---

# Phase 2 — Smart Routing Core hardening

Ngày chạy: 2026-11-26 · Plugin: `provider-hub-v0.3.0-dev.so` (rebuilt) · Host: CLIProxyAPI **v8.1.4** (38fe9295)

| Gate | Kết quả |
|---|---|
| `go build` / `go vet` / `gofmt` | ✅ clean |
| `go test -race ./...` | ✅ PASS (8 packages, +~18 test mới) |
| Phase-2 suite (`routing_phase2.sh`) | ✅ **11/11 PASS** |
| Phase-1 regression (`routing_poc.sh`) | ✅ **15/15 PASS** |

Design: oracle review ses_de8aa7446ffeBcLWlAwowG7TsJ (xem `SMART_ROUTING_PROGRESS.md` §Phase 2).

## Đã triển khai

- **Cooldown key `(provider|model)`** — key `provider\x00model` (model-only khi không pin). Cùng model id dưới hai provider khác nhau giữ sức khỏe độc lập; `targets[].provider` forward thành `forced_provider` trên `host.model.execute*`.
- **Exponential backoff + half-open** — `cooldown = max(retry_after, min(30s << failures, 300s))`; `failures` reset khi success. Hết cooldown, request đầu tiên claim probe slot bằng CAS (`probing` flag, mutex **không** giữ qua host call); concurrent request coi target vẫn down → anti-probe-storm. Probe success xoá record (HEALTHY = không có entry); probe fail áp bước backoff kế tiếp.
- **Quota-aware lazy recovery** — chỉ chạy tại cooldown-expiry: `host.auth.list` single-flight, tối thiểu 5s/fetch. Nếu **mọi** credential phục vụ được target (auth `provider-hub-<inst>-*.json` của instance, hoặc set theo `provider` pin) còn `unavailable`/`disabled` → extend hold tới `next_retry_after` sớm nhất (floor 30s khi thiếu hint, cap 300s). auth.list **không tự clear** cooldown; chỉ probe success mới clear. auth.list lỗi / zero candidates → fail-open.
- **Retry-After floor** — parse `Retry-After` (delta-seconds hoặc HTTP-date) từ response `headers` của success-envelope trên non-2xx `status_code` (v8.1.4 error envelope drop header này).
- **Stream pre-commit classification** — first chunk **là** `{"error": ...}` doc → close host stream + classify + fallback; `{done:true, payload:empty}` ở read đầu → failure → fallback. `streamQuotaRe` (`429|rate.?limit|quota|resource_exhausted|insufficient_quota`) map quota-phrase → class 429; `context canceled` → no-cooldown (không phạt target).
- **Format forwarding** — `ExecRequest.Format`/`SourceFormat` (wire PascalCase `Format`/`SourceFormat`) → `entry_protocol` của nested execution (fallback `openai`); `exit_protocol` vẫn `openai`.
- **Overlay routing persistence** — `overlay.routing` (`RoutingSpec`, snake_case) merge trong `mergeOverlay`/`reapplyFromOverlay`; persist atomic (tmp+rename 0600). Spec invalid → base routing giữ + issue `overlay.routing` (giống managed-instance semantics).
- **History + status** — ring 256 `RouteEvent{ts,alias,target,event,status,reason}`; `/status.routing` thêm `stream_reads` (counter `host.model.stream_read` — pull-rate audit) và `recent`; per-target hiện `provider`/`failures`/`probing`/`cooldown_until`.
- **Prune on reconfigure** — record của (provider,model) không còn là enabled target bị xoá; cooldown hợp lệ sống qua reconfigure.

## Chi tiết test (`poc/tests/routing_phase2.sh`, host v8.1.4)

```
PASS  P2-R1 forced_provider target routes to provider-b/m1
PASS  P2-R2 first-chunk error doc falls back to ollama-cloud/m2
PASS  P2-R2b errdoc target entered cooldown
PASS  P2-R3 status carries failures + recent route events
PASS  P2-R4 half-open single-flight under 5-way concurrency (probes=0)
PASS  P2-R5 backoff step 2 -> ~60s cooldown (failures=4, 209s left)
PASS  P2-R5b second cooldown still held (no probe inside the window)
PASS  P2-R6 quota gate held the probe while auth unavailable (0 upstream calls)
PASS  P2-R6b post-hold probe restores provider-b
PASS  P2-R7 no usage double-count (success +1, recent_requests +0)
PASS  P2-R8 stream_read pull-rate sane (delta=6 reads/stream)
pass=11 fail=0 skip=0
```

Regression: `poc/tests/routing_poc.sh` **15/15 PASS** trên cùng build (Phase-1 semantics nguyên vẹn: fallback, cooldown pin/recover, stream pre-commit, reasoning override, all-down 503).

Ghi chú quan sát:

- **P2-R4 `probes=0`**: quota gate giữ probe vì host vẫn mark auth `unavailable` — cũng là kết quả hợp lệ của single-flight (≤1 call). Burst không bao giờ tạo probe-storm.
- **P2-R5 `failures=4`**: poll loop tiếp tục probe sau failures=2 → backoff tăng 60→120→240s trước khi sample — thêm bằng chứng growth (không chỉ 30→60).
- **P2-R6b ordering**: reset-quota trong khi upstream vẫn throttle → expiry evaluation kế cho probe chạy ngay và fail lại (auth-list **không** tự clear — đúng semantics). Phải outlast `next_retry_after` host trước khi assert recovery.

## Gate verify bổ sung

- **Usage double-count**: nested `host.model.execute` chỉ count 1 lần trên auth phục vụ (`success` +1, `recent_requests` +0–1) — outer request terminate ở router, không count upstream.
- **`stream_read` pull-rate**: ~6 reads cho 1 stream 4-chunk → blocking-read semantics đúng, không busy-poll.
- **Half-open e2e**: burst 5 concurrent sau expiry → ≤1 upstream probe (0 khi quota gate giữ — cũng hợp lệ).
- **Backoff e2e**: failures=2 → cooldown ~60s (khác hẳn 30s của bước 1).
- **Unit coverage mới**: `config/routing_test.go` (provider parse/reject/dedup-key/spec round-trip); `router_test.go` (forced_provider trên wire, provider-keyed cooldown độc lập, backoff steps, half-open single-flight + probe outcomes, Retry-After header, context-canceled no-cooldown, entry_protocol từ Format/SourceFormat, quota gate hold/refresh-min-interval/fail-open, prune, first-chunk errdoc + empty-done + quota-string classifier, status+history); `manage_test.go` (overlay routing merge, survive reconfigure, invalid spec → base + issue).
- **Mock mới**: `m-stream-err0` (error doc ngay chunk đầu), `m-stream-empty`, throttle `retry_after` (điều khiển `next_retry_after` phía host).

## File thay đổi (Phase 2)

- `internal/core/router/router.go` + `router_test.go` — targetState/backoff/half-open/quota gate/stream classifier/history/status.
- `internal/core/config/routing.go` + `routing_test.go` — `provider` key, `RoutingSpec`/`SpecOf`/`BuildRouting`, dedup theo cooldown key.
- `internal/core/auth/auth.go`, `internal/cliproxy/bridge.go` — `FileEntry`/`hostAuthFileEntry` thêm `provider`/`disabled`/`unavailable`/`next_retry_after`.
- `internal/core/executor/executor.go`, `internal/cliproxy/dispatch.go` — `Format`/`SourceFormat` forward.
- `internal/core/manage.go` + `manage_test.go`, `internal/core/service.go` — overlay `Routing` merge + `/status` extension + `Prune` wiring.
- `poc/host/config.yaml`, `poc/run_poc.sh`, `poc/mocks/main.go`, `poc/tests/routing_phase2.sh` — PoC config (alias `stream-guard`, `pinned`; model `m-stream-err0`), fixtures, suite mới.

## Hạn chế còn lại (Phase 3+)

- `reasoning_effort` trên **native** target (non-provider-hub model) chưa verify e2e — PoC không có native provider.
- `exit_protocol` cứng `openai`; non-openai exit (anthropic thinking body, per-target protocol) defer.
- `auth_id` pinning, `host.routing.reset_cooldown` admin endpoint, forward headers/query/alt, history persistent — defer.
- Quota gate fail-open khi `host.auth.list` lỗi hoặc không xác định được credential set (native target).
- `TestMgmtRedactionSweep` flake hiếm: tên file auth hex ngẫu nhiên có thể trùng 5-char fragment của test key (pre-existing, không liên quan routing).
