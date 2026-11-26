# UI/UX Redesign — Test Report

Baseline: commit `219e685` (v0.3.0-dev). Redesign passes committed:
`6176e88` (Pass 1), `8eb021e` (Pass 2), `d7bc51f` (Pass 3); Pass 4
visual QA đang ở working tree (chưa commit). PoC stack: host `cli-proxy-api`
v8.1.4 (`/tmp/opencode/cliproxy-8.1.4/cli-proxy-api`), mocks :9901–9903,
mgmt key `poc-mgmt-key`; Playwright 1.65 + Chromium headless.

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

- Routing mgmt API chưa thay đổi → `poc/tests/routing_mgmt.sh`,
  `routing_poc.sh`, `routing_phase2.sh` kỳ vọng PASS (chạy lại Pass 5).
- `go test -race ./...` và `integration.sh` chạy lại ở Pass 5 (final gate).

## 6. Known issues / limitations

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
