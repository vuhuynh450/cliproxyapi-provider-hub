# USAGE ANALYTICS — FINAL REPORT (v0.8.0 RC)

Ngày: 2026-11-28. Artifact: `provider-hub-v0.8.0.so` (linux/amd64, Go
1.27.3, cgo). SHA256: `3650614d7ef93f9d582ffd22f79fac543676b2412a8538d3e4f4f244fbbe60aa`.

## 1. Mục tiêu và phạm vi

Thêm tab **Sử dụng token** vào Provider Hub UI, đo token thực tế theo
từng virtual model và từng target/attempt, không double count, hỗ trợ
stream, sống sót restart. Toàn bộ nằm ngoài đường inference: observer
độc lập, nil-safe, lỗi analytics không làm request fail.

Không thay đổi: Smart Routing, Adaptive Context (WIP), quota/cooldown/
fallback, reasoning override, canonical model IDs (WIP), OpenCode
configuration. Không khôi phục Capability-Aware Routing.

## 2. Kiến trúc

- **Nguồn usage**: response body (non-stream) và SSE chunk (stream) của
  từng attempt, do router đọc. Native `usage.handle` **không dùng** —
  host suppress record cho nested plugin-executor, không có metadata
  attempt (RESEARCH §4). Không đăng ký `usage_plugin`.
- **Tracker** (`router/usage_hook.go`): `request_id` 16B hex;
  `attempt_id = request_id:index`; timestamp + status; stream ownership
  chuyển từ `execOne` sang pump bằng `markCommitted`; `sync.Once` cho
  start/finish; nil-safe khi analytics off.
- **Normalize**: top-level `usage`, key lenient (OpenAI, Anthropic-ish
  input = input + cache_read + cache_creation); `total = input +
  output` (hoặc reported total khi chỉ có `total_tokens`); cached ⊆
  input, reasoning ⊆ output; stream merge **field-wise last-wins**;
  missing usage ≠ 0 (`completeness` giữ `missing`).
- **Collector**: bounded channel (default 8192), batch 256 / 1s,
  `select default` → drop counter, observer `recover`, drain 2s khi
  shutdown, open-on-first-**write** + open-on-first-**read** khi DB đã
  tồn tại, retry 30s, retention 90d (1–3650) chạy lúc open + mỗi 6h,
  `markInterrupted` cho request treo khi crash.
- **Store**: SQLite pure-Go `modernc.org/sqlite v1.59.0`, WAL,
  busy_timeout 3000, file 0600, migration `user_version`, idempotent
  `INSERT OR IGNORE`, single connection, parameterized SQL.
- **Query**: Summary/Timeseries/VirtualModels/Models/Requests (cursor
  `base64url("ms:id")`, limit 1–200), timezone + offset per bucket,
  exact token sums (không double count attempts rows vs requests).
- **CSV**: 3 kinds, BOM + CRLF, formula-injection guard, cap 50k →
  `ErrExportTooLarge`, không secrets/payload.
- **API**: 7 route GET-only dưới `/usage/*`, validate chặt (range ≤366d,
  export ≤90d, cursor shape `ms:id`, timezone IANA, limit); lỗi
  sanitized theo convention management.
- **UI**: tab thứ ba `Sử dụng token` — filter 7 preset + 4 select +
  custom date (to exclusive), stat cards + mini stats, stacked SVG
  chart per target model, distribution, virtual-model cards expand,
  model table sort/search, request history + attempt expansion + load
  more, CSV export qua Bearer header, poll 30s khi tab active+visible,
  i18n en/vi, light/dark, responsive.

## 3. Verify (chi tiết trong TEST_REPORT)

| Lớp | Kết quả |
|---|---|
| `go test ./internal/core/usage` | 70/70 PASS |
| `go test ./...` / `-race ./...` | Toàn xanh (×2) |
| `go vet ./...` / `go build ./...` | Sạch |
| `go test ./internal/core/router` / `./internal/management` | PASS |
| `node poc/tests/ui_usage.mjs` | 45/45 |
| `poc/tests/integration.sh` | 106 pass / 2 fail (flake `cc-pause` đã documented) / 1 skip; **T18a–f PASS** |
| `poc/tests/staging.sh` v0.7.1→v0.8.0 | 12/12 (upgrade + rollback + persistence + no-panic) |
| Playwright E2E (PoC thật) | 15/15 |
| Docker test host 8317 | status/summary/export 200; record thật `commandcode/smart/vhcoding` 121 tok |
| Embedded layout (synthetic) | `poc/tests/ui_layout_shell.mjs` **412/412** |
| Embedded layout (CPAMC thật 8317) | **60/60** header/scroll/width + drawer/menu/export/collapse/resize — `docs/UI_EMBED_LAYOUT.md` |

## 4. Overhead

Đo trên mock phản hồi tức thì (worst case cho chi phí tương đối):

| | enabled | disabled | delta |
|---|---|---|---|
| non-stream p50 | 3.09ms | 2.24ms | +0.85ms |
| non-stream p90 | 4.26ms | 2.87ms | +1.39ms |
| stream p50 | 4.27ms | 3.37ms | +0.90ms |

Bản chất: 1 non-blocking channel send mỗi record + JSON sniff trên
payload có chuỗi `usage` (stream), không đổi bytes gửi client, không
inject `stream_options`.

## 4b. Layout nhúng CPAMC (fix sau RC đầu)

Trong quá trình verify RC phát hiện hai lỗi layout độc lập với usage:

1. **Header overlap khi cuộn** — document là scroll owner nên dải
   `0..--chrome-top` không được bảo vệ; `.top` sticky trôi xuống và
   content (stat cards/chart) vẽ phía trên header. Xác minh trên CPAMC
   thật 8317: `documentElement.scrollTop=500`, `.top.y=80`.
2. **Width restriction** — `.page { max-width:1280px; margin:0 auto }`.

Sửa: `.page` thành scroll owner duy nhất (`.shell` flex, `.top` normal
flow, `html/body overflow:hidden`), `.page` full width `max-width:none`,
`initChromeOffset` đo covered band thật + ResizeObserver/parent scroll.
Chi tiết + before/after: `docs/UI_EMBED_LAYOUT.md`. Không thay đổi
backend, API, hay logic usage.

## 4c. Legacy Virtual Model ID removal (sau RC đầu)

Release bỏ hoàn toàn legacy `<instance>/smart/<alias>`; canonical duy
nhất là `smart/<alias>` (OpenCode: `cliproxy/smart/<alias>`). Không
backward compatibility — client phải migrate trước deploy.

- Backend: bỏ `config.VirtualModelID`, legacy publish trong
  `model.for_auth`, nhánh resolve instance-prefixed, `legacy_ids` trong
  `/routing`; `catalog.All` dedupe canonical; fix race `pushSweep`.
- UI: Routing Card chỉ còn canonical + Copy (không count, không nested
  legacy collapsible).
- Usage: read-layer normalize legacy → canonical khi alias còn config;
  DB không migrate/xóa, không double count; filter/CSV/UI canonical.
- Verify: unit + race xanh; PoC `/v1/models` canonical-only (0 legacy),
  legacy request 400, actual upstream IDs 200; integration 109/2/1 (2
  flake cc-pause đã biết); 8317 thật canonical request 74 tok, usage API
  gộp row cũ (121) + mới (74) = 195; CPAMC layout/routing/usage smoke
  pass; layout harness 412/412. Chi tiết
  `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md`.

## 5. Vấn đề phát hiện và xử lý trong release

1. **Host 8.1.4 yêu cầu `finish_reason` trước usage chunk** trong mock
   stream — mock PoC đã sửa; fixture lỗi giữ nguyên.
2. **Lazy-open chỉ ở first write** làm Querier trả 0 sau restart dù DB
   còn data (vi phạm persistence). Fix: open-on-first-read khi file tồn
   tại; không tạo file rỗng trước first write; status đọc size qua
   `os.Stat`.
3. **POST tới route GET-only**: host chỉ proxy cặp (method,path) đã
   đăng ký → 404 từ host router (plugins 405 nếu request tới tay).
   T18f chấp nhận cả hai; doc ghi rõ.
4. **Cursor sai shape** từng rơi vào 500 sanitized — management validate
   `ms:id` sau decode → 400 `bad_cursor`.
5. **WIP tests ngoài scope** (adaptive-context, response interceptor,
   canonical IDs — feature đã implement trong release này, tests bật)
   gating bằng `//go:build wip` / `t.Skip` có lý do,
   không xóa hay làm yếu.

## 6. Giới hạn đã biết

Xem `docs/LIMITATIONS.md` (mục Usage analytics): không có daily
aggregate (MVP); "Tất cả thời gian còn được lưu" dùng
`oldest_retained_at`; số liệu chỉ phản ánh attempt được router quan
sát (native host-suppressed usage không cộng); `db_size_bytes` chưa
cộng WAL; retention xoá theo `started_at`, chạy lúc open + 6h.

## 7. Trạng thái release

- RC đã build và cài trên PoC 18317 + Docker test host 8317.
- **Chưa** commit, **chưa** push, **chưa** publish release — chờ phê duyệt.
- Artifact + checksum: `provider-hub-v0.8.0.so` / SHA256 ở đầu file.
