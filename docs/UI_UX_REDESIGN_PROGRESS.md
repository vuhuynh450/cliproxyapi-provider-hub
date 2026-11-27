# UI/UX Redesign — Progress

Cập nhật lần cuối: 2026-11-26 · Baseline commit `219e685` (v0.3.0-dev).

## Phase status

| Phase | Status | Ghi chú |
|---|---|---|
| 0 Audit + baseline screenshots | ✅ xong | `UI_UX_REDESIGN_AUDIT.md` (723 dòng, 16 rủi ro, gap P0-P3) + `artifacts/ui-redesign/before/` 31 PNG + INVENTORY (P0: mobile routing overflow 459>390, tabs truncate, contrast light fail, VI chưa dịch, 2 hệ confirm) |
| 1 CPAMC design research | ✅ xong | `UI_UX_REDESIGN_DESIGN_SYSTEM.md`; CPAMC v1.29.2 React SPA, tokens `:root`/`[data-theme]`, theme `cli-proxy-theme`, lang `cli-proxy-language` |
| 2 Shared tokens/components | ✅ xong | 3-theme CPAMC verbatim + scales (sp/fs/radius/z/dur); AA overrides marked `// AA:`; 0 literal color |
| 3 Global layout | ✅ xong | header 55/83px, conn pill real-API, seg tabs persist `provider-hub-tab`, contextual page headers |
| 4 Providers dashboard | ✅ xong | toolbar+chips+search clear, grid auto-fill 300px, card/list/empty/skeleton, menu trong layer stack |
| 5 Provider drawers | ✅ xong (Pass 2) | sticky header/footer, body scroll duy nhất + `min-height:0` + `overscroll:contain`; 6 tab segmented (non-CC 5 tab); Overview def-list + account card; Models search+count+copy; Keys masked/copy/add; Quota `.qbar`; Settings dirty guard; Account connect lifecycle |
| 6 Routing dashboard | ✅ xong (Pass 2) | alias card = priority chain (prio dot + connector + target state dot/pill), status pill + toggle optimistic + copy public id + overflow menu; public IDs `<details>`; master switch; events responsive |
| 7 Virtual model drawer | ✅ xong (Pass 2) | General/Targets/Advanced; model datalist + clear; provider select + autofill; reasoning từ modelDefs gating; move/remove/add target; validation đầy đủ + first-invalid focus; dirty guard; edit prefill + alias immutable |
| 8 Routing history | ✅ xong (Pass 3) | events header + count, recent-only note, status dot+label, reason humanize (không raw JSON, clamp 2 dòng + title), mobile gộp alias → target |
| 9 States/status system | ✅ xong (Pass 3) | provider Active/Stale/Error/Disabled/Unknown, alias Active/Paused/Disabled, target Available/Cooldown/Quota/Recovering/Unknown/Disabled; master-off note/pill Tạm dừng + card dim; toast top-center dưới chrome, icon tròn, auto-dismiss 4.2s + dismiss + aria-live; empty/skeleton/`aria-busy` |
| 10 Theme + i18n | ✅ xong (Pass 3) | 3 theme × 6 viewport, parent sync giữ nguyên, `html lang`; VI fixes `auth.label`/`quota.req*`/`rt.state.cooldown`; parity 401/401, 0 placeholder mismatch |
| 11 Responsive | ✅ xong (Pass 3) | tabs mobile 3×2 sticky không truncate ≤639, 360–1920 không overflow, touch targets ≥40px, toast không đè header/drawer title |
| 12 Perf + a11y | ✅ xong (Pass 3) | `aria-busy` grid/summary/routing/quota, announce save/refresh/connect/routing toggle, focus restore qua poll (`data-fid`), signature skip re-render grid/routing, menu `aria-controls`+id, pause poll khi menu mở |
| 13 Visual QA | ✅ xong (Pass 4) | matrix final `after/` 108 PNG (41 checks + sweeps); fix events grid collision, 1024 name truncate, list wrap; 0 defect để lại ngoài backend limitation |
| 14 Functional regression | ✅ xong (Pass 5) | `go test`/`go test -race`/`go vet`/`node --check` PASS; i18n 401/401; `routing_poc` 15/15, `routing_phase2` 11/11, `routing_mgmt` 14/14; `integration.sh` 104/1/1 (T6 flake + T13d skip có chủ đích, pre-existing) |
| 15 Docs + RC artifact | ✅ xong (Pass 5) | `provider-hub-v0.4.1.so` SHA256 `57a0b02c…77e64` (0.4.0 superseded bởi hotfix decoder); Makefile VERSION 0.4.1; CHANGELOG `[0.4.0]`+`[0.4.1]`; FINAL_REPORT/TEST_REPORT/PROGRESS đầy đủ; không deploy production |

## Lanes

- explorer `ses_de7d7efeeffeYD2oJZqolT9vSQ` — audit frontend →
  `docs/UI_UX_REDESIGN_AUDIT.md`.
- librarian `ses_de7d7efeaffe7v96ADoXebfXTS` — CPAMC design system →
  `docs/UI_UX_REDESIGN_DESIGN_SYSTEM.md`.
- designer `ses_de7d7efe6ffe8CLCbwy7hKSmW6` — baseline screenshots →
  `artifacts/ui-redesign/before/`.

## Files changed

Pass 1 (designer + orchestrator fix):
- `internal/management/assets/app.css` — rewrite 998→~1390 dòng: tokens 3 theme, scales, components.
- `internal/management/assets/app.js` — header conn state, tabs persist, page summaries, toolbar/list/menu, i18n keys, `openConfirm` thay `window.confirm`, `relTime` zero-time; orchestrator: credential semantics (account + keys).
- `internal/management/assets/index.html` — markup header/tabs/page-head/toolbar/list/routing.
- `docs/UI_UX_REDESIGN_{AUDIT,PLAN,PROGRESS,DESIGN_SYSTEM}.md`.
- `.gitignore` — `artifacts/`.

Pass 2 (designer):
- `internal/management/assets/app.css` — drawer sheet/scroll/footer, `.tswitch`, adapter `.sel-card/.sel-check`, routing chain (`.rt-chain-row` connector, `.rt-prio`, per-target status), events rows, list view tighter, mobile overrides sau base rules, `.input:disabled`.
- `internal/management/assets/app.js` — `aliasCard` priority chain, `eventsSection`/`rtLastEventFor`/`rtTargetPill`/`rtAliasMenu`/`deleteAlias`, alias toggle optimistic + rollback, route drawer validation (alias regex/duplicate, ≥1 target, model per row, first-invalid focus) + dirty guard, model datalist + provider autofill + reasoning gating, adapter selected state, i18n keys (386 EN/VI parity), inline error clearing on edit.
- `internal/management/assets/index.html` — route drawer General/Targets/Advanced, `#rAliasLocked`, detail drawer 6 tab + sticky footer, bỏ `#rtProvList`.

Pass 4 (visual QA):
- `internal/management/assets/app.css` — events grid: event/status track `auto` + `nowrap` (VI "Bắt đầu kiểm tra"/"Thành công" không đè reason; ≤1023 bỏ width cứng 86/68px); provider grid min 320px (1024 = 2 cột, hết ellipsis "OpenAI Compatible"); `.pcard-name`/`.lrow-sub` wrap thay ellipsis (identity không bị cắt, VI 768); `.lrow-head` wrap pill; `.lrow-actions .card-btn` nowrap (390 "View models" 1 dòng).
- `internal/management/assets/app.js` — `.lrow-sub` tách host/instance thành token `nowrap`, wrap tại "·"; `modelPathBox` chèn ZWSP sau "/" và "-" cho `.model-name`/`.model-pub` (model path wrap tại separator, hết overflow token dài ở 390, không cắt giữa token); Pass 4 fix trước đó: persist `hub.pubIds` vào `sessionStorage["provider-hub-pubids"]` (`loadPubIds`/`savePubIds`) để reload khi routing paused vẫn giữ public ID thật.
- Artifacts: `artifacts/ui-redesign/after/` 108 PNG + `measurements.json` + `shots.json` + `INVENTORY.md`; giữ nguyên `before/`, `after-pass1..3/`.

Pass 3 (designer, + orchestrator polish):
- `internal/management/assets/app.css` — `#toasts` top-center + `--toast-top`, icon tròn variant, `.status-pill.paused`, `.rt-master-off`, `.rt-card.rt-paused`, tablist grid 3×2 ≤639, `.rt-creason` clamp 2, events `.ev-flow`/clamp, touch targets ≥40px (icon/chip/tab/seg/vs-btn/menu-btn).
- `internal/management/assets/app.js` — `syncToastTop` bám topbar/drawer-head, `humanizeReason`/`jsonErrMessage` dùng chung target+events, `evStatusInfo`/`evEventLabel` (+ `rt.evName.*`), master-off note/pill `rt.state.paused` + card dim, card sub public id thật + `hub.pubIds` cache khi paused, `viewSig`/`captureFocusToken`/`restoreFocusToken` (skip re-render + giữ focus qua poll), `aria-busy`, announce save/refresh/connect/toast, menu `aria-controls`/id, poll pause khi menu mở, `fmtNum` locale, i18n keys mới (rt.state.paused, rt.evOk/Warn/Error/Unknown, rt.evName.*, rt.evRecentOnly, rt.reasonUnknown, rt.masterOff, page.refreshed) + VI fixes (`auth.label`→"Khóa quản trị", `quota.req*`→"{n} yêu cầu", `rt.state.cooldown`→"Tạm nghỉ {t}").
- Orchestrator polish sau review ảnh: `relTime` "just now" <60s (hết "0m ago"), ẩn event label khi trùng status ("· Success" dư), VI `rt.stats.cooldown`→"Đang tạm nghỉ".

## Test results

Pass 1: `node --check` PASS; `go test ./internal/management` PASS;
`go vet ./internal/management` PASS; `make build VERSION=0.3.0` PASS.
Playwright PoC host 8.1.4: 18 measurement entries — 0 overflowX,
0 vertical text, 0 tab truncation ở 1440/768/390; flows search/filter,
grid↔list persist, tab persist, drawers, theme light/white/dark, EN/VI.
i18n parity 363/363 keys.

Pass 2: `node --check` PASS; `go test ./internal/management` PASS;
`go vet` PASS; `make build VERSION=0.3.0` PASS. Playwright suite
(`/tmp/opencode/ph-pass2.mjs`): **40/40 checks**, 34 screenshots trong
`artifacts/ui-redesign/after-pass2/` (+ measurements.json/shots.json).
Viewport 1440/768/390 không overflow; drawer footer visible; alias
toggle 44×24 on/off; events expand + header ẩn ≤639; copy public id;
validation alias/duplicate/per-row; reasoning gating; provider autofill;
edit prefill; drawer full-width 390; VI "Model chính"/"Dự phòng".
i18n parity 386/386 keys. Recapture `after-pass1/routing-light-1440.png`
+ `routing-white-1440.png` (top-of-page) từ bản Pass 2.

Pass 3: `node --check` PASS; `go test ./internal/management` PASS;
`go vet` PASS; `make build VERSION=0.3.0` PASS. Playwright suite
(`/tmp/opencode/ph-pass3.mjs`): **60/60 checks**, 50 screenshots trong
`artifacts/ui-redesign/after-pass3/` (+ measurements.json/shots.json),
0 pageerror/console-error. Regression Pass 2 (drawers, routing chain,
alias toggle, copy public id, validation, edit prefill) PASS; theme
dark/light/white × 1440/768/390; deep checks 360/390; 1024/1920 không
overflow. Toast top-center (centerX = viewport center), không đè
topbar/drawer head (gap ≥12px, mobile + desktop). Events: header
TIME/ALIAS/TARGET/EVENT/STATUS/REASON, reason humanized (JSON → message,
title giữ raw), status dot+label, note "N most recent", mobile flow
`alias → target · event` + header ẩn. Master off: note + pill Tạm dừng +
card dim 0.72 nhưng public IDs vẫn hiển thị/copy được; restore ON PASS.
Focus giữ qua poll rebuild (`data-fid`), `aria-busy` loading PASS, menu
`aria-controls`=id PASS, tabs mobile 3×2 sticky không truncate 360/390,
toggle 44×24. VI: nhãn mới + events localized, parity 401/401 keys
(0 missing/extra, 0 placeholder mismatch; 16 chuỗi trùng còn lại là
brand/technical: Base URL, Adapter, Key, ID, Alias, placeholders).

Pass 4 (visual QA final): `node --check` PASS; `go test ./internal/management`
PASS; `go vet` PASS; `make build VERSION=0.3.0` PASS; host 8.1.4 +
`-so ./provider-hub-v0.3.0.so`. Playwright final suite
(`/tmp/opencode/ph-final.mjs`): **41/41 checks**, **108 screenshots** in
`artifacts/ui-redesign/after/` (+ measurements/shots/INVENTORY), 0
pageerror/console-error, 0 overflowX trên toàn matrix. Matrix: providers
grid/list × 3 theme × 1440/768/390 (+1024/360), routing chain/events/
master-off/empty × 3 theme × 3 width, detail 6 tab × 1440/390, add
drawer, route create/edit × 3 theme + 390, states (toast over drawer
1440/390, validation, discard, empty search, skeleton providers+routing,
status pills Stale/Error/Disabled/Unknown, auth EN/VI, framed live sync,
paused-reload public IDs), EN+VI. Defect sweep: events header/cột không
đè nhau ở 768/VI (event/status auto + nowrap), 1024 tên provider không
còn truncate (grid 2 cột), list 390 "View models" 1 dòng, list sub wrap
tại "·", model path wrap tại "/" và "-" (ZWSP, 0 overflow token dài ở
390); quét truncation 18 combo EN + 11 combo EN/VI = 0. Toast center
360–1920, master-off pills Paused, events `· Success` ẩn / `· Fallback`
giữ, VI "Đang tạm nghỉ", "just now". i18n parity 401/401.

Pass 5 (oracle P2 + RC):
- `internal/management/assets/app.js` — 5 fix P2: persist `<details>`
  public IDs per alias (`hub.pubOpen`), prune `hub.pubIds` khi xóa
  alias, `restoreFocusToken` trước mọi early-return, bỏ `announce()`
  trùng ở `setConn`, observer `html lang` re-render detail/add drawer.
- `poc/tests/routing_poc.sh` — thêm `reset_all_cooldowns` (dùng
  `auth_index` + `reset-quota`) trước assert R7: host giữ auth
  `Unavailable` sau 429 và Phase-2 quota gate legitimately hold target
  dù backoff 30s đã hết; assert không đổi.
- `Makefile` — VERSION mặc định `0.4.0`.
- `CHANGELOG.md` — entry `[0.4.0]` (UI redesign + verification +
  known limits).
- `docs/UI_UX_REDESIGN_{TEST_REPORT,FINAL_REPORT,PROGRESS}.md` —
  final gate evidence, RC artifact + SHA256, verdict.
- RC: `provider-hub-v0.4.1.so` SHA256 `57a0b02ca93606fa538f6f4862b388b7ed538bec8126fe38d62619c88b877e64`
  (linux/amd64) — supersede 0.4.0 ngay sau RC vì hotfix decoder;
  host v8.1.4 báo `version=0.4.1`, UI 200; smoke Playwright
  `/tmp/opencode/smoke-p5.mjs` 7/7 (trên 0.4.0); decode regression
  `poc/tests/ui_cpamc_decode.mjs` 6/6 + E2E v2/v1 auto-connect;
  không deploy production.

Post-RC hotfix 0.4.1 (CPAMC session import):
- `internal/management/assets/app.js` — `cpamcDecode` nhận `enc::v2::`
  (salt `host`) bên cạnh `enc::v1::` (salt `host|UA`).
- `internal/management/management_test.go` — require `enc::v2::`.
- `internal/management/ui.go`, `docs/{DECISIONS,ARCHITECTURE,
  LIMITATIONS,UI_UX_REDESIGN_AUDIT}.md` — contract docs cả 2 format.
- `poc/tests/ui_cpamc_decode.mjs` — regression test (Node-only).

## Known issues / deviations

- Tab + view preference dùng `sessionStorage` (test guard cấm ghi host
  `localStorage` — auth binding contract); persist trong tab session.
- Banner "Attention needed" là text từ backend (`/status issues`) nên
  không dịch được ở client — ghi limitation.
- Cooldown reason của target lấy từ event gần nhất (`rtLastEventFor`)
  vì payload target không có `cooldown_reason`.
- Thêm key `rt.state.active` (key `rt.state.enabled` không tồn tại) cho
  alias status pill.
- Pass 3: backend trả `public_ids: []` khi routing tắt — client cache
  last-known IDs (`hub.pubIds`) để card/details vẫn hiển thị ID thật.
- Pass 3: event names chỉ localize các tên đã quan sát từ API
  (success/fallback/cooldown/error/probe_start/probe_fail); tên lạ giữ
  raw — không bịa.
- Pass 3: `--z-toast` giữ theo thang token hiện tại (90, trên menu 80 /
  modal 60 / drawer 40) thay vì hard-code 3000 — đúng semantics.
- Pass 4: `hub.pubIds` nâng lên `sessionStorage` (key
  `provider-hub-pubids`) — reload khi routing paused vẫn giữ public ID
  thật; trước đây chỉ cache in-memory nên reload mất ID.
- Pass 4: provider/list identity (tên, host, instance) wrap thay ellipsis
  — chấp nhận card/row cao hơn chút ở width chật thay vì cắt dữ liệu.
- Pass 4: banner "Attention needed" vẫn là text backend; `probe_start`
  không có status nên hiển "Unknown"/"Không rõ" (đúng spec unknown).

## Blockers

- Chưa có.

## Decisions

- Giữ vanilla stack + go:embed single-document; không đổi backend.
- Screenshots + mock chỉ trong artifacts/PoC, không vào production.
