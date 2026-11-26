# SMART ROUTING — Plan (v0.3.0)

> Trạng thái: draft, cập nhật sau Phase 0/1. Mục tiêu: Virtual Model Alias → priority fallback có reasoning override, quota-aware cooldown/recovery, quản lý qua Management UI.

## Baseline (ghi nhận Phase 0)

- Repo: `main` @ `1e7f4fa`, version v0.2.4.
- Go toolchain: `~/.local/go/bin` (go1.27.3; go.mod yêu cầu 1.26).
- Baseline test: `go test -race ./...` → **PASS** (exit 0, all packages ok) — log: `/tmp/opencode/baseline-test.log`.
- Build: `make build` → `provider-hub-v0.2.4.so` (c-shared).
- Host tham chiếu: CLIProxyAPI **v8.0.35** (module `github.com/router-for-me/CLIProxyAPI/v8`), ABI v1, schema v6.
- SDK research gốc: `docs/research/RESEARCH-SDK.md` (đầy đủ, file:line đã xác minh).

## Hướng tích hợp — QUYẾT ĐỊNH (Phase 0, có evidence)

**Host production = v8.1.4** (`eceasy/cli-proxy-api:latest`, docker `cli-proxy-api`, port 8317; plugin provider-hub-v0.2.4.so đang chạy, instance `commandcode`).

**Kiến trúc: Phương án B — một plugin duy nhất (provider-hub)**, KHÔNG plugin router riêng, KHÔNG `model_router` capability:

- **Lý do**: v8.1.4 regression — plugin có `auth_provider` chỉ static-register khi `scope=static` thuần (`adapters.go` v8.1.4), → provider-hub (auth_provider + `scope=oauth`) không thể làm `model.route` target self/executor. `model.for_auth` là đường duy nhất hoạt động cả v8.0.35 lẫn v8.1.4, và giữ đúng yêu cầu "tích hợp vào plugin hiện tại". Phương án A (plugin .so riêng) vi phạm spec và chết khi auth phụ thuộc.
- **Publish virtual model**: `model.for_auth`/`catalog.ForAuth` trả thêm virtual alias (ví dụ `smart/coding-auto`) trên mọi auth của provider-hub → `/v1/models` có alias; request đi conductor bình thường tới executor.
- **Route**: `executor.execute{,_stream}` phân nhánh theo virtual model ID (config-driven, không hardcode) → map alias → chain targets → nested `host.model.execute(_stream)` với model THẬT (resolve từ runtime catalog, ví dụ `devin/swe-2-1`, `devin/deepseek-v4-1-flash-1017`, `commandcode/deepseek/deepseek-v4.1-flash`).
- **Conductor đầy đủ ở nested call**: credential selection, cooldown, quota per (auth, real-model), retry — host set `SkipRouterPluginID` nên không đệ quy router; plugin vẫn được gọi nếu target thuộc provider-hub (đúng ý muốn — commandcode deepseek đi qua executor provider-hub).
- **Reasoning override**: sửa `body` raw JSON (reasoning_effort / thinking fields per exit_protocol) trước khi forward; effort levels lấy từ ModelInfo.Thinking.Levels metadata.
- **Recursion guard**: validate targets không phải virtual alias (prefix check + catalog check).
- **Config**: overlay `routing:` (persistOverlay + reapplyFromOverlay đã có → hot reload, atomic snapshot).
- **Cooldown/failback**: router giữ state per (virtual-model, target): HEALTHY→COOLDOWN→HALF_OPEN; dùng nested-call error + `host.auth.list.next_retry_after` + Retry-After headers để quyết recovery; single-flight probe = request thật đầu tiên sau cooldown.

**Caveats chấp nhận (ghi vào LIMITATIONS)**: virtual model "mượn" auth provider-hub để vào conductor (outer). Giảm thiểu: publish trên mọi auth, cooldown là per-(auth,model) nên không lan giữa virtual model và model thật.

**Runtime model IDs xác minh trên production /v1/models** (91 models): `devin/swe-2-1` (owned_by cognition), `devin/deepseek-v4-1-flash-1017` (owned_by deepseek), `commandcode/deepseek/deepseek-v4.1-flash` (provider-hub commandcode). Native `oauth.model-alias` đang map `devin/swe-2` → commandcode deepseek.

**Blocker đã xác nhận phải fix**: `bridge.Call` → `fmt.Errorf` làm mất `{code,http_status,retryable}` → router không classify được 429/quota. Fix: typed error decode (giữ API tương thích callers hiện tại).

**PoC stack**: host binary v8.1.4 `/tmp/opencode/cliproxy-8.1.4/cli-proxy-api` (khớp production) + `CLIPROXY_BIN` env trong poc scripts + mocks :9901-9903 (`m-429`, `force429_key`, `/__debug/requests`).

## Acceptance gates

- Gate P1: PoC chứng minh virtual model registration + cross-provider exec + streaming + reasoning override + no recursion.
- Gate P2-P4: unit/mock tests + mgmt API/UI.
- Gate P5: race detector + regression + runtime integration staging.
- Cuối: release candidate v0.3.0 (không push/tag khi chưa được phê duyệt).
