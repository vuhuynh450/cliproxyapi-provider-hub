# PHASE 2 — Security Audit B1: Provider Manager (management surface)

Lane: B1. Scope: `internal/management/**`, management tests, `poc/tests/security_mgmt.sh`.
Kiến trúc tham chiếu: `docs/ARCHITECTURE.md` §6, `docs/research/RESEARCH-MGMT-UI.md` §2/§4/§Rủi ro.

## Tổng quan

Management surface gồm 2 lớp:

- `routes[]` — `GET/POST/PUT/DELETE /v0/management/plugins/provider-hub/…` — authed bởi
  **host middleware** (`mgmt.Middleware()`): `Authorization: Bearer <key>` hoặc
  `X-Management-Key`, so khớp `management.secret-key` (bcrypt) / `MANAGEMENT_PASSWORD` /
  `localPassword`. Plugin không tự kiểm tra key, không thể bypass vì host chỉ forward
  request khớp exact (method, path) đã đăng ký.
- `resources[]` — `GET /v0/resource/plugins/provider-hub/ui` — **public** theo design
  (CPAMC iframe tự mount). Chỉ serve HTML tĩnh embed; không chứa key/data động.

## Checklist audit

### 1. Auth model — VERIFIED

- Handler plugin không đọc `Headers` — không có auth bypass tự chế; auth hoàn toàn do
  host gate. PoC: `security_mgmt.sh` S1a–S1l — mọi GET/POST/PUT/DELETE/disable/enable/
  refresh/models không key → **401**, query-param `?key=` và `Cookie:` đều **401**
  (không phải auth channel nào được chấp nhận).
- `?id=` được validate charset (`refIDRe`) trước khi lookup — id bẩn → `invalid_id` 400,
  không chạm backend (unit `TestHandleRefIDPolicy`, PoC S6d).
- Method semantics: sai method trên route đã đăng ký → 405 plugin; route (method,path)
  chưa đăng ký → 404 host (PoC S5k*). GET/POST/PUT/DELETE map đúng từng handler.
- Body cap 64KB → 413 (`maxBodyBytes`, unit `TestHandlePayloadCap`, PoC S5e).
- `DisallowUnknownFields` trên POST/PUT (`decodeBody`) — PoC S5c, unit
  `TestHandleCreateUnknownField`.
- **FIXED**: `errResp` trước đây echo `err.Error()` cho non-structured error → giờ
  generic "internal error" (không leak path/stack). Structured `*management.Error` vẫn
  giữ code/message (unit `TestHandleGenericErrorSanitized`).

### 2. Resource routes public — VERIFIED + FIXED

- `/ui` serve 1 HTML blob tĩnh (`uiHTML`), `Content-Type: text/html`, không data động,
  không embed key (PoC S2a, S2c).
- **FIXED**: thêm `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`,
  `Cache-Control: no-store` trên `/ui`; `nosniff` + `no-store` cũng trên mọi JSON
  response (PoC S2b, unit `TestHandleUI`, `TestJSONSecurityHeaders`).
- POST lên `/ui` → 404 (host chỉ dispatch GET cho resource; PoC S2d).

### 3. CPAMC localStorage — FIXED

- Trước: `boot()` tự probe `localStorage["managementKey"]` / `cli-proxy-auth` để
  prefill — đọc storage của app khác không có user consent.
- Sau: `boot()` chỉ đọc `sessionStorage["provider-hub-mgmt-key"]` của chính page.
  `importCpamcKey()` chỉ chạy khi user bấm **"Import from CPAMC session"** (opt-in
  click) — fill vào form, vẫn cần user bấm Connect mới dùng. Key giữ trong
  sessionStorage per-tab như cũ.
- PoC S2e: assert `boot()` không chứa localStorage probe + nút import tồn tại; unit
  `TestUIKeyDiscipline`. Copy UI mô tả rõ hành vi.

### 4. XSS — VERIFIED + FIXED

- Mọi giá trị động (instance id, adapter, base-url, key labels, model counts, status
  meta) đi qua `esc()` trước khi vào `innerHTML` — 7 điểm nối (PoC S3d đếm).
  `alert()`/`confirm()` dùng text thuần (không HTML). Không có JSON nhúng inline
  (`JSON.stringify`+`</script` không áp dụng — UI fetch qua API, không embed data).
- **FIXED**: `esc()` giờ escape thêm `'` (`&#39;`) — trước chỉ `&<>"`.
- API-side: id với `<>`/space/`/` → 400; model name với `/` hoặc whitespace → 400;
  markup-shaped model name (`<xss.onerror>`) lưu verbatim nhưng chỉ render qua `esc()`
  (PoC S3a–S3c).
- Base-url không thể chứa markup (`url.Parse` + scheme/host rules trong
  `NormalizeBaseURL`/`ValidateUpstreamURL`).

### 5. Clickjacking — FIXED

- `/ui` giờ gửi `Content-Security-Policy: frame-ancestors 'self'` **và**
  `X-Frame-Options: SAMEORIGIN`. CPAMC iframe là same-origin (CPAMC phục vụ từ
  `/management.html` trên cùng host) → `'self'` vừa cho phép embed hợp lệ vừa chặn
  foreign-origin framing. Nếu CPAMC được host trên origin khác, cần mở rộng
  `frame-ancestors` với origin đó — ghi nhận ở đây, hiện POC là same-origin.
- CSP hiện tại: `default-src 'self'; style-src 'unsafe-inline'; script-src
  'unsafe-inline'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'`
  (unsafe-inline cần thiết vì UI là single-file inline — giới hạn nền tảng, đã ghi
  trong RESEARCH-MGMT-UI).

### 6. CSRF — VERIFIED (by design)

- Auth là header `Authorization: Bearer`/`X-Management-Key` — browser không tự đính
  kèm → mutation không CSRF-able. Không route nào chấp nhận key qua cookie/query
  (PoC S1j/S1k: cả hai → 401). Resource route chỉ GET và không chứa action.
- Preflight OPTIONS do host CORS xử lý (204) trước cả auth (PoC S4b) — không lộ gì.

### 7. CORS — DOCUMENTED

- Host set `Access-Control-Allow-Origin: *` global (không credentials mode) — plugin
  không điều khiển và **không được** tự thêm header (duplicate `*` bị browser reject;
  PoC S4a assert đúng 1 header). Hệ quả: page ở mọi origin gọi được management API
  **nếu có key** — key là boundary duy nhất. Đã có sẵn trong `docs/LIMITATIONS.md`
  (mục Management surface) — không cần merge thêm; nếu muốn siết, giảm exposure bằng
  `management.allow-remote: false` + bind 127.0.0.1 như POC config.

### 8. Input validation — FIXED (API layer)

`internal/core/manage.go` không trong write scope → validation bổ sung đặt ở
`internal/management.Handle` (defense trước backend), `config.BuildInstance` vẫn là
lớp chính:

- `id` create: `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` (nghiêm ngặt hơn config charset —
  PoC S3a/S5f/S5f2; unit `TestHandleCreateIDPolicy`). Id reference trên op hiện có
  dùng charset config `[a-zA-Z0-9._-]` ≤128 (config-owned id có thể chứa `.`).
- `keys[]`: mỗi entry non-empty sau trim, ≤512 chars, ≤64 entries (trước đây empty
  bị `BuildInstance` **im lặng drop** → spec đã gửi ≠ keyset áp dụng; PoC S5g/S5g2).
- `models`/`exclude`: ≤512 entries, ≤256 chars/entry; charset chặt (không space/`/`)
  vẫn do `BuildInstance` enforce → 400.
- `base-url`: `NormalizeBaseURL` + `ValidateUpstreamURL` strict (management path) —
  https+public hoặc `allow-private-upstream` (PoC S5j*, T15a lane khác).
- `adapter`: `NormalizeAdapter` registry → unknown → 400 (PoC S5i).
- Duplicate id → 409 `instance_exists` (PoC S5h).
- **FIXED**: JSON body giờ reject trailing data (`dec.More()` — PoC S5b); body
  non-empty nhưng malformed trên route lấy id (`disable`…) → `invalid_body` 400 thay
  vì im lặng (PoC S6l).

### 9. Redaction — VERIFIED

- `instanceViewWith` chỉ emit `MaskKey` + `auth.FileName` (sha256 fingerprint) —
  không field nào chứa raw key; quota map key masked (`manage.go`); auth filename
  hash-named (PoC S7g).
- Unit tổng quát `TestMgmtRedactionSweep` (manage_test.go): marshal `/status`,
  `/instances`, `/models?id=*`, create/update views — assert **không substring ≥5
  chars** của mọi key xuất hiện.
- PoC S7a–S7d: cùng sweep trên wire cho mọi GET/POST/PUT surface + error bodies.
- PoC S8: quota (`/status.quota` masked-key map; `quota.fetch` response) sạch.

### 10. Delete/update validation — VERIFIED + FIXED

- DELETE config-owned → 409 `config_owned` (unit `TestMgmtDeleteConfigOwned`; PoC
  S6a — lưu ý: pass sau khi overlay sạch; overlay bẩn từ bug empty-patch cũ từng
  làm provider-b thành managed → delete được, đã phân tích).
- DELETE unknown → 404, missing id → 400, invalid id → 400 (PoC S6b–S6d).
- **FIXED**: PUT patch không chứa field mutable nào (`{}`, `{"id":…}`) → 400
  `empty_patch` (trước đây 200 và — trên config-owned — vô tình convert sang
  UI-managed: chính bug đã gây overlay contamination; PoC S6f/S6f2).
- PUT unknown field → 400 (S6g); PUT unknown id → 404 (S6e).
- disable/enable idempotent — gọi lặp vẫn 200, không phá state (PoC S6h).

## Findings ngoài scope — RECOMMEND (không tự sửa)

- `internal/core/manage.go` `persist_error`/`persist_failed` error message chứa
  absolute path overlay (`write /path/…`). Auth caller đã là admin nên mức độ thấp,
  nhưng có thể mask path nếu muốn strict no-path-leak. Đề xuất cho lane sở hữu
  manage.go.
- `ManagementRegistration`/`HandleManagement` trên `*Service` export thẳng
  `management.Handle`; ai gọi `s.CreateInstance` trực tiếp (không qua Handle) bỏ qua
  validation id/keys mới — `BuildInstance` vẫn bắt các lỗi nghiêm trọng (id format
  cơ bản, SSRF, adapter). Nếu muốn invariant chặt ở backend, nhân `validateSpec` vào
  `CreateInstance` khi lane sở hữu merge lại.
- `ui.go` giữ `script-src 'unsafe-inline'` — bắt buộc bởi single-file UI. Nếu tách
  asset sau này, nới `script-src 'self'` và bỏ unsafe-inline.

## Verify log

- `go build ./...`, `go vet ./internal/...` — clean.
- `go test -race -count=1 ./internal/...` — 9/9 packages PASS (gồm management + core
  với các test mới: ID/key/patch policies, trailing-data, malformed body, error
  sanitize, security headers, UI key discipline, `TestMgmtRedactionSweep`).
- `make build` — `provider-hub-v0.1.0.so` OK.
- `run_poc.sh -so provider-hub-v0.1.0.so --keep-up` — **70 PASS / 0 FAIL / 2 SKIP**
  (62 baseline + 8 check T15 do lane khác thêm đồng thời; không regression).
- `bash poc/tests/security_mgmt.sh` — **70 PASS / 0 FAIL / 0 SKIP** trên stack
  keep-up sạch.

## Còn lại / lưu ý vận hành

- Host ban IP 30 phút sau 5 auth-fail **tính cả missing key** — security_mgmt.sh
  đan xen authed call để reset counter; ghi chú này quan trọng cho bất kỳ audit
  script nào sau này (không sửa được từ phía plugin).
- LIMITATIONS.md đã mô tả đúng: resource public GET-only, CORS `*` của host,
  overlay/auth file cleartext 0600. Cập nhật tương ứng: câu "prefill từ localStorage
  CPAMC" giờ là opt-in click (dòng "UI key lưu sessionStorage" vẫn đúng; phần
  prefill → "import khi user bấm nút").
- `security_mgmt.sh` chạy độc lập sau `run_poc.sh --keep-up` (run_poc.sh không gọi
  nó — file shared giữa lanes). Cần `HOST_PORT`, `MGMT_KEY`, `MOCK_B`, `AUTH_DIR`
  env như integration.sh.
