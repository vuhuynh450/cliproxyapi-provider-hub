# USAGE ANALYTICS — PLAN

Smart Routing Usage Analytics (tab `Sử dụng token`), v0.8.0.

## 1. Nguyên tắc

- Observer độc lập, không đổi quyết định routing/quota/cooldown/fallback/
  reasoning/canonical IDs/OC export. Lỗi analytics không làm fail inference.
- Không lưu prompt/completion/tool args/results/credentials. Chỉ metadata
  token + định danh model + thời gian + trạng thái.
- Missing usage ≠ 0. Không ước lượng bằng context estimator.
- Không double count: virtual và actual model là 2 chiều của cùng bảng
  attempt; native event không được cộng.

## 2. Nguồn usage (quyết định)

| Nguồn | Dùng? | Lý do |
|---|---|---|
| Response non-stream (`host.model.execute` body) | ✅ authoritative | Plugin thấy body từng attempt; PoC xác nhận usage nguyên vẹn. |
| Response stream (`host.model.stream_read` chunk) | ✅ authoritative | PoC: usage chunk `{3,3,6}` sống sót qua host → pump. |
| Native `usage.handle` (8.1.4) | ❌ | Không emit cho smart path: outer record bị `nestedTracker` suppress; nested plugin-executor attempt không có reporter. Chỉ in-memory, không persistent, không custom metadata. Sẽ không đăng ký `usage_plugin`. |
| Native usage queue `/observability/usage/queue` | ❌ | In-memory 60s, destructive pop, scope host-level — không phải per-target. |
| Context estimator | ❌ | Không phải actual usage. |

Không inject `stream_options` trong router (PoC chứng minh không cần, tránh
wire-behavior change). Nếu tương lai upstream không trả usage: ghi
`missing`, không bịa.

## 3. Hook points (router)

Thêm `Options.Usage usage.Observer` (nil = tắt, zero overhead). Router tạo
`requestID` nội bộ (`usage.NewRequestID`, 16 random bytes hex) tại entry;
`attemptID = requestID + ":" + index` (deterministic → idempotent).

- Non-stream (`Router.Execute` `:798`):
  - `RequestStarted` sau resolve thành công (snapshot alias/display name).
  - Mỗi vòng target: `started := Now()` trước `execOne`;
    `AttemptFinished` sau `execOne` (kể cả fail). Parse body khi
    `bytes.Contains(body, "\"usage\"")`; status/category từ `targetError`
    đã có (`classify`).
  - `RequestFinished` trong `defer` sau loop (status success/exhausted/
    failed, attempt_count, skipped_targets, selected_target).
- Stream (`Router.ExecuteStream` `:883`, `streamOne` `:922`, `pump` `:1018`):
  - `RequestStarted` sau resolve.
  - Mỗi target: tạo attempt ctx (meta snapshot + start time) trước
    `streamOne`. Pre-commit failure → `AttemptFinished` ngay (status theo
    classify; `may_have_consumed=true` nếu stream đã mở).
  - Pump: sniff usage từ `data` sau `deframe`, trước `RewriteChunkModel`
    (không đổi bytes gửi client); accumulate **last-wins**, không cộng dồn.
    Finalize attempt + request trong `defer` (idempotent `sync.Once`), kể cả
    panic path. Không recover panic (giữ nguyên behavior hiện tại).
  - Pump signature nhận attempt/request tracker; `streamOne` gắn tracker
    trước `go r.pump`.
- Skip target do cooldown/hold: tăng `skipped_targets` (không tạo attempt —
  không phải inference). Không gán nhãn "context skip" (adaptive context
  chưa hoạt động; không bịa metric).

Usage parse:
- Non-stream: JSON body top-level `usage` (OpenAI), lenient keys.
- Stream: mỗi payload có thể bare JSON / `data:` prefix / nhiều dòng;
  tách từng dòng `data:`, parse JSON, tìm `usage` top-level; bỏ `[DONE]`,
  error-doc. **Last non-empty usage wins**; field nào lần cuối thiếu thì
  giữ giá trị trước đó (merge field-wise). Test: usage-only final chunk,
  cumulative events, duplicate final event, fragmented frames.

## 4. Chuẩn hóa token (normalize)

OpenAI (ưu tiên, entry/exit protocol luôn `openai`):
```
input  = prompt_tokens
output = completion_tokens
cached = prompt_tokens_details.cached_tokens
reason  = completion_tokens_details.reasoning_tokens
total   = input + output        (KHÔNG + cached/reasoning)
reported_total = total_tokens   (giữ riêng để đối chiếu)
```
Fallback keys (lenient): `input_tokens`, `output_tokens`, `cached_tokens`,
`cache_read_input_tokens`/`prompt_cache_hit_tokens`,
`cache_creation_input_tokens`, `reasoning_tokens`/
`output_tokens_details.reasoning_tokens`.

Anthropic-ish detection: nếu không có `prompt_tokens` nhưng có
`input_tokens`: `input = input_tokens + cache_read + cache_creation`
(theo semantics Anthropic), cached = cache_read, cache_write =
cache_creation. Reasoning luôn là tập con của output.

- `cache_write` lưu riêng, **không** cộng vào total (đã nằm trong input
  theo công thức trên).
- Total canonical = input + output khi biết ít nhất một phía; nếu chỉ có
  `total_tokens` → dùng reported total, completeness `partial`.
- Giá trị âm/không hợp lệ → bỏ field (NULL), không clamp thành 0.
- int64; chống overflow khi cộng (dùng int64 và validate < 1e15/field).
- Completeness: `reported` (input+output+total nhất quán) | `partial`
  (thiếu field) | `missing` (không có usage object).

## 5. Data model (SQLite, `internal/core/usage/`)

DB: `<auth-dir>/provider-hub.usage.db` (non-`.json`, host watcher bỏ qua;
auth-dir = mount persistent). WAL, `busy_timeout=3000`, `synchronous=NORMAL`,
`foreign_keys=OFF` (ghi async, không cần FK), file 0600.

```sql
CREATE TABLE usage_requests (
  request_id TEXT PRIMARY KEY,
  virtual_model_id TEXT NOT NULL,
  virtual_model_name TEXT NOT NULL,
  started_at INTEGER NOT NULL,      -- unix milliseconds UTC
  completed_at INTEGER,             -- NULL khi in_progress
  duration_ms INTEGER,
  status TEXT NOT NULL,             -- in_progress|success|failed|exhausted|interrupted
  stream INTEGER NOT NULL DEFAULT 0,
  attempt_count INTEGER NOT NULL DEFAULT 0,
  skipped_targets INTEGER NOT NULL DEFAULT 0,
  selected_target TEXT,
  fallback_reason TEXT
);
CREATE INDEX idx_requests_started ON usage_requests(started_at DESC, request_id DESC);
CREATE INDEX idx_requests_virtual ON usage_requests(virtual_model_id, started_at);

CREATE TABLE usage_attempts (
  attempt_id TEXT PRIMARY KEY,      -- request_id:index (idempotent)
  request_id TEXT NOT NULL,
  attempt_index INTEGER NOT NULL,
  virtual_model_id TEXT NOT NULL,
  virtual_model_name TEXT NOT NULL,
  target_model_id TEXT NOT NULL,
  target_provider TEXT NOT NULL,
  reasoning TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  completed_at INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  input_tokens INTEGER,             -- NULL = unknown
  output_tokens INTEGER,
  cached_input_tokens INTEGER,
  cache_write_tokens INTEGER,
  reasoning_tokens INTEGER,
  reported_total_tokens INTEGER,
  total_tokens INTEGER,             -- canonical input+output (hoặc reported)
  status TEXT NOT NULL,             -- success|failed
  error_category TEXT NOT NULL DEFAULT '', -- quota|transient|fatal|canceled|unknown
  error_status INTEGER NOT NULL DEFAULT 0,
  may_have_consumed INTEGER NOT NULL DEFAULT 0,
  usage_source TEXT NOT NULL,       -- response_body|stream_chunk|none
  usage_completeness TEXT NOT NULL  -- reported|partial|missing
);
CREATE INDEX idx_attempts_started ON usage_attempts(started_at DESC);
CREATE INDEX idx_attempts_request ON usage_attempts(request_id);
CREATE INDEX idx_attempts_virtual ON usage_attempts(virtual_model_id, started_at);
CREATE INDEX idx_attempts_target ON usage_attempts(target_model_id, started_at);
```

Meta: `PRAGMA user_version` cho migration; bảng `usage_meta(key,value)`
lưu `collecting_since`, `last_retention_at`.

Không lưu: auth id, API key, host callback id, error message, URL,
response body, model config đầy đủ. `target_provider` là provider key cấu
hình (không phải credential).

Identity policy: `virtual_model_id = req.Model` (`smart/<alias>` public ID);
đổi tên alias → ID mới → lịch sử tách; xóa rồi tạo lại cùng alias → cùng
ID → lịch sử nhập lại (documented). `virtual_model_name` snapshot tại thời
điểm request.

## 6. Async writer / failure isolation

- `Collector` bounded channel (default 8192 records), worker batch
  transaction mỗi 256 records hoặc 1s (configurable), `Store` chỉ worker
  truy cập ghi.
- Record* non-blocking: `select { case ch <- rec: default: drop++ }`;
  callback bọc `recover` để panic analytics không lan vào inference.
- Không đóng channel khi Stop (tránh send-on-closed); cancel worker +
  flush timeout 2s; queue đầy thì drop có đếm.
- DB lỗi: batch fail → đếm `write_errors`, giữ worker sống, retry batch
  sau; log rate-limited. Không block, không panic.
- Startup: `UPDATE usage_requests SET status='interrupted' WHERE
  status='in_progress'` (crash recovery).
- Lazy open: auth-dir chưa biết → disabled + status error; retry mỗi 30s
  (không ảnh hưởng request path).
- Retention: job mỗi 6h + lúc khởi động; xóa `usage_attempts` +
  `usage_requests` cũ hơn `retention-days` (default 90, clamp 1–3650)
  theo `started_at`; giữ nguyên dữ liệu mới hơn. MVP **không** daily
  aggregate (spec §8.3 cho phép) — status trả `oldest_retained_at` để UI
  hiển thị "Tất cả thời gian còn được lưu". Document giới hạn này.

## 7. Config (backward compatible)

```yaml
analytics:
  enabled: true          # *bool, default true
  retention-days: 90     # clamp 1..3650
  queue-size: 8192       # clamp 1024..65536
  db-path: ""            # optional override; default <auth-dir>/provider-hub.usage.db
```
Thêm vào `rawConfig` + `knownTopLevelKeys`; kebab+snake; `ConfigFields`
(CPAMC) thêm `analytics` object (optional). Config cũ không có section →
default enabled, DB trong auth-dir.

## 8. Management API

Prefix `/plugins/provider-hub/usage...` (host mount `/v0/management`), GET
only (auth host middleware). Query chung:
`from`,`to` (RFC3339 hoặc `YYYY-MM-DD`), `timezone` (IANA, default UTC),
`virtual_model`, `target_model`, `provider`, `status`.

| Endpoint | Nội dung |
|---|---|
| `GET /usage/status` | enabled/healthy, collecting_since, oldest_retained_at, retention_days, dropped_records, write_errors, queue_depth, db_size_bytes, last_write_at, error (sanitized) |
| `GET /usage/summary` | totals tokens/requests/attempts/success/failed/fallback/primary/missing/skipped/avg duration/coverage |
| `GET /usage/timeseries` | `granularity=auto|hour|day`, rows `{bucket,target_model_id,total,input,output}` + series order top-N |
| `GET /usage/virtual-models` | row per virtual + `targets[]` (model, provider, reasoning, tokens, attempts, share, missing) |
| `GET /usage/models` | row per target+provider + optional `virtuals[]` breakdown |
| `GET /usage/requests` | `limit` (default 50, max 200) + `cursor` (opaque base64 `ts:id`); rows + attempts[] |
| `GET /usage/export` | `kind=requests|virtual-models|models`, `format=csv`; UTF-8 BOM, CRLF, formula-injection guard, cap 50k rows, Content-Disposition `provider-hub-usage-<kind>-YYYY-MM-DD.csv` |

Validate: date range ≤ 366 ngày (export ≤ 90 ngày), limit bounds,
timezone load, model/provider length ≤ 200, cursor decode. Parameterized
SQL only. Errors theo convention `Err(400, code, message)`.

Semantics:
- Summary tokens từ **attempts** (một nguồn duy nhất); requests từ
  **usage_requests**; không cộng virtual+actual.
- `attempt_count` = số attempt thực sự gọi upstream; `skipped_targets`
  = target bị cooldown/hold trước khi gọi; context skip không tuyên bố.
- fallback: requests có `attempt_count > 1`; `fallback_reason` =
  error_category của attempt đầu fail (hoặc `cooldown_skip` khi attempt
  đầu bị skip).
- recovery/failback: chỉ expose `primary_selections` (attempt index 0
  thành công) + `fallback_requests`; không suy đoán per-session failback.
- Timezone: timestamps lưu UTC; bucket SQL dùng offset tại `from`
  (DST trong range → lệch bucket, documented).

## 9. UI

Tab thứ 3 `#hubtab-usage` (`Nhà cung cấp | Định tuyến | Sử dụng token`),
panel `#viewUsage`, giữ design system hiện có (stat cards, chips, CSS grid
table, empty/skeleton/stale/toast, theme tokens, i18n en+vi).

- Header + `Làm mới` + `Xuất CSV` (menu 3 loại).
- Filter bar dùng chung: preset Hôm nay/Hôm qua/7 ngày/30 ngày/Tháng
  này/Tất cả/Tùy chỉnh; select virtual model, target model, provider.
  Mọi component đọc cùng `hub.usageFilter`.
- 4 stat cards: Tổng token, Tổng request, Input, Output; secondary:
  cached, reasoning, success rate, fallback, missing usage, coverage.
  Token format `850`, `12.5K`, `256K`, `1.25M`, `42.85M`, `1.02B`; tooltip
  giá trị chính xác; export không làm tròn.
- Time-series chart: inline SVG stacked bars theo target model (top 8 +
  "Khác"), legend, hover tooltip, màu ổn định hash(model id), light/dark,
  responsive; không CDN.
- Distribution: horizontal bars (`%` + tokens) theo target trong range.
- Virtual model cards: expandable, target breakdown kèm reasoning
  (Mixed nếu nhiều level), target đã xóa vẫn hiện (từ records), share %.
- Actual model table: sort total/requests, search, filter provider,
  expand xem breakdown virtual.
- Request history: bảng + expand attempts; cột thời gian, virtual, actual,
  reasoning, input, output, total, duration, status; missing hiển thị "—".
- Empty/partial/storage-error states đúng spec; hiển thị collecting_since.
- Auto-refresh 30s chỉ khi tab active + document visible; dừng khi đổi tab
  hoặc ẩn; refresh tay luôn có.

## 10. Tests

- Unit: normalize (OpenAI/Anthropic-ish/cached/reasoning/missing/partial/
  total-only/overflow), collector queue-full/drop/flush/concurrent/panic,
  store schema/idempotency/migration/retention/queries/timezone, CSV
  escaping/formula injection/size cap, redaction (không có secret field).
- Router scenarios A–H (scriptedCaller): A single; B fallback missing;
  C both attempts tokens; D cached+reasoning = input+output; E stream
  (usage-only final, multiple cumulative, fragmented, missing, cancel,
  stream error, duplicate final, error after commit); F native-vs-parser
  dedup (native không được cộng; không đăng ký usage_plugin); G 50
  concurrent requests IDs unique/no cross-attribution (race); H đổi
  config giữa chừng → snapshot giữ nguyên.
- I persistence: reopen DB, retention, plugin restart trên PoC.
- J failure isolation: read-only DB path, disk error (closed db), queue
  full → inference vẫn 200.
- K UI: Go composed-asset tests + node helper tests + Playwright E2E trên
  PoC (tab, filter, cards, chart, expand, export, empty, theme, responsive).
- Integration `poc/tests/integration.sh` thêm block T18+: non-stream +
  stream qua `smart/coding-auto` → `/usage/summary` khớp mock 3/3/6;
  fallback `stream-guard` (target 1 fail, target 2 ok) → 1 request,
  2 attempts, fallback=1; CSV headers/escape; restart giữ data.
- Regression: `go test ./...`, `go test -race ./...`, `go vet ./...`,
  `make build`, staging PoC. Baseline đỏ pre-existing (adaptive-context
  WIP) phải được xử lý trước Definition of Done.

## 11. Lanes & thứ tự

1. **backend** (`internal/core/usage/`): types/normalize/store/collector/
   query/csv + unit tests.
2. **router** (`internal/core/router/router.go`, `service.go`, `config/`,
   tests): hook + config + wiring (import package usage).
3. **api** (`internal/management/management.go`, `internal/core/manage.go`,
   tests): routes/query/export.
4. **ui** (`internal/management/assets/*`): tab/filters/charts/tables/CSV
   download/i18n/theme.
5. **verify**: integration T18+, Playwright, race/vet/build, perf đo
   overhead, docs, RC 0.8.0.

Lanes 1–4 chạy song song với API skeleton đã chốt trong `usage/types.go`;
reconcile + verify sau khi merge. Không lane nào sửa file của lane khác.

## 12. RC & deploy

- Version 0.8.0 (`Makefile`, `CHANGELOG`), build RC riêng
  `provider-hub-v0.8.0.so` + SHA256; **không** overwrite production,
  không restart production, không push/publish khi chưa phê duyệt.
- Docker 8317 là test env: sau khi pass unit + PoC + Playwright, cài RC
  và verify UI (được phép theo phê duyệt trước cho test host).
- Rollback: giữ `provider-hub-v0.7.1.so` + DB file là additive (xoá DB
  không ảnh hưởng routing).
