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

## Phase 2 — Smart Routing Core (DONE — PoC 11/11 + regression 15/15)

Implement xong toàn bộ must-have: `targetState{until,probing,failures}` keyed `provider\x00model`; `backoff = max(retryAfter, min(30s<<failures, 300s))`; `admit()` CAS claim probe + `Prune()` mỗi reconfigure. Quota gate tại cooldown-expiry: `host.auth.list` single-flight ≥5s, hold tới `next_retry_after` sớm nhất (floor 30s, cap 300s); candidates = auth minted của instance (`provider-hub-<inst>-*`) hoặc provider-pinned; zero candidates/auth.list lỗi → fail-open. `Retry-After` parse từ success-envelope headers trên non-2xx. Stream: first-chunk errdoc + empty-done → pre-commit fallback; quota-phrase regex → 429; `context canceled` → no-cooldown. `targets[].provider` → `forced_provider`; `Format`/`SourceFormat` → `entry_protocol`. `overlay.routing` merge/persist; spec invalid → base routing + issue. History ring 256 + `/status.routing.recent` + `stream_reads`.

Oracle design review DONE (ses_de8aa7446ffeBcLWlAwowG7TsJ). Decisions: shared cooldown per `(provider|model)`; exp backoff 30s→300s + reset-on-success; half-open = 1 request thật đầu sau cooldown (CAS single-flight, anti-probe-storm); lazy `host.auth.list` single-flight tại cooldown-expiry (extend tới next_retry_after, không tự clear); Retry-After từ success-envelope headers; first-chunk error-doc check pre-commit; `targets[].provider`→`forced_provider`; **overlay.Routing** (spec gap — mgmt writes phải sống qua restart); history ring 256 in-memory. Defer: auth_id pinning, per-protocol bodies, reset_cooldown admin.

Verify-gates chặn ship: usage double-count trên nested exec (P2-R7 PASS: success +1, recent_requests +0); stream_read pull-rate (P2-R8 PASS: ~6 reads/stream — no busy-poll); reasoning_effort trên native target (defer — không có native provider trong PoC).

## Phase 3 — Management API (DONE — PoC 14/14 + go test -race PASS)

Checkpoint commit `46dadda`. Scope: mgmt routes CRUD `routing.virtual-models` + live state, reuse validation + overlay.Routing persist; sau đó Phase 4 UI (designer).

Implement xong:

- Routes mới (exact-match, alias trong body `alias` hoặc `?alias=` — không path params):
  - `GET /plugins/provider-hub/routing` → `{enabled, virtual_models:[{alias,display_name,enabled,public_ids,targets(+cooldown/probing/failures),recent_events}], recent, stream_reads}`.
  - `PUT /plugins/provider-hub/routing` `{enabled}` → toggle toàn section qua overlay.
  - `POST /plugins/provider-hub/routing/aliases` → create (409 `alias_exists`), trả view đã create.
  - `PUT /plugins/provider-hub/routing/aliases` → partial update (`display_name`/`enabled`/`targets`; absent = giữ nguyên; targets present thay toàn bộ).
  - `DELETE /plugins/provider-hub/routing/aliases` → 404 `alias_not_found`.
- Backend (`internal/core/manage.go`): `RoutingPayload`, `SetRoutingEnabled`, `CreateVirtualModel`, `UpdateVirtualModel`, `DeleteVirtualModel`. Mọi mutation: `config.SpecOf(effective)` + patch → `config.BuildRouting` validate (reuse charset/collision/nested-smart/reasoning rules) → `ov.Routing` persist → `reapplyFromOverlay` → `pushRoutingModels` (catalog_rev re-save mọi instance enabled → model.for_auth re-run → alias publish/retract không cần restart).
- Ownership: overlay.Routing thay thế toàn bộ routing section → config-owned alias sửa/xóa qua mgmt vẫn OK (semantics "managed through the same routes"); KHÁC instances (DELETE config-owned bị refuse) — spec là document-wide nên không thể tombstone 1 alias.
- Error codes: `invalid_routing` (alias/structural), `invalid_target` (lỗi trong `…targets[…]`), `alias_exists` (409), `alias_not_found` (404).
- Deferred: `reset_cooldown` admin endpoint (Phase 4 nếu UI cần), `PUT /routing/aliases/targets` (PUT alias đủ dùng, không duplicate).
- Tests: `management_test.go` route table + 15 case route-level; `manage_test.go` service-level create→persist→reconfigure→publish→delete, partial update, toggle, codes. `go test -race ./...` PASS.
- PoC `poc/tests/routing_mgmt.sh` trên host **v8.1.4** (`CLIPROXY_BIN=/tmp/opencode/cliproxy-8.1.4/cli-proxy-api`): **14/14 PASS** — POST create `api-auto` → publish `<inst>/smart/api-auto` mọi instance qua catalog push (~2s), chat resolve provider-b/m1, disable→retract→re-enable→republish, 409/invalid_target/404, overlay persist, DELETE→retract, config-owned aliases vẫn publish.
- Production naming note: client dùng `<instance>/smart/coding-auto` → đề xuất OpenCode model id tương ứng.

## Phase 4 — Management UI (DONE — commit `9a49d94`)

- Hub-level tab switcher **Providers | Routing** trên `screenApp` (routing là hub-level, không per-instance).
- Global `enabled` toggle (PUT /routing), refresh, alias count, nút Add.
- Alias cards: `public_id` copy-able, targets thứ tự ưu tiên, model+provider, reasoning chip, per-target enabled, **live state** (Probing/Cooldown countdown/failures/Healthy) poll 5s khi view active.
- `routeDrawer`: alias kebab validate client-side, targets editor add/remove/↑↓ reorder, model+provider datalist, reasoning select ("" / none/low/high/max).
- Recent events collapsible (50 latest), empty state CTA + hint id.
- i18n en+vi; `node --check` PASS; boot stub PASS; API shape tolerant (`public_ids[]`/`recent`/`recent_events`).
- Verify thực tế trên host v8.1.4: `/v0/resource/plugins/provider-hub/ui` 200 chứa đầy đủ code mới; CRUD qua đúng UI calls → 201/200/200/200/200.

## Phase 5 — Tests (đã gộp từng phase)

- `go test -race ./...` PASS toàn repo (8 pkgs có test; router/config/mgmt coverage đủ).
- Runtime suites trên host v8.1.4: `routing_poc.sh` 15/15, `routing_phase2.sh` 11/11, `routing_mgmt.sh` 14/14; regression `integration.sh` 104/106 (2 fail fixture cc-pause stateful — pre-existing, không liên quan).

## Phase 6 — OpenCode compat (DONE — xem SMART_ROUTING_PLAN §Compat)

- Model id client: `<provider-prefix>/<instance>/smart/<alias>` trong OpenCode (provider = CLIProxyAPI entry trỏ host; model = id đã publish trên `/v1/models`, e.g. `ollama-cloud/smart/coding-auto`).
- Đã chứng minh trên PoC: `/v1/models` publish + `POST /v1/chat/completions` non-stream + `stream:true` SSE tới [DONE] — đủ surface OpenCode cần (chat-completions entry protocol).
- Known limits: reasoning override chỉ verify trên openai-compat targets (native chưa test); stream fallback chỉ trước chunk đầu.

## Phase 7 — Docs & release candidate (DONE)

- `docs/SMART_ROUTING.md` — usage/deploy/OpenCode config/limits.
- `CHANGELOG.md` v0.3.0 entry; `Makefile` VERSION → 0.3.0.
- Release candidate: `make release VERSION=0.3.0` khi được duyệt (build dist/, manylinux nếu có docker); KHÔNG tag/push/publish.
- Deploy prod: swap `.so` cần restart container; routing cấu hình qua UI/overlay sau khi plugin mới chạy (không sửa config.yaml gốc).
