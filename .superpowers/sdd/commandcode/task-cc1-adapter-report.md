# Task CC-1 report — Command Code native adapter core

Status: DONE.

## Đã thực hiện

### Seam / architecture
- `providers.ExecutionDriver` (hook mới trong `providers.go`): `Drive` /
  `DriveStream` — adapter sở hữu toàn bộ request path (transport selection,
  retry, flip, pause_turn). Executor delegate sau `Prepare`:
  `Prepared.driverFor()` + `Prepared.driverInput()` + `Prepared.classifyDriverError`
  (`*providers.ExecError` → `StatusError` verbatim; lỗi khác → generic
  `upstream_unavailable`). `RequestPreparer` bị skip khi adapter là driver.
  `DriveStream` emit `chat.completion.chunk` frames (bare JSON hoặc
  `data: `-prefixed theo `DriverInput.SSEPrefix`), kết thúc bằng `[DONE]`;
  mid-stream failure → synthesized `{"error":{...,type:"upstream_error"}}`
  doc + error close — mirror đúng semantics của `executor.pump`.
- Chọn seam này vì 2/3 codec không OpenAI-shaped và legacy endpoint sống
  ngoài `/v1/chat/completions` — đáp ứng "least executor surgery" của brief:
  executor chỉ thêm ~70 dòng delegate, không sửa luồng passthrough cũ.

### Transports (`commandcode.go`, `commandcode_transport.go`)
- Provider API: `POST /provider/v1/chat/completions` (OpenAI dialect) và
  `POST /provider/v1/messages` (Anthropic dialect, `claude-*`); legacy
  `POST /alpha/generate`.
- Sticky flip keyed `(inst.ID, model, sha256(key)[:8])` trên adapter —
  `pinnedLegacy` map + mutex. `plan:"go"` pin upfront (`ccPlanAliases` đầy
  đủ từ reference plans.ts). Version-gate 403 (minVersion / "out of date")
  check trước plan-gate, fatal, không flip — `ccReadGate` exclusive.
- Headers: legacy = Bearer + `x-command-code-version: 1.84.0` +
  `x-cli-environment: production` + `x-project-slug` (slug từ instance ID —
  hub không có cwd; stable + non-secret) + `x-taste-learning: true`.
  Provider = Bearer + `x-cmd-zdr: 1` chỉ khi `zdr: true`. Không
  User-Agent/x-session-id/traceparent.
- Retry vocabulary port từ retry.ts: `ccClassifyHTTPFailure` (window-limit
  trước → fatal; non-retryable status → fatal; Retry-After honoured ≤60s,
  quá cap → `retry-after-cap` fatal; còn lại retryable-status),
  `ccClassifyStreamError` (isRetryable flag > reported status > terminal
  markers), ladder `max(1s, 500ms·2^attempt)` ≤10s, `maxRetries=2`.
  Lỗi surface qua `ccToExecError` → `ExecError{Code,HTTPStatus,Retryable}`.
- `pause_turn`: ≤5 continuations; legacy re-POST byte-identical body (đóng
  băng 1 lần/call kể cả `threadId`); provider path append resumed assistant
  turn (`ccCollectResumeBlocks` + signature/redacted_thinking/
  reasoning_content rules; block không model được hoặc không resume được →
  `resume-unsupported` 502 fatal). Held-finish / synthesized-usage /
  `turnSettled` / `terminalEndsRead` semantics port đầy đủ.

### Conversion (`commandcode_convert.go`, `commandcode_schema.go`)
- `decodeChatRequest`: OpenAI client body → internal prompt; image parts
  chỉ nhận `data:` URL, gate theo catalog `ccImageModels`, remote URL và
  non-image MIME → `invalid_request`.
- 3 body builders: `ccBuildOpenAIBody` (tools `{type:"function"}`, system
  fold vào messages, `stream_options.include_usage`,
  `reasoning_effort` snap theo efforts advertised), `ccBuildAnthropicBody`
  (system `[{type:"text",cache_control:ephemeral}]`, `input_schema`),
  `ccBuildLegacyBody` (frozen envelope: config stubs, `temperature` default
  0.3, `max_tokens` cap 64000, `threadId` uuid). Unpaired tool call/result
  drop (`ccPairedToolCallIDs`).
- `toCCJSONSchema` port: `kind`/`variants`/`optional`/`nullable`/`literal`/
  `enum`/`element` → clean JSON Schema; recursion bound thay cho
  shared-reference set (input luôn là JSON tree).

### Codecs (`commandcode_stream.go`)
- Legacy parser stateless + finish guards ("other" không raw reason,
  network-failure reason → raise). Finish-less terminal `{"type":"abort"}`.
- OpenAI parser stateful: tool-call arg accumulation, `lastFinishReason`,
  trailing `choices:[]` usage-only chunk chỉ terminal sau finish_reason.
- Anthropic parser: content_block lifecycles, `partial_json` accumulate,
  thinking `signature`/`redacted_thinking`, unmodelled-block tracking,
  `message_delta`/`message_stop` terminal pair.
- Usage mappers: legacy `totalUsage`, OpenAI cache-inclusive, Anthropic
  cache-exclusive (input_total = input + cacheRead + cacheWrite).

### Catalog + config
- `scripts/cccatalog/gen.py` → `commandcode_catalog.go`: 92 entries, 70
  image models, 92 reasoning rows; `commandCodeCatalogVersion =
  ccCLIVersion = "1.84.0"`.
- `config.Instance`/`Spec`/`rawInstance` += `Plan string`, `ZDR bool`
  (YAML `plan`, `zdr`); `AdapterCommandCode` + default base URL
  `https://api.commandcode.ai` + `NormalizeAdapter`.
- `DiscoverModels` trả về toàn bộ catalog (availability do flip/403 quyết
  định, không hide model).

## File thay đổi

- Mới: `internal/providers/commandcode.go`, `commandcode_transport.go`,
  `commandcode_stream.go`, `commandcode_convert.go`,
  `commandcode_schema.go`, `commandcode_gate.go`, `commandcode_emit.go`,
  `commandcode_catalog.go` (generated), `scripts/cccatalog/gen.py`,
  `internal/providers/commandcode{,_convert,_stream,_transport,_pause}_test.go`,
  `.superpowers/sdd/commandcode/task-cc1-adapter-report.md`.
- Sửa: `internal/providers/providers.go` (+ExecutionDriver types, registry,
  callTimeout giữ nguyên), `internal/providers/providers_test.go` (adapter
  count 2→3), `internal/core/executor/executor.go` (+delegate, errors
  import), `internal/core/executor/stream.go` (+driverSink, driver
  branch), `internal/core/config/config.go` (+Plan/ZDR).

## Verify

- `gofmt -l` clean; `go vet ./internal/...` clean;
  `go test -race -count=1 ./internal/...` — tất cả package ok
  (providers 9.3s: catalog/converter/codec/transport/flip/retry/pause/stream
  fixtures, fakes only, không live network).

## Còn lại / concerns

- **Ngoài write-set, sửa tối thiểu trong WIP của lane CC-2** (untracked
  `internal/core/connect.go` + `connect_test.go`) vì gate `go vet`/`go test`
  yêu cầu xanh: (a) `srv.Close()` → graceful async `Shutdown` — `finish()`
  chạy ngay trong `/callback` handler nên hard Close giết in-flight
  response (EOF cho client) — bug thật; (b) drop session record khi
  disconnect xóa credential — status treo "connected"; (c) 4 call-site test
  `mustMgmtErr(t, f())` dùng multi-value trong arg list — không compile.
  Không commit các file này; orchestrator cần merge tay nếu CC-2 cũng sửa.
- `x-project-slug` derive từ instance ID thay vì cwd (hub không có project
  path trên request path) — đã comment trong code.
- Stream opens không đọc được response headers (host stream bridge drop) →
  Retry-After trên stream path vẫn là documented gap, cùng giới hạn của
  executor hiện hữu.
- `Balance`/`UsageReporter` không implement trong CC-1 — `connect.go`
  `ccPlanLookup` xử lý "adapter_unavailable" cleanly; nếu CC-2 muốn plan
  thật lúc connect cần adapter thêm `Balancer` (work tách riêng).

## Addendum — amend binding 2 (catalog regen 1.86.3)

- Owner xác nhận vendor approval (không còn ToS blocker) và yêu cầu catalog
  generate từ `command-code@1.86.3` (npm dist-tags.latest, verify trực tiếp
  registry) thay vì snapshot 1.84.0 của reference repo.
- `x-command-code-version` giờ là `ccCompatVersion` — const tập trung cạnh
  `commandCodeCatalogVersion` trong `commandcode_catalog.go`, alias
  `= commandCodeCatalogVersion` (= `1.86.3`), comment provenance: "the
  command-code CLI version this catalog + wire format is compatible with —
  mirrors FACTS_PACKAGE_VERSION; CLI-identical, vendor-approved; bump khi
  regen catalog". Không còn orphan literal.
- Pipeline regen sống trong repo ta (preferred của owner):
  `scripts/cccatalog/gen.py` được rework thành 2 mode — `--from-files`
  (đọc `models.md` + `cli.mjs` của package, port `parse-facts.mjs` /
  `parse-modalities.mjs` sang Python) và legacy `<ref-repo>`; thêm
  `scripts/cccatalog/refresh.sh` (fetch registry dist-tags → unpkg
  models.md + cli.mjs → gen.py `--prev` = catalog đang commit).
- **Validation parser port**: `parse_input_modalities` Python cho output
  byte-identical với `parse-modalities.mjs` (acorn) trên cli.mjs 1.86.3
  (104 modelIds / 78 image / 100 contextWindows).
- Kết quả catalog 1.86.3: **96 rows** (+5: `minimax/minimax-m3.1-flash`,
  `...:free`, `ornith/ornith-1.5-122b`, `...:free`, `reflection/beam:free`;
  −1: `stealth/cat-jam:free`), 74 image-capable, 94 reasoning entries
  (13 false giữ nguyên), cost đầy đủ (0 missing cell).
- **Ladder/port limits vs reference** (simplified rungs, đã ghi trong
  docstring gen.py): RSC plan-pages rung không port (context: models.md →
  cli contextWindow → carry-forward → loud fail); cost ladder = models.md
  → carry-forward (chỉ id cũ, flag `costSource:"carried-forward"`) → nil
  `"pending"`; models-page Caps Vision rung không port (modalities: cli.mjs
  → carry-forward image flag → text-only). Classification = prev ∨ efforts
  (any-true-wins), không qua RSC/Caps evidence.
- **Carry-forward đã dùng**: context của `zai-org/GLM-5.1`,
  `MiniMaxAI/MiniMax-M2.7`, `Qwen/Qwen3.6-Max-Preview`, `Qwen/Qwen3.6-Plus`
  (1.86.3 models.md vẫn "—" + cli.mjs không có contextWindow) →
  `contextSource:"carried-forward"`, giá trị 200000 từ catalog 1.84.0
  (đúng rung LKG của reference ladder; 1.84.0 resolve qua RSC=200000).
  Không field nào bị bịa: ornith pair không efforts → absent khỏi
  reasoning map (pending), đúng contract.
- Test cập nhật pin: 96/74/94 + `ccCompatVersion == "1.86.3"`.

## Addendum — CC-1b Balancer (gap-fill sau khi CC-2 land)

- `commandcode` giờ implement đủ `Balancer` + `BalanceNormalizer` +
  `BalanceInvalidator` + `UsageReporter` (`commandcode_balance.go`).
- **Chain** (reference `rates-usage/usage.ts`, port): `GET
  /alpha/whoami?limits=1` trước → wave song song `billing/subscriptions`,
  `billing/credits`, `usage/summary` — tất cả scope `?orgId=` khi whoami
  trả org. **Chỉ Bearer** đi kèm (verified usage.ts getJson — spoof header
  chỉ thuộc `/alpha/generate`). Per-leg timeout 25s (reference
  REQUEST_TIMEOUT_MS); deadline caller (ccPlanTimeout 10s) vẫn thắng.
- **Degrade theo leg** (ADR-0011): whoami fail = fail cả chain (identity);
  leg khác fail → absent khỏi composite + `"errors"` sidecar; 0 leg thành
  công = error. Composite `{"whoami","subscriptions","credits","usage"}`
  khớp ladder `ccPlanIDFromBalance` của connect (subscriptions.status-
  gated → credits.credits.planId fallback) — `account.plan` giờ resolve
  "pro" qua đường CC-2 sẵn có, không cần method bổ sung.
- **NormalizeBalance**: Session/Weekly từ `credits.windowLimits`
  (fallback `whoami.limits`), `% = used/cap·100` (upstream không publish
  remaining%), `resets_at` = resetAt epoch theo EPOCH_MS_FLOOR (giây <1e12
  ≤ ms) → RFC3339. Credits = `credits.credits.monthlyCredits/
  remainingMonthly` (+UsedUSD derive, cents-rounded), period từ
  subscriptions.data.currentPeriod{Start,End}. Purchased =
  `purchasedCredits` clamp ≥0.
- **UsageReporter**: `/alpha/usage/summary` → canonical
  `{totals:{request_count,usage_usd,input_tokens,output_tokens}}` mà
  `parseUsageStats` đọc; upstream chỉ có cycle totals (không per-model
  groups/buckets) → Groups/Buckets absent, Weekly-derived window không
  materialize. `totalMonthlyCredits`/`periodBasis` thuộc billing, không
  map.
- **Cache**: `auxBalance`/`auxUsage` keyed `BaseURL\x00key`, TTL 1min
  (ollamacloud convention), lỗi cũng cache; 429 → Retry-After TTL override
  (cap 5min, reuse `retryAfterTTL`). `InvalidateBalance` xóa prefix
  instance → nút quota refresh tái dùng được.
- **Tests** (`commandcode_balance_test.go`, fixtures mirror POC mocks):
  full chain + org-scoped wave + plan ladder compat + normalized windows/
  credits/purchased; subscriptions 404 → credits fallback + errors sidecar;
  whoami 401 → chain error, không wave; all-legs-failed → error; cache TTL
  (2 vòng = 5 hits) + invalidator; 429 Retry-After pin cache; usage
  canonical totals; interface assertions.
- T17e siết lại: assert `.plan == "pro"` (comment + message cập nhật).
  `connect_test.go` comment stale "pre-CC-1" sửa (kỳ vọng giữ nguyên —
  stub upstream của test fail → `fetch_failed`).

## Addendum — CC-1c fix-back (review M1: Retry-After trên chat path)

- **Root cause** (`review-go.md` M1): `upstream.Stream` chỉ expose
  `StatusCode()/Read()/Close()` — `classifyHTTPStatus` nhận `retryAfter=""`
  hardcoded → `ccParseRetryAfterMs`/`ccKindRetryAfterCap` dead code; host
  bridge thực tế đã trả `headers` trên `do_stream` (verified
  pluginhost/host_callbacks.go `rpcHostHTTPStreamResponse`) nhưng
  `hostStream` drop chúng.
- **Fix**: `upstream.Stream` có thêm `Headers() http.Header` (nil cho
  transport không surface). `hostStream` populate từ
  `hostHTTPStreamResponse.Headers`; `directStream` từ `resp.Header` —
  data sẵn có, không bridge change.
- **Wire 1 — commandcode** (`commandcode_transport.go`): failed stream
  open đọc `stream.Headers().Get("Retry-After")` → `classifyHTTPStatus`
  (param `reqHeaders` unused được repurpose thành `retryAfter string`)
  → `ccClassifyHTTPFailure`: wait server-named thay ladder
  500ms·2^n; `> ccMaxRetryDelayMs` → `retry-after-cap` fatal (không retry).
  Dead `facts := ccHTTPError{...}` (review minor #7) dọn cùng hàm.
- **Wire 2 — generic executor** (`stream.go`): non-2xx stream open truyền
  `stream.Headers()` vào `upstreamStatusError` thay `nil` — message bây
  giờ gắn `(retry-after: Ns)` như non-stream path; comment "bridge drops
  them" (stale — host v8.0.35 đã populate) xoá.
- **Tests**: `TestCCRetryAfterHonoredOnStreamOpen` (429+Retry-After:2 →
  sleep record = 2s qua `fastAdapter` waits, không phải 1s ladder);
  `TestCCRetryAfterCapIsFatal` (Retry-After:300 → 1 request, 0 sleep,
  quota_exceeded + "exceeds max retry delay");
  `TestStreamRetryAfterForwardedToMessage` (executor stream path surface
  retry-after trong message). Fake `ccFakeStream`/`fakeStream` có
  `headers http.Header`; `fakeUpstream.onDo` reuse `Response.Headers`.
- Backward-compat: interface gain 1 method — mọi impl là in-repo (2 thật
  + 2 fake); external transport không tồn tại (Upstream là internal seam).
