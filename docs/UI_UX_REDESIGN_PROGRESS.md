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
| 5 Provider drawers | ⬜ | |
| 6 Routing dashboard | ⬜ | |
| 7 Virtual model drawer | ⬜ | |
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

## Test results

Pass 1: `node --check` PASS; `go test ./internal/management` PASS;
`go vet ./internal/management` PASS; `make build VERSION=0.3.0` PASS.
Playwright PoC host 8.1.4: 18 measurement entries — 0 overflowX,
0 vertical text, 0 tab truncation ở 1440/768/390; flows search/filter,
grid↔list persist, tab persist, drawers, theme light/white/dark, EN/VI.
i18n parity 363/363 keys.

## Known issues / deviations

- Tab + view preference dùng `sessionStorage` (test guard cấm ghi host
  `localStorage` — auth binding contract); persist trong tab session.
- `artifacts/ui-redesign/after-pass1/routing-light-1440.png` bị chụp
  nhầm dark theme — recapture ở Pass 2 (cần routing white 1440 too).
- Banner "Attention needed" là text từ backend (`/status issues`) nên
  không dịch được ở client — ghi limitation.

## Blockers

- Chưa có.

## Decisions

- Giữ vanilla stack + go:embed single-document; không đổi backend.
- Screenshots + mock chỉ trong artifacts/PoC, không vào production.
