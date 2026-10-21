# DECISIONS — Architecture

## Quyết định: **Phương án A — Unified Provider + Native Conductor**

Đã chọn **A** sau khi POC chứng minh khả thi trên host binary v8.0.35 thật (`docs/POC_RESULTS.md`).

### Cơ chế hoạt động (đã verify end-to-end)

```
Client
  └→ GET /v1/chat/completions model="ollama-cloud/m1"
      └→ CLIProxyAPI router
          └→ conductor (auth.Manager) — provider key "provider-hub"
              └→ selector.pick(candidates filtered by supportedModelSet)
                  ├─ auth1 {provider:provider-hub, instance:ollama-cloud} → models {ollama-cloud/m1,m2}
                  └─ auth2 {provider:provider-hub, instance:provider-b}   → models {provider-b/m1}
              └→ executor.execute(Auth=auth1, Model="ollama-cloud/m1")
                  └→ plugin resolves instance → POST https://ollama.com/v1/chat/completions
```

- **Credential isolation**: `scheduler.go:1189-1199` shard theo `(providerKey, model)` từ `ModelsForAuth` output. Auth của instance khác **không bao giờ** được chọn cho model không thuộc supported set.
- **Multi-key**: RoundRobinSelector native (`conductor.go:250`); Weighted/FillFirst/SessionAffinity có sẵn (`conductor_selection.go:73-75`). Cooldown per-(auth,model) có persistence (`conductor_cooldown.go`).
- **No `model_router` needed**: plugin không khai `model_router` → conductor path tự động, auth được chọn chuẩn. Router chỉ dùng nếu muốn claim prefix sống hoặc `auth=nil` (mất cooldown — tránh).

### So sánh 3 phương án

| Tiêu chí | A — Unified + Conductor (chọn) | B — Internal Scheduler | C — Plugin per provider |
|---|---|---|---|
| Cài đặt | 1 `.so` | 1 `.so` | N `.so` — vi phạm yêu cầu cốt lõi |
| Credential scheduling | Native (cooldown/quota/retry/usage) | Tự viết — rủi ro, duplicate | Native |
| Provider Manager UI runtime add | ✅ `host.auth.save` + `model.for_auth` | ✅ nhưng phải tự giải scheduling | ❌ — cần plugin mới/restart |
| Isolation credential | By-construction (per-auth scoping) | Plugin tự enforce | By-construction |
| Phức tạp plugin | Trung bình | Cao (scheduler, persistence, failover) | Thấp |
| POC proof | ✅ 22/22 host thật | — | — (fallback) |
| Rủi ro mới | `host.auth.save` reentrancy (đã handle); secret persist (đã fix) | Scheduler correctness | Phá vỡ requirement #1 |

### Tại sao không B

Native conductor đã có: multi-key RR, cooldown per-(auth,model) + persistence, transient 5xx cooldown, quota watermark, usage per-auth, Retry-After từ upstream gốc. Viết lại scheduler = duplicate surface area, thêm bug surface, mất observability native. Chỉ chọn B nếu A fail ở requirement nào đó — không xảy ra.

### Tại sao không C

Requirement #1 ("chỉ cần cài một file `.so`") + #3/#11 (runtime add provider instance, không restart) không đạt được với C.

## Các quyết định chi tiết (đã chốt trong POC)

| # | Quyết định | Lý do | Bằng chứng |
|---|---|---|---|
| D1 | Plugin ID = provider key = `provider-hub` | 1 file = 1 ID; upstream đi qua `instance` trong auth metadata | `platform.go` |
| D2 | `executor_model_scope: "oauth"` | `model.static` bị skip → không launder catalog sang auth không sở hữu model | `service_executors.go:508` |
| D3 | Credential mint qua `host.auth.save` (primary) + `auth.parse` (reload recovery) | `auth.parse` chỉ gọi khi host scan auth-dir; save = runtime ngay | `auth_callbacks.go` |
| D4 | Auth file: `provider-hub-<instance>-<sha256(key)[:10]>.json` + `sig=HMAC(secret, instance‖key)` | Chống leak key qua filename (T8b); chống tamper (T9); secret persist `.provider-hub-secret` 0600 | POC fix run 2 |
| D5 | Executor verify `classifyCredential` trước khi gọi upstream | Defense-in-depth nếu file lọt qua parse (host vẫn tạo generic auth cho `Handled:false`) | T9 |
| D6 | Public model ID: `<instance>/<upstream>` | Tách bạch namespace; executor resolve qua auth `Metadata.instance`, strip prefix | contract §2 |
| D7 | Chunk format theo `request_path` | OpenAI path → bare JSON; khác → `data:` prefix | design.md + research §e |
| D8 | Management: `resources[]` public (HTML), `routes[]` authed (API) | CPAMC iframe tự mount; `Menu` rỗng giữ GET authenticated | RESEARCH-MGMT-UI |
| D9 | `schema_version: 6` | Raw JSON management response | `pluginabi/types.go` |
| D10 | `recover` mọi RPC + pump goroutine | Panic = fuse toàn plugin | `adapters_usage_translation.go` pattern |
| D11 | POC dùng `net/http` trực tiếp → **v0.1.0 chuyển `host.http.*`** | Transport policy host (proxy, WireProfile, logging) | Task 1 ✓ |
| D12 | `Upstream` interface + `HostHTTP` default; `Direct` chỉ cho `cmd/hub-smoke` (env `PROVIDER_HUB_TRANSPORT=direct`) | Testability ngoài host; production luôn đi qua host callbacks | `internal/core/upstream/` |
| D13 | Secret ring multi-line: dòng 1 = active sign, các dòng sau = legacy verify; `Rotate()` prepend + truncate 8; file `<auth-dir>/.provider-hub-secret` 0600 | Rotation/recovery cho HMAC binding mà không phá credential cũ | `internal/core/auth/secrets.go` |
| D14 | `withOperation` wrapper: `host.http.operation_open` → `host.http.cancel` khi ctx done; degrade gracefully nếu host không trả operation_id | Cancellation propagation cho upstream qua host bridge | `upstream/host.go` |
| D15 | Upstream 400 → `invalid_request` (non-retryable) | Hoàn thiện error taxonomy | `executor/errors.go` |

| D16 | Push model updates bằng `catalog_rev` re-save auth file — `model.register`/`model.static` bị skip hoàn toàn dưới scope `oauth` (`adapters.go:48,247`); save-identical bị `authFileUnchanged` skip → cần content diff | Chỉ có `model.for_auth` re-run mới refresh model per-auth | Task 2 + host source |
| D17 | Published set = discovery ∩ `models` (include-list nếu non-empty) − `exclude`; fallback config `models` khi chưa fetch | Tránh catalog rỗng lúc startup; manual override không đổi discovery | `catalog/dynamic.go` |
| D18 | `refresh-interval` clamp 30s–1h, default 5m | Bảo vệ upstream; issue hiện trong `/status` | Task 2 |
| D19 | Overlay `<auth-dir>/provider-hub.overlay` (0600, non-.json): `spec!=nil` = UI-managed (thay thế entry cùng-id trong YAML), `spec==nil` = disabled tombstone; merge base+overlay mọi `Configure` | UI-managed instances + disable sống sót restart lẫn `plugin.reconfigure`; watcher bỏ qua file non-.json | `internal/core/manage.go`, T12/T14c |
| D20 | `quota_provider` capability + `quota.fetch` → adapter `Balancer.Balance` (`/api/balance` ollamacloud, cache 60s) → flatten numeric leaves thành `summary` metrics (`*_usd`→currency USD); raw doc cũng surface qua `/status.quota` | Giải O4: reuse balance endpoint thay vì `quota.reset` (→501); upstream limit 10 req/min | `internal/core/quota.go`, `providers/ollamacloud.go`, T11f/T14f |
| D21 | `executor.count_tokens` = ước lượng `len(payload)/4`, trả `{input_tokens, total_tokens}` | Giải O1: generic upstream không có endpoint đếm token; cùng convention `{total_tokens}` với example plugin của host | `internal/core/service.go`, T14e |
| D22 | Mid-stream upstream `{"error":...}` → forward verbatim như data frame + `host.stream.close(err)`; transport error giữa stream → synthesize 1 error doc trước khi đóng | Client SSE chỉ đọc data frames — đóng sạch = mất lỗi; không `[DONE]` giả | `executor/stream.go`, T13b/b2 |
| D23 | Management routes exact-path: instance id qua `?id=` hoặc `"id"` trong body | Host match (method, path) exact — không có path params `/instances/{id}` | `internal/management/management.go`, RESEARCH-MGMT-UI §2 |
| D24 | `reconcileAuths` prune signed file của instance đã xóa khỏi config (verifiable sig → plugin-minted → xóa); file unsigned/foreign giữ nguyên | Trước fix: credential sót vẫn host-giữ = leak; `rm` thuần có thể bị host re-materialize (harness dùng `DELETE /v0/management/auth-files?name=`) | `internal/core/authflow.go`, Task 7 bug fix |
| D25 | `Direct` transport tự cài `CheckRedirect` (chỉ khi caller chưa set): mỗi hop chạy `ValidateUpstreamURL` với policy `allow-private-upstream` theo `WithAllowPrivate(ctx)`, cap 10 hops | Redirect target là attacker-controlled: "public base-url → 302 → link-local/private" là lỗ SSRF thực; production `host.http.*` path redirect-policing thuộc host (ngoài scope, ghi LIMITATIONS) | `internal/core/upstream/direct.go`, `upstream.go`, B23 report |
| D26 | `reconcileAuths` prune file **corrupt nằm dưới tên minted** (`provider-hub-*-<10hex>.json`) để re-mint credential hợp lệ; file foreign non-minted không bao giờ bị xóa | File corrupt dưới minted name vừa dead-credential vừa chặn re-mint cùng tên; chỉ prune khi chắc là namespace của plugin | `internal/core/authflow.go`, B23 report |
| D27 | Dữ liệu upstream hỏng = hard error, không fake success: 2xx + empty body → `502 upstream_error`; SSE frame malformed/unterminated → forward verbatim + error doc + `finish(error)`; `/api/balance` scalar → per-entry error | Silent-success che mất lỗi upstream và cho client "thành công" giả; fragment vẫn forward trước khi báo lỗi để giữ observability | `executor/executor.go`, `executor/stream.go`, `providers/ollamacloud.go`, BUG-E1/E2/E3 |
| D28 | Hai chính sách id tách bạch: **create** qua API `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` (chặt hơn config); **reference** `?id=`/body `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`; config-layer thêm `validateInstanceID` (≥1 alphanumeric → reject `..`, `._-`) | Id do API tạo mới nên chặt nhất; reference phải chấp nhận cả id config-owned có `.`; path-traversal-shaped id chặn ở mọi cổng | `internal/management/management.go` (createIDRe/refIDRe), `internal/core/config`, B1+B23 |
| D29 | `reconcileAuths` keeper index = `instance \x00 key` — hai instance được phép dùng chung một upstream key, mỗi cặp (instance,key) mint file sig-bound riêng | Trước index theo raw key → instance thứ hai dùng chung key không bao giờ mint auth (silent: status hiển thị file nhưng không tồn tại) — phát hiện qua live Ollama test; regression `TestSharedKeyAcrossInstancesMintsEach` | `internal/core/authflow.go`, `docs/OLLAMA_CLOUD_LIVE_TESTS.md` finding #6 |
| D30 | Discovery ollamacloud: `GET /v1/models` là catalog authoritative — IDs publish verbatim (de-dup, chỉ trim whitespace, không synthesize/suffix); `/api/tags` luôn được fetch nhưng chỉ làm metadata (capabilities + digest cho `/api/show` cache) KHÔNG phải allowlist; chỉ khi `/v1/models` error/empty mới fallback `discoverFromTags` (giữ filter `completion`); ID v1-only không có tag → enrich 404 → showInfo zero không cache, retry mỗi pass (bounded enrichBudget/showMax) | Endpoint OpenAI-compat `/v1/models` trên Ollama Cloud trả đúng canonical ID set trùng tags names (live-verified 2026-10-20) và là surface chuẩn OpenAI client quen thuộc; giữ tags fallback bảo đảm upstream chỉ có `/api/tags` (native/self-host) vẫn discovery được | `internal/providers/ollamacloud.go` (`fetchV1ModelIDs`/`discoverFromV1`/`discoverFromTags`), T16a–d, `TestDiscover*` trong `ollamacloud_test.go` |

## Quyết định mở — cần giải quyết trong v0.1.0

- **O1**: `count_tokens` capability — khai hay để host fallback? (kiểm tra `token_counter` capability). → **Đã giải: D21.**
- **O2**: Custom OpenAI-compatible provider qua UI — cần `generic-openai` adapter tối thiểu (config-only). → **Đã giải: adapter `openai-compat` + UI (Task 4+5).**
- **O3**: Persistence cho `sig` khi nhiều replica CLIProxyAPI — secret file hiện per-instance; multi-node cần shared secret hoặc signed-by-config thay HMAC. → **Còn mở** (ghi trong `docs/LIMITATIONS.md`).
- **O4**: Quota UI — `quota_provider` capability map `/api/balance` (Ollama Cloud) + generic. → **Đã giải: D20.**
| D31 | UI auth = Option C same-origin session reuse: decode `localStorage["cli-proxy-auth"]` (`enc::v1::` base64+XOR, salt `cli-proxy-api-webui::secure-storage\|host\|UA` — port của `kl`/`Dl` trong CPAMC) khi UI chạy trong iframe cùng origin; chỉ đọc `cli-proxy-auth`+`isLoggedIn`, giới hạn sessionStorage của tab, watcher 3s disconnect khi logout; fallback nhập tay + nút Import giữ nguyên | CPAMC không expose API client/session bridge cho plugin iframe (zustand store nội bộ, không postMessage listener) → Option A/B đòi sửa CPAMC (đã xin phép tránh); same-origin iframe chia sẻ storage hợp lệ, CSP `frame-ancestors 'self'`+XFO chặn nhúng ngoài; key không vào URL/log | `internal/management/ui.go` (`cpamcSessionKey`/`cpamcDecode`/`watchSession`), `management_test.go` `TestUIAutoConnectDiscipline`, CHANGELOG 0.1.3 |
| D32 | `catalogRev` seed = `time.Now().UnixNano()` tại `New()` — không bắt đầu từ 0 | Hot-reload: counter reset 0 → push đầu sau swap ghi `catalog_rev` trùng file hiện tại → host watcher hash-match dedupe → bỏ sự kiện re-register → models plugin không quay lại (quan sát thực tế prod: 23→0 cho tới khi touch file); seed clock giữ mọi stamp duy nhất qua reload; residual gap = độ trễ discovery đầu tiên (~8s Ollama) | `internal/core/service.go` `New()`, prod verify 0.1.3↔0.1.4-test swaps 2026-10-20 |
| D33 | UI V2 = multi-file assets `internal/management/assets/{index.html,app.css,app.js}` embed qua `//go:embed`, compose `uiHTML` một trang duy nhất lúc init bằng marker-swap (dòng `    <link rel="stylesheet" href="app.css">` → `<style>`, `    <script src="app.js"></script>` → `<script>`) | Giữ một-request page + CSP inline sẵn có (không đổi security header, không route mới); assets vẫn preview standalone được cho designer; contract tests chạy trên output đã compose; guard `</script>`/`</style>` chống markup-injection | `internal/management/ui.go`, `TestUIComposedAssets`, CHANGELOG 0.1.4 |
| D34 | Per-key ops = endpoint mới `POST/DELETE /instances/keys?id=` (append+dedupe / remove `?index=N`, last-key → 409 `last_key`) thay vì PUT keys list | Client không bao giờ thấy raw keys (chỉ `label` masked + `auth_file`) → không thể rebuild full list để PUT an toàn; PUT giữ nguyên semantics replace-all cho "Replace all keys"; UI re-resolve index theo `auth_file` trước DELETE chống stale-index | `management.go` `InstanceKeysPath`, `manage.go` `AddInstanceKeys`/`RemoveInstanceKey`, `TestInstanceKeysEndpoints`/`TestMgmtInstanceKeys` |
| D35 | Theme/i18n sync: theme đọc `parent.document.documentElement.dataset.theme` + MutationObserver (fallback `prefers-color-scheme`, override `provider-hub-theme` sessionStorage thắng sync); lang = `provider-hub-lang` → `cli-proxy-language` (kl-decode) → parent `<html lang>` → navigator; map vi*/khác → vi/en | `data-theme` attr là contract bền hơn giá trị storage của CPAMC (zustand internals); MutationObserver cho live-sync không cần poll; đọc qua try/catch → standalone vẫn đúng | `assets/index.html` head script, `assets/app.js` theme/lang blocks |
| D36 | Chrome-offset: `initChromeOffset()` đo `header.main-header` của CPAMC parent qua same-origin `parent.document` (fallback `header`; try/catch → 0 standalone/cross-origin) → CSS var `--chrome-top` + `html.framed`; mọi layer top-anchored (header/body padding/drawer/modal/toasts/menu-clamp/skip-link) offset theo; framed chỉ ẩn `#btnLang`/`#btnTheme` (parent sync), giữ Disconnect/Refresh/Add | CPAMC render plugin iframe `y:0` full-viewport **sau** fixed header 80px z-1001 → overlap cấu trúc, không sửa bằng z-index được; đo runtime thay vì hard-code 80 vì chiều cao chrome đổi theo viewport/version; không chạm DOM parent ngoài đọc | `assets/app.js` `initChromeOffset`, `assets/app.css` `--chrome-top`/`html.framed`, screenshots `v21-*` |
| D37 | Issue severity `level:"info"\|"warn"` trên `config.Issue` (`omitempty` — absent=warn, warn JSON byte-identical); chỉ 2 expected-behavior gán info: "no models configured…discovered catalog" + refresh-interval clamp; SSRF/private-IP giữ warn; UI: warn/error → banner, info → note per-instance lọc theo prefix `instances.<id>.`; banner không CSS-hide | "Không có models cấu hình" là auto-discovery hợp lệ — warning vàng gây noise; không match message string ở client mà phân loại ở nguồn (config layer) để mọi consumer hưởng; SSRF-deferred vẫn là config gap thật nên vẫn warn | `internal/core/config/config.go` (`Issue.Level`), `assets/app.js` `splitIssues`/`infoNotesFor`, `TestIssueLevel` |
| D38 | Quota force-refresh = endpoint riêng `POST /instances/quota?id=` → `InvalidateBalance` (drop balance-cache entries prefix `BaseURL(inst)\x00`, kể cả sibling cùng base-URL — self-heal sau 1 fetch) → trả instance view mới; `BalanceInvalidator` là optional interface trên adapter; cho phép trên instance disabled (credential vẫn có balance); UI 404 → fallback re-GET `/instances` | `InstanceQuota` fetch live `/api/balance` qua adapter TTL 1m (upstream giới hạn 10 req/min) → "làm mới" chỉ hợp lệ nếu bypass cache; giữ GET /instances cached để list view không spam upstream; per-credential `/quota/fetch` của host không phục vụ được management UI (cần binding credential) | `management.go` `InstanceQuotaPath`, `manage.go` `RefreshInstanceQuota`, `providers.go` `BalanceInvalidator`, `ollamacloud.go` `InvalidateBalance`, `catalog/dynamic.go` `InvalidateInstanceQuota` |
| D39 | Normalize quota ở adapter, không ở UI: `BalanceNormalizer.NormalizeBalance(raw) → NormalizedBalance` (session/weekly `{remaining,used,resets_at}` legacy + `credits{allowance,balance,used,period}` credits + `purchased{balance_usd}`), gắn vào `QuotaEntry` cạnh `balance` raw; absent → pointer nil/omitempty, `0` thật giữ nguyên; `used = 100 − remaining` tính server-side (không đảo chiều ở client) | `/api/balance` trả nested doc — UI flat-parse → "Không có dữ liệu" dù fetch 200 (verify live); hai shape plan khác nhau → normalize ở nguồn để UI và mọi consumer dùng chung; raw giữ lại cho diagnostics/debug | `providers.go` `NormalizedBalance`+`BalanceNormalizer`, `ollamacloud.go` `NormalizeBalance`, `catalog/dynamic.go` `QuotaEntry.normalized`, `docs/OLLAMA_QUOTA_DEBUG.md` |
| D40 | Usage stats = optional `UsageReporter` → `GET /api/usage?range=7d&group_by=model` per credential, cache chung TTL balance; fetch per-key (KHÔNG dedupe theo account) vì không thể biết các key thuộc cùng account; `usage_error` tách khỏi `error`; token/usd fields optional (legacy plan chỉ có request_count); buckets rút gọn from+request_count | Scope usage là account-level (docs: per-key coming soon) → các key cùng account trả doc giống nhau; nhân đôi call là trade-off đã chấp nhận (TTL 1m + Retry-After + graceful usage_error tự heal) — K≥6 keys có thể vượt 10 req/min trong lần miss đầu; không aggregate để tránh double-count | `providers.go` `UsageReporter`/`UsageStats`, `ollamacloud.go` `fetchUsage`, `catalog/dynamic.go` `parseUsageStats`, `TestInstanceQuotaUsageErrorKeepsBalance` |
