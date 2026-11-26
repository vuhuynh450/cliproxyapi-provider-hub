# SMART ROUTING — Progress

## Phase 0 — Baseline & repo audit

- [x] Git: `main` @ `1e7f4fa` (v0.2.4), clean tree.
- [x] Baseline test `go test -race ./...` → PASS (exit 0).
- [x] Toolchain: go1.27.3 tại `~/.local/go/bin` (export PATH).
- [x] Host binary `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api` **missing** — cần tải lại cho runtime PoC.
- [x] SDK checkout `/tmp/opencode/research/sdk/CLIProxyAPI` **missing** — librarian re-clone.
- [x] Repo audit (explorer) — DONE. Kết luận chính:
  - Không cần `model_router` capability: virtual alias publish qua `catalog.ForAuth` + `pushCatalogModels` (kênh đã có), fallback bằng nested `host.model.execute{,_stream}` (đi qua conductor đầy đủ, host tự skip plugin gọi lại → không đệ quy).
  - Executor hook: `executor.Prepare` (RewriteModel/effort override) + fallback loop thay `upstream.Do`.
  - Config: routing state vào overlay (persistOverlay + reapplyFromOverlay đã có).
  - **Blocker**: `bridge.Call` dùng `fmt.Errorf` làm mất structured error → cần typed-error decode trước khi router classify 429/5xx.
  - PoC mocks đủ trigger: force429, force429_key, m-429, /__debug/requests.
- [x] Host binary v8.0.35 đã restore → `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`.
- [x] Docs khung: SMART_ROUTING_PLAN.md, SMART_ROUTING_PROGRESS.md, SMART_ROUTING_RESEARCH.md (librarian đang viết).

## Phase 1 — SDK research & PoC

- [x] SDK capability verification (librarian) — DONE: `docs/SMART_ROUTING_RESEARCH.md`.
  - host.model.execute*/stream_read/close đi qua conductor đầy đủ; model.route chạy trước provider resolution; chống đệ quy có sẵn (SkipRouterPluginID).
  - **v8.1.4 regression**: auth_provider plugin chỉ static-register khi scope=static → provider-hub không làm model.route target được trên production → chọn Phương án B (model.for_auth, 1 plugin).
  - Envelope không có retry_after; stream error flatten string; execute_stream detach cancel.
- [x] Quyết định kiến trúc: Phương án B — alias `smart/<alias>` publish qua model.for_auth; nested host.model.execute*; config `routing.virtual-models`; typed HostError cho bridge.
- [x] Host production xác nhận v8.1.4 (docker cli-proxy-api); staging binary v8.1.4 → /tmp/opencode/cliproxy-8.1.4/cli-proxy-api.
- [x] Runtime model IDs từ production /v1/models: `devin/swe-2-1`, `devin/deepseek-v4-1-flash-1017`, `commandcode/deepseek/deepseek-v4.1-flash`.
- [x] Runtime PoC (fixer) — DONE 2026-11-26. Kết quả: `docs/SMART_ROUTING_POC_RESULTS.md`.
  - Implement: routing config schema + validation, typed `upstream.HostError`, `Host.ModelCaller()` (lazy `CallerFor`), `executor.CheckBinding` tách từ `Prepare`, `internal/core/router` (resolve/fallback/cooldown/stream-pump), publish alias qua `catalog.ForAuth`, `/status.routing`.
  - Verify: `go build`/`vet` clean; `go test -race ./...` PASS; `provider-hub-v0.3.0-dev.so` built.
  - PoC trên host **v8.1.4**: `poc/tests/routing_poc.sh` **15/15 PASS** — publish alias mọi instance, happy path + alias rewrite, `reasoning_effort` tới upstream (R3/R4b), 429 fallback + cooldown 30s pin/recover, stream fallback trước chunk đầu, all-down 503, unknown alias 400.
  - **Fix phát hiện từ PoC**: host `thinking.ApplyThinking` strip `reasoning_effort` cho model không khai báo `Thinking` → catalog khai báo `Thinking{Levels:[none…max], DynamicAllowed}` cho alias + target có reasoning override.
  - Regression `integration.sh`: 104/106; 2 fail là fixture `cc-pause` stateful (:9903), không liên quan routing.

## Phase 2+ — chưa bắt đầu
