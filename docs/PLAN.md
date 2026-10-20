# PLAN — provider-hub v0.1.0

## Scope v0.1.0

Một `provider-hub.so` duy nhất: capabilities `auth_provider` + `model_provider`(oauth) + `executor` + `management`; provider đầu tiên **Ollama Cloud** qua generic OpenAI-compat adapter; Provider Manager UI MVP; không có provider thứ hai đầy đủ.

## Điều kiện tiên quyết

- Go ≥1.26 (`~/.local/go`, đã cài 1.27.3). CLIProxyAPI v8.0.35 binary: `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`.
- POC code `poc/plugin` là seed — productionize vào `cmd/` + `internal/`.

## Task plan (thứ tự)

### Task 1 — Promotion POC → core ✅ DONE (commit 4f7d4b4, 2026-10-20)

Result: `cmd/provider-hub` + `internal/{cliproxy,core/*,management}` (~4.9K LOC incl. 1.5K test). `host.http.*` transport hoạt động trên host thật; secret ring multi-line + rotation; `go test -race` sạch; integration `-so` root build 22/22 cả files lẫn save mode.

Đưa `poc/plugin` thành `cmd/provider-hub` + `internal/{abi,core/*}` ở root module `github.com/vuhuynh450/cliproxyapi-provider-hub`. Giữ nguyên ABI glue (đã verify host thật). Tách `internal/hub` → `core/{config,registry,auth,catalog,executor,streaming}`. Chuyển upstream call sang `host.http.*` callbacks (`host.http.do`, `host.http.do_stream`, `host.http.cancel`). Unit test cho config parse, classifyCredential, sig, error mapping, chunk formatting.

### Task 2 — Dynamic model discovery (catalog) ✅ DONE (commit 66a13bb, 2026-10-20)

`internal/providers` adapter registry (`openai-compat`, `ollamacloud`); `catalog.Dynamic` per-instance atomic snapshot + refresh loop (clamp 30s–1h); published set = discovery ∩ include − exclude, fallback config trước fetch đầu; push qua `catalog_rev` re-save (verified: watcher→`model.for_auth` re-run; save-identical bị host skip qua `authFileUnchanged`). T10a–c2 PASS: add 20s, retract 30s, removed→400 `unknown provider for model`.

`catalog` service per instance: `GET <base>/api/tags` (ollamacloud) / `GET <base>/v1/models` (generic) → lọc `capabilities` chứa `completion`; cache `atomic.Pointer`; refresh interval config; last-known-good khi lỗi; `model.for_auth` đọc catalog snapshot của instance thay vì config `models` tĩnh (giữ override `models` nếu user muốn khóa list). Auth dir models mới → conductor pick-up (đã verify qua T7). Manual include/exclude. Không block register khi discovery fail.

### Task 3 — Ollama Cloud adapter hoàn chỉnh ✅ DONE (2026-10-20, 35/35 integration)

`internal/providers/ollamacloud.go`: default base-url `https://ollama.com`; `/api/tags` + enrich `/api/show` (context_length, thinking.values — cache per digest, cap 12 calls/pass, fail-soft); `RequestPreparer` strip `tool_choice/n/logit_bias/user/logprobs` + warn; inject `stream_options.include_usage`; tools pass-through; `/api/balance` (TTL 60s) → `quota` trong `/status`. `quota_provider` capability SKIP (ngoài scope wire — xem deviation). Deviation: POC config dùng `hub-adapter: ollamacloud` vì poc/plugin chỉ chấp nhận `openai-chat`.

`internal/providers/ollamacloud`: `base-url=https://ollama.com`; discovery `/api/tags` + optional `/api/show` cho context length; chat `/v1/chat/completions`; `stream_options.include_usage`; tool calling pass-through; field restrictions (bỏ `tool_choice`,`n`,`logit_bias`,image URL→base64 warning); `quota` map `GET /api/balance` nếu khai `quota_provider`. Error mapping theo `{"error":msg}`.

### Task 4+5 — Generic adapter + Provider Manager UI MVP ✅ DONE (2026-10-20, 49/49 integration)

- Routes authed (exact path + `?id=` vì host match exact): `/status`, `/instances` (GET/POST), `/instances` PUT/DELETE?id=, `/instances/disable|enable|refresh?id=`, `/instances/models?id=`, `/instances/keys` POST/DELETE?id= (v0.1.4+). Payload 64KB, `DisallowUnknownFields`.
- Overlay `<auth-dir>/provider-hub.overlay` (0600): UI-managed specs + disable tombstones; merge base+overlay mọi Configure (restart & host reconfigure đều giữ UI instances).
- SSRF `ValidateUpstreamURL`: https+public mặc định (literal IP + DNS all-answers), `allow-private-upstream` per-instance, reject file/gopher/userinfo; strict vs issue cho config-parse.
- Disable: re-save auth files `disabled:true` → models retract (verified `unregisterModelsForAuthFenced`), credential giữ nguyên.
- UI single-file `/ui` (CSP unsafe-inline ghi nhận), form-key→sessionStorage (CPAMC localStorage chỉ prefill), list/add/enable/disable/delete/refresh/models/quota.
- T12: 14 checks PASS — add→publish 1s, disable/enable retract+restore (cả config-owned), SSRF rejects, 401 unauthed, no key leak.

### Task 6 — Streaming & cancel polish ✅ DONE (2026-10-20)

Chunk `model` rewrite → public ID (T13a); mid-stream upstream error → error frame verbatim + `host.stream.close(err)` (T13b/b2 — client không nhận `[DONE]` giả); SSE path table (`*/chat/completions`,`*/completions`→bare; `*/responses`,`*/messages`,khác→`data:`); `host.http.cancel` khi stream close sớm (op bound qua `withOperation`).

### Task 7 — Config reconfigure hot path ✅ DONE (2026-10-20)

**Bug fix**: `reconcileAuths` trước bỏ qua file của instance đã xóa khỏi config → credential sót vẫn host-giữ = leak; giờ prune signed file của dropped instance. `ConfigFields` khai `enabled`/`priority`/`instances` cho CPAMC form. Invalid config → reject + error state (fail-closed). Overlay/UI-managed sống sót reconfigure (unit).

Integration: **52 PASS / 0 FAIL / 2 SKIP** (T13c alternate path — host không expose /v1/responses hay /v1/messages; T13d host config reload không mô phỏng được — unit covered).

### Task 8 — Tests ✅ DONE (2026-10-20, 62/62/2)

- T14a 24 concurrent mixed instances: all-200, cross-leak 0. T14b client abort → upstream stream closed ≤5s. T14c/d config reload thật qua `PATCH /v0/management/plugins/:id/config`: interval đổi + instance invalid → host drop caps → models retract (host semantics), restore OK.
- `count_tokens` (O1): host gọi thật → estimate len/4 (translator Claude path ghi nhận).
- `quota_provider` (O4): implement đầy đủ — `quota.fetch` → `/api/balance` → `included_balance_usd` (live verified).
- Flake fixes: showCache singleton key, stale unsigned auth file (del qua `/v0/management/auth-files?name=`).
- `make integration/test/vet` verified.

### Task 9 — Build & packaging

Makefile (`build`, `test`, `poc`, `integration`, `release`), versioned output `provider-hub-v0.1.0.so` + checksums, GitHub Actions (linux/amd64; manylinux nếu cần glibc compat — verify glibc của release binary host), `.gitignore`, LICENSE.

### Task 10 — Docs & examples

README (install, config, first chat), `docs/OLLAMA_CLOUD.md`, `docs/PROVIDER_GUIDE.md` (thêm provider), `docs/TESTING.md`, `docs/LIMITATIONS.md`, `examples/config.example.yaml` + `.env.example`, curl examples.

## Definition of Done (v0.1.0)

- [ ] Tất cả acceptance POC vẫn xanh trên productionized code
- [ ] Ollama Cloud: discovery động thật (`/api/tags`), chat+stream+tools qua host http callbacks
- [ ] Add instance qua UI → models xuất hiện + callable không restart
- [ ] Disable/remove instance → models biến mất khỏi `/v1/models` và không route
- [ ] Không leak secret (status/logs/UI); SSRF guard cho custom base-url
- [ ] `go test -race ./...` xanh; integration 22+ check xanh
- [ ] `.so` release artifact + checksums; docs đầy đủ
- [ ] Các giới hạn ghi trong LIMITATIONS.md (darwin/amd64, secret single-node, model.static staleness, …)

## Milestones

| M | Nội dung | Gate |
|---|---|---|
| M1 | Task 1–2 xong, integration xanh | core ổn định |
| M2 | Task 3–4 | ollamacloud + generic adapter |
| M3 | Task 5–7 | UI MVP + hot reconfigure |
| M4 | Task 8–10 | release-ready |

## Rủi ro chính → RISKS.md
