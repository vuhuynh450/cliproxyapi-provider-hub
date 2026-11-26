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
| 8 Routing history | ⬜ | |
| 9 States/status system | ⬜ | |
| 10 Theme + i18n | ⬜ | |
| 11 Responsive | ⬜ | |
| 12 Perf + a11y | ⬜ | |
| 13 Visual QA | ⬜ | |
| 14 Functional regression | ⬜ | |
| 15 Docs + RC artifact | ⬜ | |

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

## Known issues / deviations

- Tab + view preference dùng `sessionStorage` (test guard cấm ghi host
  `localStorage` — auth binding contract); persist trong tab session.
- Banner "Attention needed" là text từ backend (`/status issues`) nên
  không dịch được ở client — ghi limitation.
- Cooldown reason của target lấy từ event gần nhất (`rtLastEventFor`)
  vì payload target không có `cooldown_reason`.
- Thêm key `rt.state.active` (key `rt.state.enabled` không tồn tại) cho
  alias status pill.

## Blockers

- Chưa có.

## Decisions

- Giữ vanilla stack + go:embed single-document; không đổi backend.
- Screenshots + mock chỉ trong artifacts/PoC, không vào production.
