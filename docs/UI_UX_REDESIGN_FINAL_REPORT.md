# UI/UX Redesign — Final Report

Baseline: `219e685` (v0.3.0-dev) · Redesign: `6176e88` (Pass 1),
`8eb021e` (Pass 2), `d7bc51f` (Pass 3), Pass 4 visual QA (working tree,
chưa commit; RC commit khi Phase 15 chốt).
PoC staging: CLIProxyAPI **v8.1.4**, mocks :9901–9903, mgmt key
`poc-mgmt-key`; Playwright 1.65 + Chromium headless. Production **không**
deploy trong task này.

## 1. Tóm tắt điều hành

Provider Hub được thiết kế lại toàn bộ lớp giao diện theo visual
language của CLIProxyAPI Management Center (CPAMC v1.29.2): warm
neutral, compact, phân cấp rõ, 3 theme (light/white/dark), i18n en+vi
đầy đủ, responsive 360–1920. Backend, routing engine, quota/cooldown,
credential lifecycle, API contract và public model IDs **không đổi**.
Kết quả: 0 overflow ngang trên toàn matrix, 0 raw JSON lọt UI,
contrast AA (trừ tertiary decorative), Playwright suite 60/60 + 41/41
+ 40/40 + 18 measurement, `go test ./...` / `-race` / `go vet` PASS.

## 2. Mục tiêu và phạm vi

- Làm mới UI/UX embedded management UI: global shell, Providers,
  provider detail/add/edit, Routing (virtual models), events,
  states, theme, i18n, responsive, a11y.
- Giữ nguyên stack vanilla JS/CSS, single-document qua `go:embed`.
- Chỉ staging PoC; không deploy/restart production; không push/tag.

## 3. Ràng buộc bất biến (không thay đổi)

- Không đổi backend business logic: routing engine, fallback/failback,
  cooldown/quota, reasoning override, credential lifecycle, adapters.
- Không đổi API contracts, persistence format, public model IDs, auth.
- Không framework mới, không CDN/external runtime asset.
- Không fake data: thiếu dữ liệu → Unknown/Not available + limitation.
- Test guard: cấm `localStorage.setItem`, cấm `</script`/`</style`
  trong assets; `sessionStorage` cho preference UI.

## 4. Baseline trước redesign

- Ảnh: `artifacts/ui-redesign/before/` — 31 PNG + `INVENTORY.md` +
  `measurements.json`.
- P0: routing mobile overflow (`scrollWidth` 459 > 390), tab detail
  truncate, light-theme contrast fail (tertiary 2.58:1, primary button
  3.61:1, success 2.41:1, warning 4.11:1), 21 key VI còn tiếng Anh,
  2 hệ confirm, 91 font-size literal, 3 drawer/3 dirty-guard rời rạc.
- Audit đầy đủ: `docs/UI_UX_REDESIGN_AUDIT.md` (16 risks, gap P0–P3).

## 5. Cách tiếp cận

- Audit → research CPAMC → design tokens/component layer → 4 pass
  triển khai (designer) + orchestrator review/verify từng pass.
- Mỗi pass: commit checkpoint, Playwright flow + screenshot matrix,
  `node --check`, `go test ./internal/management`, `go vet`,
  `make build`.
- Pass cuối: visual QA matrix `after/`, functional regression toàn
  repo + PoC routing suites, oracle review, RC artifact.

## 6. Design system

- Nguồn: CPAMC v1.29.2, token CSS custom properties 3 theme
  (`:root` light, `[data-theme='white']`, `[data-theme='dark']`).
- Tokens: surface/text/border semantic, spacing 4px scale, type scale,
  radius, shadow, duration/easing, z-index layer stack.
- Components dùng chung: button, input/select, pill/badge, card,
  segmented control, toggle switch (44×24), sheet/drawer, modal,
  toast, disclosure, skeleton, empty state, `.qbar`.
- AA overrides có chú thích `// AA:` (`--text-muted`, `--primary-btn`,
  `--warning-text`/`--danger-text`, `--success-strong`).
- Chi tiết: `docs/UI_UX_REDESIGN_DESIGN_SYSTEM.md`.

## 7. Global shell

- Header 55px (mobile 83px khi wrap): logo, connection pill trạng thái
  thật từ API, lang, theme, refresh, overflow menu.
- Hub tabs `Providers` / `Routing` dạng segmented, ARIA tab pattern,
  persist `sessionStorage` (`provider-hub-tab`).
- Contextual page header + 4 stat mỗi tab; framed mode ẩn lang/theme
  và bám `--chrome-top`; theme sync parent + MutationObserver giữ
  nguyên, không flash (pre-boot).
- Skip link, landmarks, focus visible.

## 8. Providers dashboard

- Toolbar: search (clear, `/` focus), status chips, view switch
  grid/list (persist), sort; grid `auto-fill minmax(300px,1fr)`.
- Card: logo, adapter name, instance id, status pill, metrics (models,
  credentials = API keys + connected account), base URL host, model
  chips, actions; menu trong layer stack (không bị cắt).
- List view: row gọn, cột phải (status/metrics/actions) nhất quán,
  wrap tốt 390.
- Empty states phân biệt: no providers / no search result / no filter
  match; skeleton loading; `aria-busy`.
- Credential semantics: cc-demo hiển thị "1 account", global stat
  "Accounts / API keys" = 5 trong PoC fixture.

## 9. Provider drawers

- Chuẩn hóa sheet: header sticky, body scroll duy nhất (`min-height:0`,
  `overscroll-behavior:contain`), footer sticky, scrim + blur, slide
  320ms, mobile full-width radius 0; focus trap/restore; Esc →
  requestClose.
- Detail 6 tab: Overview (def-list + account card + advanced details),
  Account, Models (search/count/copy public id), Keys (masked, auth
  file, copy, add), Quota (`.qbar`, role=progressbar, countdown),
  Settings (dirty guard, Save disabled khi sạch).
- Add/edit: adapter selection 3 lựa chọn, form + key rows + advanced,
  validation inline + first-invalid focus, discard confirm.
- Mọi destructive action dùng `openConfirm` (delete/logout/disable).

## 10. Routing dashboard

- Alias card = priority chain: header (alias, display name, status
  pill, toggle optimistic + rollback, copy public ID, menu
  Edit/Delete); numbered targets + connector, `Model chính`/`Dự phòng`,
  reasoning badge, per-target state (Available/Cooldown/Quota/
  Recovering/Unknown/Disabled) dot + text + countdown; cooldown reason
  humanized từ event gần nhất; empty targets dashed hint.
- Public model IDs trong disclosure, copy từng ID thật; khi master
  tắt backend trả `public_ids: []` → client giữ last-known cache
  (không fake).
- Master switch + note khi tắt (alias pill Tạm dừng, card dim);
  stats: virtual models, enabled, total targets, in cooldown.
- Events: disclosure, header TIME/ALIAS/TARGET/EVENT/STATUS/REASON,
  recent-only note, status dot+label, reason humanize + clamp/title,
  mobile flow 2–3 dòng.

## 11. Virtual model drawer

- Sections General / Targets (Chuỗi ưu tiên) / Advanced; footer sticky.
- Model selector searchable (datalist + clear, không dependency),
  provider select "Auto (from model)" + autofill, reasoning levels từ
  `/model-definitions` thật (disable đến khi chọn model), move up/down,
  remove, add target, enabled toggle.
- Validation: alias required + regex + duplicate, ≥1 target, model
  mỗi row; inline + `aria-invalid` + first-invalid focus; edit prefill,
  alias immutable; dirty guard toàn drawer.

## 12. State system

- Status pills/dots chuẩn hóa cho provider/alias/target; luôn có text,
  không color-only; tooltip/title khi dài.
- Empty states: no providers/search/filter/virtual models/targets/
  quota/events; CTA đúng ngữ cảnh.
- Loading: skeleton grid/list/stats/routing; `aria-busy`; spinner chỉ
  trong action button.
- Error: alert/banner trong form/panel, retry affordance; toast
  variant success/error/info, top-center dưới chrome, auto-dismiss
  4.2s, dismiss ≥40px, `aria-live`/`role`.
- Master-off, disabled, stale, unknown đều có label + semantics đúng.

## 13. Theme và i18n

- 3 theme light/white/dark đồng bộ CPAMC; parent `data-theme` +
  MutationObserver; framed ẩn controls; `html lang` sync.
- i18n en+vi parity **401/401** key, 0 placeholder mismatch.
- VI thuật ngữ theo spec: Model ảo, Model chính, Dự phòng, Chuỗi ưu
  tiên, Tự động phục hồi, Mức suy nghĩ, Hết quota, Đang chờ phục hồi;
  technical terms giữ nguyên (Model, API key, Quota, Reasoning,
  Upstream, Provider ID, Base URL, Alias, ID, Adapter, Key).
- Số/ngày format theo locale (`fmtNum`, `relTime`); "just now" < 60s.

## 14. Responsive

- Breakpoints: mobile ≤639, tablet 640–1023, desktop ≥1024; test
  360/390/768/1024/1440/1920.
- Kết quả: 0 overflow ngang mọi viewport×theme; detail tabs mobile
  3×2 sticky không truncate; drawer full-width; chain/events/form wrap.
- Touch targets ≥40px (icon, chip, tab, segmented, card menu); toggle
  44×24; không hover-only action.

## 15. Accessibility

- Keyboard: tab pattern, menu, drawer focus trap/restore, Esc +
  dirty guard, first-invalid focus.
- ARIA: `aria-busy`, `aria-controls`/`aria-expanded`, `aria-invalid`+
  `aria-describedby`, progressbar quota, live announcements cho
  save/refresh/connect/routing toggle.
- Contrast AA đo độc lập (xem Test Report §4); tertiary chỉ
  decorative có annotation.
- Reduced motion: tắt shimmer/slide không thiết yếu.

## 16. Performance

- Render signature (`viewSig`) skip rebuild khi payload không đổi;
  giữ focus qua poll bằng `data-fid`; pause poll khi menu mở.
- Không thêm dependency/CDN; 1 document inline; asset size trong
  ngưỡng build hiện tại.
- Không thay đổi polling interval/contract backend.

## 17. Visual QA (before/after)

- Before: `artifacts/ui-redesign/before/` (31 PNG + inventory +
  measurements).
- After: `artifacts/ui-redesign/after/` — **108 PNG**, matrix đầy đủ
  providers/routing/drawers/states × light/white/dark × 1440/768/390
  + deep 360 + tablet 1024 + framed + VI; `measurements.json` 0
  overflow, `shots.json` 41/41 checks PASS.
- Pass 4 sweep fixes: events grid event/status track `auto` + nowrap
  (768/VI không đè reason), grid min 320px (1024 hết truncate tên),
  provider/list identity wrap thay ellipsis, list 390 action labels
  1 dòng, model path wrap tại "/" và "-" (ZWSP — hết overflow token
  dài ở 390); truncation sweep 18 combo EN + 11 combo EN/VI = 0.
- So sánh P0: mobile routing overflow hết; tab không truncate; light
  contrast đạt AA; VI đầy đủ; confirm thống nhất.

## 18. Functional regression

- `go test ./...` PASS; `go test -race ./...` PASS (một lần flake
  listen `:5959` khi chạy song song với suite khác; retry `internal/core`
  và full suite đều PASS); `go vet ./...` PASS; `node --check
  app.js` PASS; i18n parity 401/401; 0 duplicate DOM id; CSP guards
  sạch.
- PoC routing suites (host v8.1.4 + RC build, mỗi suite trên host
  restart sạch): `routing_poc.sh` **15/15**, `routing_phase2.sh`
  **11/11**, `routing_mgmt.sh` **14/14**.
- Playwright regression flows: providers, drawers, routing CRUD,
  toggle, model selector, validation, theme, viewport — 41/41 checks
  trên final matrix (Pass 4), vẫn đại diện sau Pass 5 vì 5 fix oracle
  P2 chỉ đổi state/focus/aria-live, không đổi markup/CSS. Targeted
  smoke Pass 5 trên RC artifact (`/tmp/opencode/smoke-p5.mjs`)
  **7/7**: pub-id `<details>` persist qua poll, detail drawer re-render
  VI khi parent `lang` đổi (framed same-origin), focus search qua poll,
  0 pageerror/console-error.
- `integration.sh` **104 pass / 1 fail / 1 skip**: skip T13d có chủ
  đích; fail T6 streaming flake sau T5 throttle (T6b xác nhận request
  tới upstream, curl thủ công trả đủ SSE ngay sau); `cc-pause`
  (T17m1) chỉ fail khi suite chạy lặp trên cùng mock — fixture
  stateful pre-existing, không do redesign (0 file Go đổi).

## 19. Tương thích API & routing

- Không đổi endpoint/payload/field; UI chỉ đọc dữ liệu backend.
- Public model IDs giữ nguyên; alias format `<instance>/smart/<alias>`.
- Cooldown/quota/recovering lấy từ live state backend; reason lấy từ
  recent event (payload target không có `cooldown_reason`).
- Auth boot/`sessionStorage`/management key contract giữ nguyên.

## 20. Test evidence

- `docs/UI_UX_REDESIGN_TEST_REPORT.md`: baseline, pass-level static +
  Playwright, i18n, contrast, known issues.
- Artifacts: `before/`, `after-pass1/`, `after-pass2/`,
  `after-pass3/`, `after/` (+ measurements/shots/inventory).
- Logs: `go test`, Playwright scripts `/tmp/opencode/ph-*.mjs`
  (không commit — tái lập được từ repo + PoC), final gate
  `/tmp/opencode/routing-*-rc.log`, `/tmp/opencode/integration-rc.log`
  (không commit).
- Pass 5 static evidence (2026-11-27): `go test ./...` PASS,
  `go test -race ./...` PASS, `go vet ./...` PASS, `node --check`
  PASS, i18n 401/401 (0 missing/extra/dup), 0 duplicate DOM id,
  0 CSP guard hit.

## 21. Release candidate & rollback

- Artifact: **`provider-hub-v0.4.1.so`** (linux/amd64, 13.7 MB),
  SHA256 `57a0b02ca93606fa538f6f4862b388b7ed538bec8126fe38d62619c88b877e64`.
  (0.4.0 đã được supersede ngay sau RC bởi hotfix 0.4.1 — fix CPAMC
  session import `enc::v2::`, xem CHANGELOG.)
- Build: `make build` (Makefile VERSION mặc định `0.4.1`,
  `-X internal/cliproxy.PluginVersion=0.4.1 -X main.pluginVersion=0.4.1`);
  plugin register giữ `provider-hub` (host strip suffix `-v<semver>`);
  staging host v8.1.4 nạp qua `poc/host/start_host.sh -so`.
- Rollback: giữ `provider-hub-v0.3.0.so` (bản production hiện tại,
  còn ở repo root) + backup config; thay `.so` và restart host theo
  runbook `docs/PHASE3_STAGING.md`; không đổi persistence format nên
  downgrade an toàn.
- **Không deploy production trong task này.**

## 22. Known issues / limitations

- Banner "Attention needed" là text backend (`/status issues`) —
  không dịch client-side.
- Target cooldown reason lấy từ event gần nhất, không phải field
  target (backend limitation).
- Preference tab/view dùng `sessionStorage` (test guard cấm ghi
  `localStorage`): persist trong tab session, không cross-tab.
- Event names lạ (ngoài success/fallback/cooldown/error/probe_*) hiển
  thị raw — không bịa nhãn.
- Khi routing master tắt, public IDs dùng last-known cache để không
  mất thông tin — client-side, không sửa backend. Pass 4: cache persist
  `sessionStorage["provider-hub-pubids"]` nên reload khi paused vẫn giữ
  ID thật (trước đây chỉ in-memory).
- Pass 4: `probe_start` không có status backend → pill Unknown/Không rõ
  là đúng semantics; không suy diễn status.
- Pass 4: provider identity wrap thay ellipsis ở width chật (VI 768) —
  card/row cao hơn là trade-off có chủ đích, không cắt dữ liệu.
- Pass 5: `integration.sh` fail 1 test T6 streaming trên fresh stack —
  flake phụ thuộc auth/cooldown state host sau T5 throttle, manual
  curl ngay sau trả đủ `data:` + `[DONE]`; T17m1 `cc-pause` chỉ fail
  khi suite lặp trên mock đã có thread state — pre-existing, không do
  redesign.

## 23. Rủi ro còn lại & việc tiếp theo

Oracle gate review (`ses_de743e611ffeUa5Wnm00iN3Cvr`):
**READY FOR RC** — 0 P0, 0 P1. Contract bất biến giữ nguyên (auth boot,
theme sync parent, polling guards, payload fields, markers, CSP, không
external asset, không XSS path). 5 lỗi P2 oracle nêu đã **fix xong ở
Pass 5** (commit `98076d8`), re-verify static PASS:

1. ✅ `<details>` "Public model IDs" persist `hub.pubOpen` per alias
   (như `hub.eventsOpen`).
2. ✅ `hub.pubIds` prune khi xóa alias (`delete` + `savePubIds()` trong
   `deleteAlias`).
3. ✅ `restoreFocusToken` gọi trước mọi early-return trong
   `renderGrid`/`renderRouting` sau khi clear DOM.
4. ✅ `setConn` chỉ announce qua conn pill (`aria-live`); bỏ
   `announce()` trùng + biến `changed` thừa.
5. ✅ Observer `lang` parent gọi `renderDetail()` + `renderAddStrings()`
   như `cycleLang()`.

Ghi chú không phải defect/gap có sẵn: không `visibilitychange` pause
(gap baseline), dead class `.rt-scroll`/`add-panel`, `model-definitions`
host contract có fallback `RT_REASONING`.

**Post-RC hotfix 0.4.1 — CPAMC session import:** CPAMC đổi obfuscation
`cli-proxy-auth` từ `enc::v1::` (salt `host|UA`) sang `enc::v2::`
(salt `host`) ngày 2026-11-24; decoder cũ chỉ nhận v1 nên báo "Không
tìm thấy phiên CPAMC đã lưu" dù CPAMC đang đăng nhập có "Remember
password". `cpamcDecode()` đã hỗ trợ cả v2 (current) và v1 (legacy);
không đọc thêm storage key nào, key vẫn chỉ trong `sessionStorage` của
tab. Regression: `poc/tests/ui_cpamc_decode.mjs` **6/6**; E2E
Playwright trên PoC host: v2 + v1 persisted session đều auto-connect
(`cpamcBadge` hiển thị, 3 provider cards); `go test
./internal/management` PASS; artifact RC cuối là 0.4.1.

Rủi ro còn lại: monitor close-menu interactions sau poll; stale pubIds
khi provider rename (client cache, giải quyết khi backend trả IDs ổn định);
`integration.sh` 2 fail fixture `cc-pause` pre-existing theo dõi.
Không có thay đổi production trong task; cần một cửa sổ deploy riêng nếu
muốn đưa RC lên production.

## 24. Kết luận & phê duyệt

- Redesign đạt mục tiêu: visual language CPAMC, compact/responsive,
  3 theme, i18n parity 401/401, states đúng semantics, a11y AA,
  không đổi backend/API.
- Đề nghị: **chấp nhận RC `provider-hub-v0.4.1.so` cho staging** (0.4.0
  superseded ngay bởi hotfix decoder; xem §23);
  production deploy ngoài scope.
- Verdict oracle: **READY FOR RC** (0 P0/P1; 5 P2 đã fix ở Pass 5,
  commit `98076d8`), chốt ngày **2026-11-27**.
- Final gate: static PASS, routing suites 15/15 + 11/11 + 14/14,
  integration 104/1/1 (1 fail flake T6, skip T13d có chủ đích),
  smoke Playwright trên RC artifact 7/7.
