# UI/UX Redesign — Plan

Scope: toàn bộ embedded management UI của provider-hub (global header,
navigation, Providers dashboard + drawers, Routing dashboard + drawer,
history, states, theme, i18n, responsive, a11y).

## Non-goals (bắt buộc)

- Không đổi backend business logic: routing engine, fallback/failback,
  quota/cooldown, reasoning override, credential lifecycle, adapters.
- Không đổi API contracts, persistence format, public model ids.
- Không framework mới, không CDN/external runtime assets.
- Không deploy production/restart host trong task này (staging PoC only).
- Không fake data: thiếu dữ liệu → Unknown/Not available + limitation.

## Baseline

- Code baseline: commit `219e685` (v0.3.0-dev, Smart Routing shipped).
- Build/test baseline ghi trong `docs/UI_UX_REDESIGN_TEST_REPORT.md`.
- Screenshot baseline: `artifacts/ui-redesign/before/`.

## Architecture (giữ nguyên)

- Vanilla JS SPA (`internal/management/assets/app.js`), CSS
  (`app.css`), HTML shell (`index.html`) — inlined thành 1 document bởi
  `internal/management/ui.go` (go:embed), serve qua public resource route.
- Theme sync với CPAMC qua cơ chế hiện có (localStorage/iframe) — redesign
  chỉ thay lớp visual, không đổi contract sync.
- i18n: object keys en+vi trong app.js, parity bắt buộc.

## Phases

| Phase | Nội dung | Gate |
|---|---|---|
| 0 | Audit frontend + baseline screenshots | `UI_UX_REDESIGN_AUDIT.md` + before/ |
| 1 | Research design system CPAMC | `UI_UX_REDESIGN_DESIGN_SYSTEM.md` |
| 2 | Shared tokens + component layer (CSS) | tokens thay hardcode; components dùng chung |
| 3 | Global layout: header, tabs, contextual page headers + stats | 2 tab có header/stats riêng |
| 4 | Providers dashboard: toolbar, grid/list, cards, add tile | grid/list persist, responsive |
| 5 | Provider drawers: layout, overview, accounts, models, quota, add/edit | không regression scrollbar/focus |
| 6 | Routing dashboard: stats, master switch, toolbar, priority-chain cards | states đúng semantics backend |
| 7 | Virtual model drawer: general, target editor, advanced, validation, sticky footer | model+reasoning selector đúng metadata |
| 8 | Routing history UI | chỉ dữ liệu backend có |
| 9 | Status system + empty/loading/error/toast chuẩn hóa | không color-only |
| 10 | Theme sync + i18n audit | light/dark/system, parity |
| 11 | Responsive (1920→360, iframe) | không horizontal scroll |
| 12 | Performance + accessibility | keyboard/focus/ARIA/contrast |
| 13 | Visual QA before/after (Playwright) | screenshot matrix |
| 14 | Functional regression (UI flows + go test -race) | existing tests PASS |
| 15 | Docs + release candidate (staging artifact) | SHA256 + install/rollback |

## Acceptance gates (Definition of Done → verify)

- `go test -race ./...`, `go vet` PASS; `node --check` PASS.
- PoC host v8.1.4: routing suites (`routing_poc.sh`, `routing_phase2.sh`,
  `routing_mgmt.sh`) vẫn PASS sau redesign.
- Playwright: flows add/edit/delete provider giả lập? (PoC không có OAuth
  thật — dùng mock) + routing CRUD/priority/reasoning + theme + viewport
  screenshots.
- Không có `artifacts/ui-redesign/after/` thiếu màn hình trong matrix.

## Implementation passes (deepwork)

| Pass | Lane chính | Nội dung | Gate |
|---|---|---|---|
| 1 | designer | Phase 2+3+4: CPAMC tokens 3 themes, shared component CSS refactor, global header + tabs + contextual page headers/stats, Providers toolbar + grid/list + cards + menus | Screenshots desktop/tablet/mobile; không horizontal scroll; functionality cũ giữ |
| 2 | designer | Phase 5+6+7: provider drawers (overview/accounts/models/quota/settings), add/edit provider, routing dashboard cards + priority chain, virtual model drawer | Playwright flows; drawer scrollbar/focus; states đúng |
| 3 | designer | Phase 8+9+10+11: history, status system/states/toasts, theme 3 modes, i18n audit, responsive polish, a11y | Theme screenshots 3 modes; i18n parity; keyboard |
| 4 | designer + fixer | Phase 12+13: perf/a11y fixes, visual QA before/after matrix | Playwright matrix; no overflow |
| 5 | orchestrator + oracle | Phase 14+15: regression suites, docs, RC artifact | go test -race + routing PoC suites; oracle gate |

Rules: mỗi pass commit checkpoint; designer không sửa file Go; fixer chỉ
vào khi cần mechanical JS/wiring hoặc regression fix ngoài visual.

## Risks

- Drawer scrollbar regression (đã fix v0.2.4).
- `.so` size/perf với app.js lớn (go:embed inlining).
- Theme flash trong iframe khi đổi theme.
- Mixed language strings ngoài i18n.
- Routing semantics UI: "last selected" ≠ "đang chạy"; cooldown ≠ quota
  recovered.
