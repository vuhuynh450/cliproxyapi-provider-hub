# UI/UX Redesign — Test Report

Baseline: commit `219e685` (v0.3.0-dev). Redesign passes committed:
`6176e88` (Pass 1), `8eb021e` (Pass 2), `d7bc51f` (Pass 3), `9f1693f`
(Pass 4), `98076d8` (oracle P2 + Pass 5 harness fix), post-RC hotfix
`0.4.1` (CPAMC `enc::v2::` decoder). PoC stack: host
`cli-proxy-api` v8.1.4 (`/tmp/opencode/cliproxy-8.1.4/cli-proxy-api`),
mocks :9901–9903, mgmt key `poc-mgmt-key`; Playwright 1.65 + Chromium
headless.

## 1. Baseline (trước redesign)

- `go test ./...` PASS toàn repo @ v0.3.0; `go test -race ./...` PASS;
  `go vet ./...` PASS (xem CHANGELOG v0.3.0 / Phase verify).
- `poc/tests/integration.sh` 104/106 (2 fail fixture `cc-pause`
  pre-existing, không liên quan UI).
- Visual baseline: `artifacts/ui-redesign/before/` — 31 PNG +
  `INVENTORY.md` + `measurements.json` (Playwright 1.65).
  P0: mobile routing overflow (scrollW 459 > 390), detail tabs truncate,
  light theme contrast FAIL (tertiary 2.58:1, primary btn 3.61:1,
  success 2.41:1, warning 4.11:1), 21 VI keys còn EN, 2 hệ confirm.

## 2. Pass-level verification

| Pass | Scope | Static | Playwright | Evidence |
|---|---|---|---|---|
| 1 | Tokens + layout + providers | node --check ✅, `go test ./internal/management` ✅, `go vet` ✅, `make build` ✅, CSP 0 `</script`/`</style` | 18 measurements, 0 overflowX / 0 vertical text / 0 tab truncate (1440/768/390); search/filter/clear, grid↔list persist, tab persist, drawers open, theme light/white/dark, EN/VI | `artifacts/ui-redesign/after-pass1/` 32 PNG + measurements.json/shots.json |
| 2 | Drawers + routing chain + route editor | same static set ✅ | 40/40 checks (`/tmp/opencode/ph-pass2.mjs`): drawer body-only scroll, footer visible, full-width 390, alias toggle optimistic on/off, events expand, copy public id, validation alias/duplicate/per-row + first-invalid focus, reasoning gating + provider autofill, edit prefill, VI "Model chính"/"Dự phòng" | `artifacts/ui-redesign/after-pass2/` 34 PNG + measurements/shots |
| 3 | States + theme + responsive + a11y | node --check ✅, `go test ./internal/management` ✅, `go vet` ✅, `make build` ✅, 0 pageerror/console-error | **60/60 checks** (`/tmp/opencode/ph-pass3.mjs`): toast top-center + không đè header/drawer head, reason humanized + title raw, master off note/pill/card dim/public IDs cache + restore, events labels + recent-only + mobile flow, tablist 3×2 sticky 360/390, detail/route drawer full-width + footer, theme 3 × 1440/768/390 + deep 360/390 + 1024/1920 no overflow, focus qua poll, aria-busy, menu aria-controls, VI new labels + events, framed hides controls | `artifacts/ui-redesign/after-pass3/` 50 PNG + measurements/shots |
| 4 | Visual QA final + fixes | node --check ✅ (`app.js`), `go test ./internal/management` ✅, `go vet` ✅, `make build VERSION=0.3.0` ✅; i18n 401/401; 0 pageerror/console-error | **41/41 checks** (`/tmp/opencode/ph-final.mjs`): matrix providers grid/list × dark/light/white × 1440/768/390 + 1024/360, routing chain/events/master-off/empty × 3 theme × 3 width, detail 6 tab 1440/390, add drawer, route create/edit × 3 theme + 390, toast over drawer 1440/390, validation, discard, empty search, skeleton providers+routing, status pills Stale/Error/Disabled/Unknown, auth EN/VI, framed live sync, paused-reload public IDs, EN+VI; truncation sweep 18 combo EN + 11 combo EN/VI = 0; toast center 360–1920 | `artifacts/ui-redesign/after/` **108 PNG** + measurements/shots/INVENTORY |
| 5 | Oracle P2 + RC final gate | `go test ./...` ✅, `go test -race ./...` ✅ (một lần flake listen :5959 khi chạy song song; retry `internal/core` + full suite PASS), `go vet ./...` ✅, `node --check` ✅, i18n 401/401 (0 missing/extra/dup), 0 dup DOM id, CSP guards 0, `make build` (VERSION mặc định 0.4.0) ✅ | 41/41 final matrix từ Pass 4 vẫn đại diện (5 fix P2 chỉ đổi state/focus/aria-live, không đổi markup hay CSS) + targeted smoke `/tmp/opencode/smoke-p5.mjs` **7/7** trên RC artifact: pub-id `<details>` persist qua poll, detail drawer re-render VI khi parent `lang` đổi (framed), focus qua poll, 0 pageerror/console-error | `provider-hub-v0.4.0.so` SHA256 `e12979d8…c61d5a40` (superseded bởi 0.4.1 hotfix — xem §7); `routing_poc.sh` 15/15, `routing_phase2.sh` 11/11, `routing_mgmt.sh` 14/14; `integration.sh` 104/1/1; log `/tmp/opencode/*-rc.log` + `smoke-p5.mjs` |

## 3. i18n parity

| Checkpoint | EN keys | VI keys | Missing/extra | Ghi chú |
|---|---|---|---|---|
| Pass 1 | 363 | 363 | 0 / 0 | sửa các key VI còn EN thuộc vùng chạm |
| Pass 2 | 386 | 386 | 0 / 0 | thêm routing/drawer keys |
| Pass 3 | 401 | 401 | 0 / 0 | + placeholder parity; 16 chuỗi trùng còn lại là brand/technical terms |
| Pass 4 | 401 | 401 | 0 / 0 | không thêm key; VI stat "Đang tạm nghỉ", events localized, "just now" |

VI còn nguyên EN đã chỉnh hướng Pass 3: `auth.label`, `quota.reqOne`,
`rt.state.cooldown` (giữ technical terms: Model, API key, Quota,
Reasoning, Upstream, Provider ID, Base URL, Alias, ID, Adapter, Key).
Pass 3 đã sửa cả 3 key; các chuỗi EN==VI còn lại chỉ gồm tên brand và
technical term/placeholder.

## 4. Contrast (WCAG AA, đo độc lập Pass 1)

| Cặp | Light | Dark | Kết quả |
|---|---|---|---|
| body text | 13.55 | 16.77 | PASS |
| secondary | 5.30 / 4.81 | 9.82 | PASS |
| primary button | 5.12 (`--primary-btn`) | 5.68 | PASS |
| warning/danger text | 5.71 | 10.08 | PASS |
| success badge | 6.78 | 6.44 | PASS |
| failure badge | 6.09 | — | PASS |
| tertiary (decorative only) | 2.58 | 6.22 | decorative-only annotation `// AA:` |

## 5. Functional regression (backend không đổi)

Final gate Pass 5, cùng build `provider-hub-v0.4.0.so` trên host v8.1.4
(0.4.0 superseded ngay bởi 0.4.1 — hotfix session import; xem §7).
Mỗi suite chạy trên host restart sạch (plugin state + fixture reset):

| Gate | Kết quả | Ghi chú |
|---|---|---|
| `poc/tests/routing_poc.sh` | **15/15 PASS** | R7 recovery cần `reset-quota` sau 429 (host giữ auth `Unavailable`); harness bổ sung `reset_all_cooldowns` đúng sequence Phase-2, assert giữ nguyên |
| `poc/tests/routing_phase2.sh` | **11/11 PASS** | half-open single-flight, quota gate, backoff step 2, usage/stream_read |
| `poc/tests/routing_mgmt.sh` | **14/14 PASS** | alias CRUD qua management API + publish/retract `/v1/models` |
| `poc/tests/integration.sh` | **104 pass / 1 fail / 1 skip** | skip T13d có chủ đích (host reload không harness được); fail T6 streaming flake sau T5 throttle, T6b xác nhận request tới upstream và manual curl sau đó trả đủ `data:` + `[DONE]`; T17m1 `cc-pause` fixture stateful (`threadId` đã dùng) khi chạy suite lần 2 |
| `go test ./...` | **PASS** | toàn repo |
| `go test -race ./...` | **PASS** | flake listen `:5959` khi chạy song song với suite khác; retry `internal/core` + full đều PASS |
| `go vet ./...` | **PASS** | — |

Root cause T6/T17m1 đã kiểm chứng là **không phải regression UI**: diff
redesign chỉ chạm `internal/management/assets/*`, `docs/`, `Makefile`
(version), `poc/tests/routing_poc.sh` (harness) — không có thay đổi
Go/API/routing. T6 phụ thuộc auth/cooldown state sau T5 (host-side), T17m1
phụ thuộc mock thread state; cả hai tái hiện độc lập với build UI.

## 6. Post-RC hotfix — CPAMC session import (`enc::v2::`)

**Symptom**: CPAMC đang đăng nhập bình thường, bấm "Nhập từ phiên
CPAMC" báo "Không tìm thấy phiên CPAMC đã lưu…".

**Root cause** (source `Cli-Proxy-API-Management-Center`): CPAMC đổi
obfuscation của `localStorage["cli-proxy-auth"]` từ `enc::v1::` (XOR
salt `cli-proxy-api-webui::secure-storage|host|UA`) sang `enc::v2::`
(salt `…|host`, bỏ UA). `cpamcDecode()` chỉ nhận v1 nên trả `null`
→ `cpamcSessionKey()` rỗng → import fail-closed, dù CPAMC có persist
key ("Remember password").

**Fix**: decode cả `enc::v2::` (current) và `enc::v1::` (legacy);
giữ nguyên các invariant: chỉ đọc `cli-proxy-auth`/`isLoggedIn`,
cùng-origin, key chỉ vào `sessionStorage` của tab, không URL/log.

**Verify**:

| Gate | Kết quả |
|---|---|
| `node poc/tests/ui_cpamc_decode.mjs` | **6/6 PASS** — v2, v1, plain JSON, prefix lạ, non-string, wrong-host salt; test extract đúng `cpamcDecode()` từ `app.js` |
| `go test ./internal/management` | PASS — `TestUIAutoConnectDiscipline` require `enc::v2::` lẫn `enc::v1::` |
| E2E Playwright (`/tmp/opencode/test-import-v2.mjs`) | **2/2 PASS** — seed `cli-proxy-auth` v2/v1 + `isLoggedIn=true`, UI tự vào `#screenApp`, `cpamcBadge` hiển thị, 3 provider cards |
| Build/staging | `provider-hub-v0.4.1.so`, host v8.1.4 `version=0.4.1`, UI 200 |

## 7. Known issues / limitations

- Banner "Attention needed" là text từ backend `/status issues` — không
  dịch client-side (data, không phải UI copy).
- Cooldown reason lấy từ event gần nhất (`rtLastEventFor`) — payload
  target không có `cooldown_reason` (giới hạn backend, không fake).
- `provider-hub-tab`/`provider-hub-view` persist qua `sessionStorage`
  (test guard cấm ghi host `localStorage` — auth binding contract):
  persist trong vòng đời tab, không cross-tab.
- `<instance>/smart/<alias>` template line đã thay bằng public id thật
  trong Pass 3. Khi routing paused backend trả `public_ids: []` —
  client giữ last-known cache (`hub.pubIds`) nên ID thật vẫn hiển
  thị/copy được; đây là quyết định client-side, không fake dữ liệu.
- Toast top-center định vị bằng JS đo mép dưới chrome đang hiển thị
  (topbar hoặc drawer head) thay vì offset tĩnh — cần thiết vì drawer
  head cao động; `--z-toast` giữ thang token (90 > menu 80) chứ không
  hard-code 3000.
- Event names chỉ localize các giá trị đã quan sát từ API
  (success/fallback/cooldown/error/probe_start/probe_fail); giá trị lạ
  hiển thị raw — không bịa event.
- Pass 4: `hub.pubIds` persist `sessionStorage["provider-hub-pubids"]`
  (reload khi paused vẫn giữ public ID thật — trước đây cache in-memory
  mất sau reload); vẫn trong giới hạn contract (không ghi `localStorage`).
- Pass 4: `probe_start` không có status → status pill "Unknown"/"Không
  rõ" là đúng semantics; banner "Attention needed" vẫn là data backend.
- Pass 4: provider identity (name/host/instance) wrap thay vì ellipsis —
  row/card cao hơn ở width chật (VI 768) là trade-off có chủ đích.
- Pass 4: model path trong detail drawer wrap tại "/" và "-" (ZWSP chèn
  client-side) — không cắt giữa token, không overflow ở 390.
