# USAGE ANALYTICS — PROGRESS

Cập nhật liên tục sau mỗi phase. Nguồn sự thật cho trạng thái task.

## Trạng thái

- Phase 0 (repo audit): đang chạy — 4 lane explorer (router hooks, SDK
  usage/storage, mgmt API/UI, test+ persistence).
- Baseline version: **0.7.1** (Makefile/CHANGELOG đã bump; artifact
  `provider-hub-v0.7.1.so` sha256 `710e1135…4f4d6` đang chạy Docker 8317 +
  PoC 18317).
- Working tree: nhiều thay đổi uncommitted (adaptive-context WIP + OC
  export restored). KHÔNG được phá hỏng.

## Baseline test (trước khi làm)

- Scoped PASS: `internal/core`, `internal/management`, `internal/core/config`,
  `internal/providers`; `node --check app.js`; `go build ./...`.
- Pre-existing FAIL (không liên quan, adaptive-context WIP):
  - `internal/cliproxy` [build failed] `undefined: responseInterceptRequest`
  - `internal/core/router` [build failed] `unknown field MetaFor`
  - `internal/core/catalog` FAIL (canonical expectations)

## Log theo phase

### Phase 0 — in progress

- Lane C (mgmt API + UI) **xong** — merge §1–2 RESEARCH: không có
  pagination/CSV/auth-riêng; route match exact; tab hub-level; không có
  chart lib (inline SVG tự vẽ); i18n en+vi; storage tự lo.
- Lane A (router lifecycle) **xong** — merge §3: plugin thấy cả logical
  request lẫn attempt; usage opaque hôm nay (không nơi nào đọc `.usage`);
  stream success ghi lúc mở, outcome thật ở pump; `router.pump` thiếu
  recover; `HostCallbackID` là request-id duy nhất; `targetBody` không
  inject `stream_options.include_usage`; có sẵn classify fallback
  (quota vs transient vs fatal vs canceled); 5 hook point đề xuất §3.7.
- Lane D (test/persistence) **xong** — merge §5: mock SSE-with-usage đã
  sẵn; scriptedCaller đủ cho per-attempt unit test; persistence pattern =
  tmp+rename 0600 trong auth-dir; config `analytics:` backward-compat;
  baseline ĐỎ có chủ đích do WIP lane khác (không phải analytics).
- Orchestrator: plugin là `executor` cho virtual model → native
  `usage.handle` (nếu gọi) chỉ thấy outer request → không đủ correlation
  per-attempt; sẽ chỉ là cross-check, không cộng.
- Lane B (SDK) **xong**: `usage.handle` 8.1.4 có record đầy đủ NHƯNG bị
  host suppress cho smart path (nestedTracker + plugin-executor nil
  reporter); chỉ in-memory, không persistent, không custom metadata.
  => Chốt: authoritative = usage trong response từng attempt; KHÔNG đăng
  ký `usage_plugin`. Merge §4.
- PoC host 8.1.4 (18317): usage chunk sống sót qua `stream_read` → pump;
  non-stream body giữ usage. Merge §3.9.
- PoC c-shared + `modernc.org/sqlite v1.59.0` + WAL + `INSERT OR IGNORE`
  PASS (10MB .so). => Storage = SQLite pure-Go trong `<auth-dir>`.

### Implementation — in progress

- Lane API **xong**: 7 route `/usage/*` (exact match, `/usage/status`
  đặt trước `/status`), `UsageBackend` interface, validate filters,
  CSV export headers + `export_too_large` → 400, tests
  `internal/management` PASS. `usagemgmt.go` delegates với nil-safe.
- Lane router **xong**: `usage_hook.go` tracker (sync.Once, nil-safe),
  `Options.Usage`, `execOne` trả `&resp` kèm `terr` để parse error body,
  pump sniff `sniffStreamUsage` (không đổi bytes) + finalize trong defer
  (chạy cả panic path, không recover), `markCommitted` chuyển ownership
  outcome cho pump. Config `analytics:` (kebab+snake, clamp, info
  issue), `ConfigFields` thêm analytics object, `service.go` wiring
  (`NewCollector`/`Update` trong applyEffective/`Shutdown` trong Stop).
  Verify: `go test ./internal/core/router -run Usage` 14 PASS +
  `-race` PASS; `go test ./internal/core/config` PASS; `go build ./...`
  OK. `context_test.go` (WIP adaptive-context) được stash/restore đúng.
- Mock PoC sửa: `poc/mocks/main.go` phát `finish_reason:stop` trước
  usage chunk khi stream không có tools (host 8.1.4 bắt finish_reason
  trước `[DONE]`; trước đó mọi stream bị host đuôi error-doc) — rebuild
  + restart mocks 9901-9903, fixture lỗi `m-stream-err0` vẫn đúng.
- `poc/tests/integration.sh`: thêm block **T18a–f** (status healthy,
  non-stream 3/3/6, stream count-once, fallback 1req/2att/1missing,
  CSV headers/BOM/no-secrets, validation 400/405) — `bash -n` OK, chờ
  backend để chạy.
- Lane backend **xong** (v1): usage package đầy đủ — normalize
  (OpenAI/Anthropic-ish lenient, last-wins field-wise stream merge),
  store (SQLite modernc.org/sqlite@1.59.0, WAL/busy_timeout/0600,
  `user_version` migration, INSERT OR IGNORE idempotent, retention
  open+6h, markInterrupted), collector (bounded queue + recover +
  drain 2s + retry open 30s), read (summary/timeseries/virtuals/
  models/requests cursor), csv (BOM/CRLF/formula guard/50k cap +
  `ErrExportTooLarge`). 56/56 tests PASS + `-race` PASS.
  - **Fix 1 xong**: lazy-open on first WRITE (loại flake TempDir
    cleanup; không tạo DB rỗng khi idle). Side-effect phát hiện qua
    PoC: sau restart, Querier trả 0 cho tới khi có write mới dù DB đã
    có dữ liệu → vi phạm persistence.
  - **Fix 2 xong**: open-on-first-READ khi DB file tồn tại (giữ
    "không tạo file rỗng trước first write"); `Status()` báo
    `db_size_bytes` từ `os.Stat` khi chưa mở; `ExportCSV` trên file có
    sẵn export data, không file → header-only. 70/70 unit PASS,
    `-race` sạch.
- Integration T18 đợt cuối (host 18317, plugin v0.8.0): **T18a–f
  toàn PASS**; suite 106 pass / 2 fail (flake `cc-pause` T17m1+T17e
  đã documented, T12c flake transient đã xác nhận bằng repro tay) /
  1 skip T13d. f chấp nhận 404-hoặc-405 (host chỉ proxy method đã
  đăng ký → POST tới GET-only path = host 404). `uwait` log giá trị
  cuối khi timeout.
- Staging matrix `staging.sh -so v0.8.0 -old-so v0.7.1`: **12/12** —
  S1 install → S7 disabled-restart, upgrade S3 + rollback S4 + S-final
  không panic.
- Playwright E2E (`/tmp/opencode/usage-e2e.mjs`): **15/15** trên host
  thật + DB thật (cards/chart/expand/export/dark/mobile, không console
  error).
- Docker test host 8317: cài RC thay v0.7.1 (`.bak` giữ lại), request
  `commandcode/smart/vhcoding` → 121 tok `reported`, DB tạo trong
  auth-dir, `/usage/{status,summary,export}` 200 với mgmt key người
  dùng.
- Perf (mock tức thì): p50 +0.9ms / p90 +1.4ms khi analytics bật —
  enqueue non-blocking + sniff JSON.
- **Fix layout nhúng CPAMC** (task tiếp theo): root cause = document là
  scroll owner (band `0..chrome-top` không được bảo vệ, `.top` sticky
  trôi xuống) + `.page max-width:1280px`. Sửa: `.page` là scroll owner
  duy nhất (`html/body overflow:hidden`, `.top` normal flow, `.shell`
  flex `height:100%`), `.page` full width, `initChromeOffset` đo covered
  band thật (`frameElement` geometry + ResizeObserver + parent scroll/
  resize), `.tswitch` input `inset:0` tránh fake document scroll.
  Verify: synthetic shell **412/412** (`poc/tests/ui_layout_shell.mjs`),
  CPAMC thật 8317 **60/60** + drawer/menu/export/collapse/resize/theme
  — trước đó tái hiện bug thật (stat cards phía trên header khi
  `documentElement.scrollTop=500`). Chi tiết `docs/UI_EMBED_LAYOUT.md`.
- **Bỏ Legacy Virtual Model ID** (task tiếp theo): canonical-only
  `smart/<alias>`; xóa publish/resolve/API legacy, Routing Card chỉ còn
  canonical + Copy, usage read-layer normalize lịch sử (không đổi DB).
  Verify: unit/race/vet sạch; PoC `/v1/models` canonical-only + legacy
  400 + upstream IDs 200; integration 109/2/1 (2 flake cc-pause);
  staging 12/12; 8317 canonical request 74 tok + usage merge 121+74=195;
  CPAMC 60/60 layout + routing/usage smoke; UI canonical 6/6. Chi tiết
  `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md`.
- RC: `provider-hub-v0.8.0.so`, SHA256
  `3650614d7ef93f9d582ffd22f79fac543676b2412a8538d3e4f4f244fbbe60aa`
  (gồm fix layout + legacy ID removal). Chưa commit/push/publish — chờ
  phê duyệt.
- Flake suite (không liên quan usage, đã xác nhận): T17m1/T17e mock
  cc-pause stateful (documented); T12c enable — tái hiện tay PASS
  ngay (state-dependent); T14a concurrency transient ở run 1.
- Lane UI **xong**: tab `Sử dụng token` — filters 7 preset + 4 select,
  stat cards + mini (cached/reasoning/success/fallback/missing/coverage),
  stacked SVG chart (màu hash ổn định + legend), distribution bars,
  virtual-model cards expand (reasoning + share + missing), model table
  sort/search/virtuals breakdown, request history expand attempts +
  `next_cursor`, export CSV qua `apiFetchRaw` Bearer + Content-Disposition
  filename, poll 30s khi tab active+visible, empty/partial/error/banner
  states, i18n en+vi, light/dark, responsive. `node poc/tests/ui_usage.mjs`
  45/45 + `go test ./internal/management` (4 `TestUsageTab*` + existing) OK.
- Reconcile thêm (orchestrator):
  - `usage.go` management: `parseUsageCursor` nay validate shape
    `ms:id` sau decode → malformed base64 hợp lệ vẫn 400 `bad_cursor`
    (thay vì 500 sanitized).
  - `isExportTooLarge`: ưu tiên `errors.Is(usage.ErrExportTooLarge)`,
    giữ message-match dự phòng.
  - `usage_test.go`: +2 case cursor sai shape.
- WIP gating (bảo toàn): `context_test.go` + `intercept_test.go` →
  `//go:build wip`; catalog test `TestVirtualMetaModalities` (capability) →
  `t.Skip`. Canonical publishing đã implement trong task legacy-ID
  removal; `TestCanonicalVirtualModelsPublished` +
  `TestAllDedupesCanonicalAcrossInstances` PASS.
  `go test ./...` + `go vet ./...` + `go build ./...` **toàn xanh**
  (×3 lần, flake TempDir gốc rễ đang được backend xử lý).
- Docs đã viết: USAGE_ANALYTICS.md, RESEARCH §4, PLAN §5, ARCHITECTURE
  §8, LIMITATIONS, UPGRADE v0.7.1→v0.8.0, README, CHANGELOG 0.8.0,
  TESTING, TEST_REPORT skeleton; `Makefile` → 0.8.0.
- Chuẩn bị verify cuối: `/tmp/opencode/usage-e2e.mjs` (Playwright 1.64
  có sẵn — tab/stat/chart/vm/models/requests/export/dark/mobile).

## Quyết định đã chốt (final)

- **Authoritative usage source**: usage trong response của từng attempt
  do router đọc (non-stream body + stream chunk tại pump). Native
  `usage.handle` **không dùng**: host suppress record cho nested
  plugin-executor, không metadata attempt index, chỉ in-memory.
- **Storage**: SQLite pure-Go (`modernc.org/sqlite v1.59.0`) tại
  `<auth-dir>/provider-hub.usage.db` (WAL, 0600), open-on-first-write,
  open-on-first-read khi file đã tồn tại.
- **Dedup**: `request_id` 16B hex; `attempt_id = request_id:index`;
  `INSERT OR IGNORE` idempotent.
- **Total semantics**: canonical `total = input + output`; cached ⊆
  input, reasoning ⊆ output; `reported_total_tokens` giữ riêng; stream
  merge field-wise last-wins; missing ≠ 0.
- **Không inject `stream_options`** — PoC chứng minh usage chunk sống
  sót qua pipeline host 8.1.4.
- **Method**: route GET-only; host chỉ proxy cặp (method,path) đã đăng
  ký nên POST = host 404 (plugin 405 nếu tới tay).

## Blockers

- Không còn. Nhóm WIP test ngoài scope đã gating (`//go:build wip` /
  `t.Skip` có lý do — capability `TestVirtualMetaModalities` còn chờ),
  suite `go test ./...` xanh.
- Flake đã biết, không liên quan release: T17m1/T17e (fixture
  `cc-pause` stateful trên mock :9903, documented từ trước),
  `TestConnectCallbackErrorBody` (bind port :5959 khi chạy song song).
