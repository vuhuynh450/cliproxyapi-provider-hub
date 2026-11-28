# Usage Analytics (Sử dụng token)

Tab `Sử dụng token` trong Provider Hub hiển thị token **thực tế** mà các
virtual model (smart routing) và từng target model đã tiêu thụ — cùng
request count, attempt count, fallback ratio, missing-usage coverage và
lịch sử request gần đây.

> Quan hệ với host usage: CLIProxyAPI có `observability.usage` riêng
> (in-memory, host-level). Provider Hub analytics là pipeline **riêng,
> độc lập**, ghi per-attempt cho smart routing và persist trong auth-dir.
> Hai nguồn không trộn lẫn; khi smart routing gọi plugin executor nested,
> host usage **không** tạo record cho request đó (đã xác minh trên SDK
> 8.1.4 — xem `docs/USAGE_ANALYTICS_RESEARCH.md` §4).

## Kiến trúc

```
client → /v1/chat/completions (model = smart/<alias>)
        → Router.Execute / ExecuteStream
            ├── usageTracker (per request): RequestStarted
            ├── per target: beginAttempt → host.model.execute(_stream)
            │               → AttemptFinished(attempt, counters)
            └── RequestFinished(status, selected, fallback_reason)
                    │
                    ▼ (non-blocking channel, bounded)
              usage.Collector ── batch tx ──► SQLite (auth-dir)
                    │
                    ▼
        GET /v0/management/plugins/provider-hub/usage/*  →  UI tab
```

Nguyên tắc cứng:

- **Observer thuần**: analytics không tham gia quyết định routing. Mọi
  `Observer` call là non-blocking; panic/lỗi trong analytics không làm
  fail inference; nil observer = zero overhead.
- **Không double count**: virtual và actual model là 2 chiều của **cùng**
  bảng attempt; native host usage không được cộng vào.
- **Missing ≠ 0**: upstream không trả usage thì attempt ghi
  `usage_completeness = missing`, không bịa số.
- **Không lưu nội dung**: không prompt/completion/tool args/results, API
  keys, OAuth, credentials, request body. Chỉ token counts + định danh
  model + timestamps + status category.

## Token semantics

- `total_tokens` canonical = `input + output` (cached là phần của input,
  reasoning là phần của output — **không** cộng lần nữa).
- `reported_total_tokens` giữ riêng `total_tokens` upstream báo để đối
  chiếu audit.
- OpenAI keys: `prompt_tokens`, `completion_tokens`,
  `prompt_tokens_details.cached_tokens`,
  `completion_tokens_details.reasoning_tokens`.
- Lenient fallbacks: `input_tokens`/`output_tokens`,
  `cache_read_input_tokens`, `cache_creation_input_tokens`,
  `prompt_cache_hit_tokens`, `reasoning_tokens`.
- Anthropic-ish (upstream trả `input_tokens`/`output_tokens`): input đã
  gồm cache-read + cache-creation; `cache_write` lưu riêng, không cộng
  total.
- Streaming: merge **last-wins, field-wise** giữa các event có `usage`
  (cumulative events không cộng dồn; field vắng giữ giá trị trước).
- `usage_completeness`: `reported` (đủ input+output) | `partial` (thiếu
  vài counter) | `missing` (không có usage object).
- `may_have_consumed = true` trên stream attempt (RPC đã ra upstream kể
  cả khi lỗi) — dùng khi upstream fail có thể đã bill token.

## Data model (SQLite)

File: `<auth-dir>/provider-hub.usage.db` (non-`.json` nên host watcher
không đục), WAL, `busy_timeout=3000`, `synchronous=NORMAL`, perm 0600.

- `usage_requests`: 1 dòng / logical request — `request_id` (PK, random
  128-bit hex), virtual model id+name snapshot, start/complete (unix ms
  UTC), `status` (`in_progress|success|failed|exhausted|interrupted`),
  `stream`, `attempt_count`, `skipped_targets`, `selected_target`,
  `fallback_reason`.
- `usage_attempts`: 1 dòng / attempt — `attempt_id` (PK,
  `request_id:index` → ghi idempotent), `request_id`, `attempt_index`,
  target model/provider/reasoning snapshot, start/complete/duration,
  token columns (NULL = unknown), `status`, `error_category`
  (`quota|transient|fatal|canceled|unknown`), `error_status`,
  `may_have_consumed`, `usage_source` (`response_body|stream_chunk|none`),
  `usage_completeness`.
- `usage_meta(key,value)`: `collecting_since`, `last_retention_at`.

Semantics:

- `attempt_count` = số target thật sự gọi upstream; `skipped_targets` =
  target bị cooldown/hold trước khi gọi (không tạo attempt — không phải
  inference).
- Fallback request = `attempt_count > 1`. `fallback_reason` = error
  category của attempt fail đầu, hoặc `cooldown_skip` khi slot đầu bị
  skip.
- `primary_selections` = request thành công ở attempt index 0.
- `interrupted` = request còn `in_progress` khi plugin restart (được
  sửa lại lúc startup).

## Management API

Prefix `GET /v0/management/plugins/provider-hub/usage/*` — đọc-only, auth
theo management key của host.

Query chung (mọi endpoint trừ status/export riêng):
`from`, `to` (RFC3339 hoặc `YYYY-MM-DD` — date-only hiểu 00:00 theo
`timezone`; `to` exclusive), `timezone` (IANA, default `UTC`),
`virtual_model`, `target_model`, `provider`, `status`.

| Endpoint | Nội dung |
|---|---|
| `/usage/status` | `enabled`, `healthy`, `collecting_since`, `oldest_retained_at`, `retention_days`, `dropped_records`, `write_errors`, `queue_depth`, `db_size_bytes`, `last_write_at`, `error` |
| `/usage/summary` | `totals{...}` + `coverage{attempts_with_usage, attempts_total, ratio}` |
| `/usage/timeseries` | `granularity=auto|hour|day`, `buckets[{bucket,target_model_id,input,output,total}]` |
| `/usage/virtual-models` | `rows[]` per virtual + `targets[]` breakdown (share %) |
| `/usage/models` | `rows[]` per target+provider; `virtuals=1` thêm breakdown theo virtual |
| `/usage/requests` | `limit` (default 50, max 200) + `cursor`; `rows[].attempts[]` |
| `/usage/export` | `kind=requests|virtual-models|models`, `format=csv` |

Lỗi: envelope `{"error":{"code","message"}}` theo convention management.
Validate: range ≤ 366 ngày (export ≤ 90), `limit` 1..200, cursor
base64url, timezone loadable.

Ghi chú method: các route được đăng ký **GET-only**. Host chỉ proxy
những cặp `(method,path)` đã đăng ký, nên `POST` tới path usage do
router của host trả **404** (không tới plugin); nếu request tới được
dispatcher của plugin (test trực tiếp), plugin trả **405**
`method_not_allowed`. Cả hai đều là từ chối hợp lệ.

## CSV export

- UTF-8 **BOM** + CRLF + quoting chuẩn; chống formula injection (cell
  bắt đầu `= + - @` tab/CR → prefix `'`).
- Cap 50k dòng → `export_too_large` (HTTP 400).
- `Content-Disposition: attachment; filename="provider-hub-usage-<kind>-YYYY-MM-DD.csv"`,
  `X-Content-Type-Options: nosniff`, `Cache-Control: no-store`.
- Không bao giờ ghi secret/credential/payload vào CSV.

## Config

```yaml
plugins:
  configs:
    provider-hub:
      analytics:
        enabled: true          # default true
        retention-days: 90     # clamp 1..3650
        queue-size: 8192       # clamp 1024..65536
        db-path: ""            # default <auth-dir>/provider-hub.usage.db
```

Config cũ không có `analytics:` vẫn hoạt động (backward compatible) —
defaults được áp. Thay đổi config không mất record đang chờ (collector
flush bounded trước khi áp option mới).

## Persistence & retention

- DB sống trong auth-dir → Docker mount `/opt/docker/cliproxyapi/auths`
  tự persistent qua restart/upgrade plugin.
- DB được mở **lazy**: lần ghi đầu tiên tạo/ mở file; lần đọc đầu tiên
  chỉ mở khi file đã tồn tại (không tạo file rỗng khi chưa có dữ liệu).
  Nhờ vậy sau restart, số liệu cũ hiển thị ngay mà không cần request
  mới; collector idle không để lại file rác.
- Retention job chạy lúc mở DB + mỗi 6h: xóa detail cũ hơn
  `retention-days` (default 90). MVP **không** tạo daily-aggregate —
  `oldest_retained_at` cho UI biết mốc "Tất cả thời gian còn được lưu".
- Crash mid-request: dòng `in_progress` → `interrupted` khi khởi động lại.
- Queue đầy → drop có đếm (`dropped_records`), UI hiển thị banner cảnh
  báo; DB lỗi → `write_errors` + retry, không crash inference.

## Identity

- `virtual_model_id` = `req.Model` (vd `ollama-cloud/smart/coding-auto`)
  — đổi tên alias → ID mới → lịch sử tách; xóa rồi tạo lại cùng alias →
  cùng ID → lịch sử nhập lại (documented, by design).
- `virtual_model_name`, target model/provider/reasoning là **snapshot
  tại lúc attempt bắt đầu** — đổi config sau không viết đè lịch sử;
  target đã xóa khỏi config vẫn hiện trong bảng/breakdown.

## Xem thêm

- `docs/USAGE_ANALYTICS_PLAN.md` — spec chi tiết (API shapes, UI spec,
  test matrix).
- `docs/USAGE_ANALYTICS_RESEARCH.md` — host SDK evidence (tại sao không
  dùng `usage.handle`, persistence patterns, PoC stream evidence).
- `docs/USAGE_ANALYTICS_TEST_REPORT.md` — unit/integration/E2E results.
- `docs/LIMITATIONS.md` — giới hạn analytics hiện tại.
