# USAGE ANALYTICS — RESEARCH (dự thảo, cập nhật theo lane)

Nguồn: audit trực tiếp source working tree + SDK host CLIProxyAPI.

## 0. Kiến trúc điểm thu thập (đã xác nhận)

- Plugin đăng ký capability `executor` + `management` (`internal/cliproxy/dispatch.go:235-246`).
  Request cho virtual model (`smart/...`) được host giao vào `svc.Execute` /
  `svc.ExecuteStream` (`dispatch.go:108-128`, `service.go:386-419`).
- Router trong plugin gọi lại host qua `host.model.execute[_stream]` cho từng
  target (ModelCaller = upstream.Caller, `internal/cliproxy/bridge.go:119-121`).
  => Plugin thấy được **cả logical request** (client → virtual model) lẫn
  **từng attempt** (target thực). Đây là vị trí observer đúng.
- `host.model.execute` trả payload qua `upstream.Caller`; error envelope →
  `*upstream.HostError` {code, http_status, retryable, retry_after,
  credential_scoped} (`bridge.go:20-58`) — phân loại quota/transient sẵn có.
- `core.Host` hiện có: ModelCaller, EmitStream, CloseOutput, Log, AuthList,
  AuthSave. **Không có** host storage API cho plugin.

## 1. Management API conventions (lane C — verified)

- Route prefix `"/plugins/provider-hub"` (`internal/management/management.go:65-66`);
  host mount dưới `/v0/management/...`. Route match **exact (method,path)** —
  không path param, phải dùng `?query=` (`management.go:5-7`).
- Dispatch: `Handle(ctx, method, path, query, body, Backend)`
  (`management.go:470-825`), suffix matching trên whitelist.
- Auth do host `mgmt.Middleware` lo (Bearer hoặc `X-Management-Key`); plugin
  không tự auth. Resource `/ui` public theo design.
- JSON conventions: `decodeBody` strict `DisallowUnknownFields` + cap 64KB;
  `JSON()` set content-type/nosniff/no-store. Error shape
  `{"error":{"code","message"}}`, lỗi thô bị sanitize 500 internal.
- **Chưa có pagination/cursor, chưa có CSV/download endpoint, chưa có
  rate-limit.** List hiện trả trọn hoặc bounded ring (routing `recent` 32).
- Concurrency: `Service.current()` trả snapshot immutable qua
  `atomic.Pointer` (`service.go:84,306`); mutation serialize `mgmtMu`.
  GET không lock (loadOverlayList tự lock).
- Pattern thêm route: const path + `Routes()` entry + suffix whitelist +
  `case` trong `Handle` + method `Backend` interface + impl `core/manage.go`
  + `fakeBackend` + `TestRoutesRegistration` update.

## 2. UI conventions (lane C — verified)

- 2 tab hub hiện tại: `#hubtab-providers`, `#hubtab-routing` trong
  `.seg#hubTabs` (`index.html:114-121`), panel `#viewProviders`/`#viewRouting`.
- `selectHubView(v)` whitelist `providers|routing` (`app.js:4520-4541`);
  persist `sessionStorage["provider-hub-tab"]`; restore trong `showApp()`.
- State global `hub` (`app.js:4464-4489`): view, routing, sig, oc… Thêm
  `usage*` theo cùng pattern.
- Render: `el()/clear()/esc()`; stat qua `renderStatCards` (`app.js:1792`);
  skeleton `skeletonCards`; empty `emptyState`; stale `.qstale`; toast
  `toast(kind)`; bảng = CSS grid `.rt-evgrid/.evhead/.evrow` (không `<table>`).
- **Không có chart lib.** Trực quan hiện: `.qbar` progress, `.qbuckets`
  mini-column theo ngày (`usageHistoryBlock` `app.js:4198-4239`),
  `.quse-row` bar list. CSP `script-src 'unsafe-inline'`; asset self-contained
  — chart phải inline SVG/canvas tự vẽ, không CDN.
- Theme: `<html data-theme>`; token trong `app.css:8-240`; i18n dictionary
  `app.js:93-1140` (cần thêm key cả `en` + `vi`).
- UI compose 1 file từ 3 asset (`ui.go`); asset cấm `</style`/`</script`.
- Poll mẫu: routing 5s `RT_POLL_MS`, silent + `viewSig` + focus-token.
- Test UI: `TestUIComposedAssets`, `TestUIAutoConnectDiscipline` (cấm
  localStorage.setItem/postMessage/eval/location.search); node `poc/tests/
  ui_*.mjs` extract hàm thật bằng `vm.runInContext`.

## 3. Router lifecycle & hook points (lane A — verified)

### 3.1 Flow

- `Service.Execute` → `Router.Execute` (`router.go:798`): `resolve` → loop
  `enabledTargets(vm)` → `admit` → `execOne` (`:843`) → `settle` (`:402`) →
  `record` + `rewriteResponseModel` → fatal→return; else `record("fallback")`.
- `Service.ExecuteStream` → `Router.ExecuteStream` (`:883`): `admit` →
  `streamOne` (`:922`) → `settle` → return headers ngay khi stream mở;
  `go r.pump` (`:981`, pump `:1018-1072`).

### 3.2 IDs hiện có (rất mỏng)

- `req.HostCallbackID` (`executor.go:67-68`, fill ở `dispatch.go:212`) —
  gần nhất với "logical request id"; bound ở wire `host_callback_id`
  (`router.go:851,:930`).
- `streamID` (client-facing), `hostStreamID` (opened.StreamID `:938`).
- **Không có attempt ID/struct** — chỉ có index vòng lặp; không có
  request-level decision snapshot.

### 3.3 Usage hiện tại = opaque

- `hostModelExecResponse{StatusCode,Headers,Body}` (`:216-220`) — không
  field usage; body chỉ parse ở `rewriteResponseModel` (`:727-738`) để
  stamp `doc["model"]`. **Không nơi nào đọc `.usage`** trên path
  `host.model.*`.
- Non-stream non-2xx: `resp.Body` discard (`:865-873`) → nếu attempt fail
  sau khi đã consume tokens, usage không quan sát được.
- Stream: `hostModelStreamReadResponse{payload,error,done}` (`:232-236`);
  `deframe` (`:742-748`) chỉ strip `data:` prefix đơn — payload multi-frame/
  partial sẽ miss usage (ghi nhận `usage_missed`). `router.pump` KHÔNG có
  recover (khác `executor.pump` `stream.go:208-213`) → defer `:1019` là
  điểm finalize duy nhất chạy cả khi panic.
- Chunk `[DONE]` passthrough; stream success ghi history NGAY khi mở
  (`:905-907`), outcome thật chỉ có trong pump.

### 3.4 Fallback classification (đã có, tái dùng)

- `classify` (`:588-634`) + `classifyStreamFailure` (`:640-650`): 429→
  cooldown 30s (nâng `RetryAfterSeconds`), 408/5xx→30s, 4xx khác→fatal,
  "context canceled"→noCooldown. `streamQuotaRe` (`:579`) detect quota
  trong flattened string.
- `targetError{status,fatal,cooldown,noCooldown,err}` (`:562-575`).

### 3.5 History

- `RouteEvent{Time,Alias,Target,Event,Status,Reason}` (`:114-121`), ring
  cap 256, `record()` dưới `r.mu` (`:166-181`), `Recent(n)` `:184-195`.
  Events: success/fallback/exhausted/quota_hold/probe_*; fatal 4xx KHÔNG
  record. Chưa có duration/request-id/attempt-index/usage.

### 3.6 Snapshot semantics

- `routing` truyền by value → target list của request đang chạy cố định.
  Nhưng `deps`/`r.caller()` resolve live → `quotaHold`/`CheckBinding` có
  thể thấy config mới. Record usage phải snapshot `{alias, target.Model,
  target.Provider, target.Reasoning, index}` tại thời điểm attempt — thỏa
  yêu cầu "historical identity".

### 3.7 Hook points đề xuất (file:line)

1. **Non-stream**: trong `Execute` loop sau `execOne`+`settle` (`:820-828`)
   — khi `terr==nil`, gate `bytes.Contains(resp.Body,"\"usage\"")` → parse
   usage → notify observer `{requestID, alias, target, provider, reasoning,
   index, probe, status, dur}`.
2. **Stream per-chunk**: trong pump `emit` (`:1030`, sau `deframe`, trước
   `RewriteChunkModel`) — `bytes.Contains(data,"usage")` → accumulate vào
   attempt accumulator (1 struct per attempt).
3. **Stream finalize**: extend `defer` tại `:1019` — pump nhận attempt ctx
   từ `streamOne` `:981`; finalize dur/chunks/finishMsg/acc; phải
   `sync.Once`-guarded (idempotent 1 lần, kể cả panic path).
4. **Attempt outcome chung**: `settle` (`:402-418`) — truyền attempt ctx vào;
   stream chỉ biết "opened" → outcome thật vẫn cần hook 3. Pre-commit
   stream failures (`:958-979`) ghi attempt fail + flag
   `may_have_consumed=true` khi `stream_id` đã mở.
5. **Event counters** (fallback/exhausted/quota_hold): tap `record()`
   `:166-181` — chỉ enqueue non-blocking (đang dưới `r.mu`).

### 3.8 stream_options.include_usage — đường truyền thực tế

- Router path: plugin → `host.model.execute_stream` → host chạy lại
  **executor của plugin** cho target model (provider-hub instance model) →
  executor gọi real upstream OpenAI-compat qua `PrepareChatRequest` +
  `ensureStreamUsage` (`providers/providers.go:435-453`), inject
  `stream_options.include_usage=true` khi client chưa set.
- => Có khả năng cao usage chunk **đã chảy ngược** từ upstream qua
  `host.model.stream_read` về pump mà KHÔNG cần inject trong `targetBody`.
  Cần verify bằng PoC trên host thật: usage chunk có sống sót qua
  stream_read → deframe không.
- Chỉ nếu PoC chứng minh bị drop mới cân nhắc inject trong `TargetBody`
  (wire-behavior change; spec cấm inject nếu gây regression).
- Mock upstream `poc/mocks/main.go:944` gate `streamWantsUsage` → nếu
  executor inject sẵn thì mock trả usage chunk cho mọi stream — phù hợp
  để test E2E mà không cần sửa mock.
- Entry/exit protocol trong router path luôn OpenAI (`OpenAIProto`,
  `executor.go`), `ExecutorInputFormats=["chat-completions"]` → usage
  schema phía plugin luôn OpenAI-style `{prompt_tokens,
  completion_tokens, total_tokens, *_tokens_details}` — biến thể theo
  upstream vẫn phải normalize lenient.

## 4. SDK usage.handle & storage (lane B — verified, quyết định: KHÔNG dùng)

Host SDK 8.1.4 checkout `/tmp/opencode/cliproxy-v8.1.4` @ `38fe929`.

### 4.1 usage.handle tồn tại nhưng không đủ coverage cho smart path

- `UsageRecord` (`sdk/pluginapi/types.go:1862-1928`) có input/output/
  cached/reasoning/total + model + timestamps — schema phù hợp.
- `usage.handle` async, mất `Failure.Code` (category phải suy từ status).
- **Vấn đề chí mạng**: host suppress record cho **nested plugin-executor
  calls**. Smart path = client gọi virtual model → plugin executor →
  `host.model.execute*` → host chạy lại executor của plugin cho target
  (nested). `nestedTracker` đánh outer call là "plugin-internal" nên:
  - record **outer** (virtual model) bị suppress khi nested execution;
  - attempt **inner** qua plugin executor **không tạo reporter** → không
    emit record nào.
- Hệ quả: không một UsageRecord nào xuất hiện cho request smart-routed
  qua usage.handle. Nó cũng không có metadata/attempt index để phân biệt
  target 1 vs target 2 trong fallback.
- => **Không đăng ký `usage_plugin`** (`WireCapabilities.UsagePlugin`
  giữ false). Authoritative source = usage trong response của từng
  attempt tại router (§3.9 đã chứng minh bằng PoC). Native usage chỉ
  được ghi nhận là không đủ coverage — không cộng, không dùng làm source.

### 4.2 Native usage queue — cũng không dùng

- `/observability/usage/queue`: in-memory, TTL ~60s, destructive pop,
  scope host-level (không per-target), cùng pipeline bị suppress ở trên.

### 4.3 Storage capabilities

- Host không cấp plugin storage/persistence API nào.
- `Host.AuthDir` xuất hiện qua `ExecutorRequest.Host` nhưng plugin chưa
  mirror → dùng `s.authDir()` (discover từ auth paths, §5.2).
- => Storage = SQLite pure-Go `modernc.org/sqlite v1.59.0` trong
  `<auth-dir>/provider-hub.usage.db`. PoC c-shared: build
  `libusagepoc.so` (10MB), `runTest rc=0`, WAL + `INSERT OR IGNORE`
  dedup PASS (`/tmp/opencode/usage-poc/`).

## 5. Test harness & persistence (lane D — verified)

### 5.1 Mocks đã sẵn (không cần server mới)

- `poc/mocks/main.go`: non-stream trả `usage{3,3,6}` (`:1118`); stream emit
  usage chunk khi `stream_options.include_usage` (`:918-934`,
  `streamWantsUsage :944`); fixture SSE `m-stream-*` (`:797-886`);
  `__force429__`/`m-429` per-key-once; `GET /__debug/requests` để assert.
- `scriptedCaller` (`router_test.go:24-50`) nhận mọi `host.model.*` method
  — đủ cho unit test per-attempt, cả fallback chains.
- FakeSink `sink` (`router_test.go:101-131`), `fakeClock` (`:973`),
  `waitFor` (`:990`).

### 5.2 Persistence hiện có (pattern bắt buộc theo)

- Mọi file plugin ghi đều trong **auth-dir** (học từ `host.auth.list`/
  `host.auth.save` path — `service.go:172-196` `discoverAuthDir`).
- Pattern atomic: `path+".tmp"` → `os.Rename`, **0600**
  (`manage.go:131-148` persistOverlay; `connect.go:887-906` cc-meta;
  `secrets.go` non-atomic nhưng đó là ngoại lệ cũ).
- File non-`.json` không bị host watcher đục; `.json` bị canonicalize/scan.
- Docker test host: auth-dir `/CLIProxyAPI`→`/opt/docker/cliproxyapi/auths`
  persistent; file ngoài 4 mount **không** persistent. => Analytics DB phải
  đặt trong auth-dir (hoặc sub-dir `provider-hub-data/` plugin tự
  `MkdirAll`).
- Config: thêm section `analytics:` vào `rawConfig` + `knownTopLevelKeys`
  (`config.go:120-123`) là backward-compatible; sub-keys kebab+snake;
  clamp bounds như `ClampRefreshInterval`. Field CPAMC khai ở
  `dispatch.go:229-233` nếu muốn form.

### 5.3 Regression baseline (tại thời điểm audit — đỏ có chủ đích)

- `go test ./...` exit 1: `internal/cliproxy` + `internal/core/router`
  build fail (WIP intercept/canonical/adaptive-context của lane khác);
  `internal/core/catalog` FAIL 3 test (canonical publish chưa có).
- `go vet ./...` exit 1 cùng nguyên nhân. Subset PASS:
  `core, auth, config, executor, upstream, management, providers`.
- `go test -race -count=1` toàn bộ ~13.8s; subset xanh ~11.2s
  (providers ~9.5s bottleneck).
- Flake đã biết: `TestConnectCallbackErrorBody` bind `:5959` khi chạy
  song song — retry xanh; tránh 2 `go test` cùng lúc.
- Logs: `/tmp/opencode/baseline-usage-{test,vet,race}.log`.

### 5.4 Suy ra storage cho analytics

- Host không cấp plugin storage API → tự ghi trong auth-dir.
- Hai phương án khả thi:
  a) **SQLite (modernc.org/sqlite, pure-Go)** — query linh hoạt cho
     timeseries/group-by; phải verify build `c-shared` + WAL + container.
  b) **JSONL append + aggregate index** — không dep mới, đơn giản, giới
     hạn query (scan tuyến tính) — đủ cho 90 ngày nếu aggregate daily.
- Quyết định chính thức ở PLAN sau khi cân với yêu cầu query filters.

### 3.9 PoC evidence — pipeline đã chuyển usage (host 8.1.4, PoC 18317, 2026-11-27)

Đo trên host PoC đang chạy 0.7.1, mock-upstream mặc định 9901–9903:

- `POST /v1/chat/completions` `model=ollama-cloud/smart/coding-auto`,
  `stream:true` → client nhận chunk
  `{"choices":[],…,"usage":{"completion_tokens":3,"prompt_tokens":3,"total_tokens":6}}`.
- `model=ollama-cloud/m1` (non-smart) stream → cùng usage chunk.
- Non-stream `smart/coding-auto` + `smart/stream-guard` → body `usage`
  nguyên vẹn `{3,3,6}`.
- Hệ quả: usage sẵn sàng để pump sniff **không cần inject**
  `stream_options` ở `targetBody`; authoritative source = usage trong
  response chunk/body của từng attempt tại điểm pump/execute.
- (Pre-existing, không liên quan analytics: mock stream thiếu
  finish_reason → host đuôi thêm error-doc sau usage chunk trên MỌI
  stream, kể cả path không-smart.)

### 5.5 Native host usage (quan sát bên ngoài)

- Config prod `/opt/docker/cliproxyapi/config.yaml` đã có
  `observability.usage.usage-statistics-enabled: true` và plugin
  `cpa-token-analytics` (disabled). => Host có native usage stats riêng —
  phải phân biệt rõ với Provider Hub analytics; không được trộn dữ liệu,
  không dựa vào nó làm source chính (lane B xác minh schema/scope).
