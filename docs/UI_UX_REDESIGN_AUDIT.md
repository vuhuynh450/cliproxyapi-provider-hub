# UI/UX Redesign — Phase 0 Audit (read-only)

Audit tồn kho management UI nhúng của provider-hub phục vụ redesign.
Phạm vi đọc: `internal/management/assets/{index.html,app.css,app.js}`,
`internal/management/ui.go`, `internal/management/management.go`,
`internal/management/management_test.go`, README/CHANGELOG/docs, `poc/`,
`scripts/`. Không chỉnh sửa file nào ngoài tài liệu này.

Mọi số dòng (L…) tham chiếu đúng commit baseline bên dưới.

---

## 1. Baseline

- Commit: `219e685` — "feat(ui): disable reasoning select until model
  chosen" (nhánh `main`, `git status` sạch lúc audit,
  `git describe` = `v0.2.4-9-g219e685`; tag `v0.3.0` chưa được tạo).
- Version: `Makefile` L22 `VERSION ?= 0.3.0`, inject qua `-ldflags -X
  …/internal/cliproxy.PluginVersion` (Makefile L25); default code là
  `"0.1.0-dev"` (`internal/cliproxy/dispatch.go` L16).
- Kích thước asset (đếm trên baseline):

  | File | Dòng | Bytes |
  |---|---:|---:|
  | `internal/management/assets/index.html` | 284 | 14,612 |
  | `internal/management/assets/app.css` | 998 | 40,396 |
  | `internal/management/assets/app.js` | 4,760 | 197,625 |
  | `internal/management/ui.go` | 50 | 1,888 |
  | `internal/management/management.go` | 1,008 | 38,003 |

- Docs liên quan UI trong repo: `docs/UI_UX_REDESIGN_PLAN.md` (plan v2,
  non-goals rõ), `docs/UI_UX_REDESIGN_PROGRESS.md` (phase 0 đang chạy),
  `docs/ARCHITECTURE.md` L82 (mô tả contract auth/storage của UI),
  `docs/DECISIONS.md`, `docs/SMART_ROUTING*.md` (routing UI), SDD của đợt
  "UI V2" cũ ở `.superpowers/sdd/ui-v2/` (plan.md + review-*-assets.md).
- `docs/UI_UX_REDESIGN_TEST_REPORT.md` được plan tham chiếu nhưng **chưa
  tồn tại**; `artifacts/ui-redesign/before/` được plan nhắc nhưng **chưa
  có trong repo**.
- Screenshots hiện có: `.openchamber/screenshots/` 50 ảnh thủ công từ
  20–21/10/2025 (auth, dash light/dark en/vi, cc-* states, quota v22/v23,
  v2-* iframe/mobile/drawer) — **trước khi có Routing tab** (v0.3.0),
  không dùng làm baseline visual được.

---

## 2. Kiến trúc frontend

### 2.1 Deliverable & pipeline

- Không framework, không build step: 3 file tĩnh `index.html` +
  `app.css` + `app.js`, embed bằng `go:embed` (`ui.go` L11–18).
- `ui.go` `init()` (L47–50) thay marker `cssMarker`/`jsMarker`
  (consts L20–23) — dòng `<link rel="stylesheet" href="app.css">`
  (index.html L63) và `<script src="app.js"></script>` — bằng nội
  dung inline → **một document HTML tự-chứa** `uiHTML` (var L45).
- `management.go` L973–990 `uiResponse()` phục vụ `uiHTML` kèm header:
  `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, CSP
  `default-src 'self'; style-src 'unsafe-inline'; script-src
  'unsafe-inline'; frame-ancestors 'self'; base-uri 'none'; form-action
  'self'`, `X-Frame-Options: SAMEORIGIN`, `X-Content-Type-Options:
  nosniff` (test khóa ở `management_test.go` L159–186).
- Route public: `GET /v0/resource/plugins/provider-hub/ui`
  (`management.go` L404, đăng ký L364–366; `UIResourcePath` L115).
  JSON routes exact-match `(method, path)` — không path param, id qua
  `?id=`/body (comment L5–7).

### 2.2 Boot & screens

- `index.html` L7–62: script inline resolve theme **trước** CSS, ưu tiên:
  `sessionStorage["provider-hub-theme"]` > `data-theme` của parent
  (same-origin iframe) > `prefers-color-scheme`; MutationObserver theo
  dõi `data-theme` của parent để sync live (L51–60).
- Ba `<section>` screen trong DOM (`index.html` L87–131): `screenBoot`
  (spinner), `screenKey` (form key), `screenApp`; toggle bằng class
  `hidden` qua `showOnly()` (`app.js` L1185–1188).
- Boot IIFE `app.js` L4730–4761: `resolveLang()` → `applyI18n()` →
  `initHeader()` → `initEvents()` → `initChromeOffset()` → 3 nhánh:
  (1) key trong sessionStorage (+ re-verify nguồn cpamc) →
  `showConnecting` → `load()`; (2) decode được session CPAMC → auto
  connect + `watchSession()`; (3) không → `showKey`.
- `initChromeOffset()` (`app.js` L943–959): đo `header.main-header`
  của parent CPAMC → set `--chrome-top` + class `framed` trên `<html>`;
  chạy lại trên `resize` (L4737). Standalone/cross-origin → 0.

### 2.3 Quản lý trạng thái & render

- Vanilla ES5-style, global vars + imperative DOM. Không có module;
  toàn bộ 4,760 dòng trong 1 file scope.
- State singletons: `app` (L963), `detail` (L971, ~15 trường),
  `addState` (L1739), `hub` (L3686), `routeState` (L4230); timers:
  `watchTimer` (L11), `statusPollTimer` (L989), `menuEl/menuAnchor`
  (L990), `connPollTimer` (L2013), `routePollTimer` (L3700).
- DOM helpers: `el()` tạo element + class + textContent (L862),
  `clear()` (L868), `esc()` escape cho innerHTML (L857), `ICONS` map
  SVG string (L870–899), `adapterIcon()` (L900).
- Render theo pattern "clear + rebuild": `load()` → `renderAll()` →
  `renderSummary/renderBanner/renderChips/renderGrid` (L1307–1337);
  `renderRouting`/`renderDetail` tương tự.
- Layer stack chung cho overlay: `pushLayer/removeLayer/topLayer`
  (L996–1008), focus trap `trapKeydown` capture-phase (L1018–1052),
  `openDrawer/closeDrawer/restoreFocus` (L1120–1137), `closeTop()` phân
  phối Esc theo loại layer (L1139–1149). Dropdown menu **không** đi qua
  stack — keydown riêng (L1687–1698).

### 2.4 Auth/session (binding contract — comment L4–6 cấm sửa)

- Key mgmt lưu `sessionStorage["provider-hub-mgmt-key"]`, nguồn
  `"provider-hub-key-src"` = `cpamc|manual` (L8–14).
- `cpamcDecode()` (L21–34): decode `localStorage["cli-proxy-auth"]`
  định dạng `enc::v2::`/legacy `enc::v1::` (base64 + XOR); chỉ đọc khi `isLoggedIn`
  (L35–48). Không enumerate storage, không postMessage (mô tả
  `ARCHITECTURE.md` L82, `ui.go` comment).
- `watchSession()` poll 3s (L50–60): key cpamc biến mất → `sessionEnded()`.
- 401/403 → `__auth__` → `setKey("")` + `stopAll()` + `stopStatusPoll()`
  + `detail.open=false` + `app.status=null` + `closeAllLayers()` +
  `showKey(t("auth.rejected"))` (L1165–1170), rồi throw `__auth__`.

---

## 3. API client + endpoints

### 3.1 Client

- `api()`/`apiHost()`/`apiFetch()` (`app.js` L1153–1179): `fetch` +
  `Authorization: Bearer <mgmtKey>`; parse JSON; lỗi → `Error` với
  `error.message` từ body; 401/403 → `Error("__auth__")` (L1181).
  `API = "/v0/management/plugins/provider-hub"` (L7); host route qua
  prefix `/v8/management` (L1156).
- Không có abort/timeout/retry client-side; mọi "refresh" là full
  `load()` hoặc poll.

### 3.2 Endpoint matrix (UI gọi ↔ backend khai báo)

Backend route registration `management.go` L367–392 (`Routes()`);
id qua `?id=`/`?index=`/`?alias=` hoặc body — exact-match.

| UI call (app.js) | Method + path | Backend |
|---|---|---|
| L1310, L4582 | `GET /status` | `management.go` L370 |
| L1937 | `POST /instances` (spec JSON) | L372 |
| L2650, L2536 | `PUT /instances?id=` | L373 |
| L1711, L2691 | `DELETE /instances?id=` | L374 |
| L1723–1726 | `POST /instances/enable` · `POST /instances/disable?id=` | L375–376 |
| L1725, L2323 | `POST /instances/refresh?id=` | L377 |
| L2595, L2878 POST · L2528 DELETE | `POST /instances/keys?id=` · `DELETE /instances/keys?id=&index=` | L380–381 |
| L2342 | `GET /instances/models?id=` | L379 |
| L2755 | `POST /instances/connect?id=` | L382 |
| L2721, L2804 | `GET /instances/connect-status?id=` | L383 |
| L2794 | `POST /instances/connect-cancel?id=` | L385 |
| L2850 | `POST /instances/disconnect?id=` | L384 |
| L2810 | `POST /instances/plan-refresh?id=` | L386 |
| L3092 | `POST /instances/quota?id=` | L378 |
| L3760 GET · L3979 PUT · L4001 | `GET/PUT /routing` | L387–388 |
| L4546 POST (submitRoute L4511) · L4096 PUT · L4114 DELETE | `POST` · `PUT` · `DELETE /routing/aliases` | L389–391 |
| L3786 | `GET /routing/models` | L392 |
| L3834 (fetchRouteModelDefs L3819) | `GET /v8/management/routing/model-definitions/<provider>` (**apiHost**, per provider, `Promise.all`) | host route, ngoài plugin |

Payload quan trọng UI phụ thuộc: `view.served_at` (server clock cho
countdown — `manage.go` L1090–1092), `managed`, `persisted`,
`catalog` status/stale (`manage.go` L1025–1028), `allow_private_upstream`,
`include_models`/`exclude_models`, `keys[]` masked; routing:
`virtual_models[].public_ids/public_id`, `targets[].reasoning`,
per-target `cooldown_until`/`failures`/`probing` embedded trong target
(`targetStateOf`/`liveTargetState` L3908–3948), history qua
`rt.recent_events || rt.recent` — `routingEvents` tolerate cả 2 field
(L3904–3907).

---

## 4. User flows

### 4.1 Auth

1. Boot → nếu có sessionStorage key: `showConnecting` → `load()`; nguồn
   `cpamc` mà session parent đã mất → `showKey(t("auth.ended"))`
   (boot L4730–4761).
2. Auto-connect: `cpamcSessionKey()` decode được → `showConnecting(
   t("auth.connectingCpamc"))` → `setKey(k,"cpamc")` → `load()` →
   `watchSession()` 3s.
3. Manual: `doConnect()` (L4718–4725) — input `#keyInput` password,
   lỗi hiển thị `#keyMsg role=alert`.
4. Disconnect: `initEvents` → `setKey(""); stopAll(); stopStatusPoll()`
   → `showKey` (L4608).
5. Session watcher: logout CPAMC (key blob biến mất/đổi) → `sessionEnded()`
   (L1214–1220).

### 4.2 Providers dashboard (view `viewProviders`)

- `load()` GET `/status` + `/instances` (L1307–1330) → summary 4 stat
  (`renderSummary` L1365–1398) → issue banner (`renderBanner` L1422–1450,
  split `splitIssues` L1406 + `infoNotesFor` L1417) → filter chips
  (`renderChips` L1476–1490, `aria-pressed`) + search debounce
  (`searchDebounce` L1491) → `providerCard` grid (L1564–1632).
- Card actions: nút Manage (mở detail), menu 3-chấm `openMenu`
  (L1636–1672): enable/disable, refresh models, delete — qua
  `runAction` (L1700–1733); delete dùng `openConfirm` modal danger.
- Empty states: `emptyState()` (L1547–1563) — no providers / no matches.
- Skeleton: `skeletonCards` (L1506–1521) + skeleton số ở stat (L1392).

### 4.3 Add provider drawer (`#addDrawer`, `add-panel`)

- `openAdd` (L1747) → adapter select cards `renderAdapterCards` (L1776)
  3 loại: ollamacloud / openai-compat / commandcode (`adapterIcon` L900);
  `applyAdapterMode` (L1804) chỉnh theo adapter (auto base URL hint
  ollama.com / api.commandcode.ai, key optional cho cc).
- Dynamic key rows `addKeyRow` (L1829–1864); "Advanced" section: base
  URL custom, refresh interval, include/exclude models, private
  upstream checkbox (index.html L193–231).
- `submitAdd` (L1893–1957): validate `fieldErr` inline, POST
  `/instances`, toast + `scrollToCard` (L1961).
- Dirty-discard: `requestCloseAdd` (L1974–1989) dùng **`window.confirm`
  native** `t("add.discard")`.

### 4.4 Detail drawer (`#drawer`, 6 tab có điều kiện)

- `TABS = [overview, models, keys, quota, settings]` (L1995) +
  `account` chỉ cho commandcode (`tabsFor` L1999); `selectTab`
  (L2094) với roving tabindex + Home/End/arrow (L2065–2090).
- `openDetail` (L2015): `ccStopPoll()` chống leak → render →
  `startStatusPoll` 15s (L2038, L4578–4589) **chỉ chạy khi drawer mở**.
- Overview (L2214–2317): defRows id/adapter/base URL/status/refreshed/
  managed vs not-persisted, nút Refresh models (`doRefreshModels`
  L2319) + nhóm `gAcc` riêng cho commandcode (L2254–2290).
- Models (L2339–2487): `ensureModels` lazy-fetch GET models; search
  `modelSearchTimer` (L2355); row copy id → `announce` (L2443);
  `fmtNum` L2468.
- API Keys (L2491–2663): liệt kê masked `key.label || "key "+k.index`
  (L2506), per-key add/remove (POST/DELETE `/instances/keys` L2528,
  L2595), show/hide (`ICONS.eye`, L2582), copy; config-instance →
  confirm "convert to managed" `openConfirm` L2520/L2645 → PUT
  `/instances`.
- Account — commandcode browser connect (L2670–3071):
  `ccConnect` (L2745) `window.open(authorizeUrl)` (transient activation,
  comment L2742) → `ccBeginPoll` GET `connect-status` **2s, cap 5 phút**
  (`CONN_POLL_MS/CAP_MS` L2670, `ccTick` L2711) → connected plan/
  identity/`fmtDateTime`; cancel (`ccCancelWait` L2782), re-open
  (L2995), `ccCheck` plan-refresh (L2798), `ccDisconnect` confirm
  (L2841), submit `user_…` key trực tiếp (`ccSubmitKey` L2870).
- Quota (L3077–3548): `ensureQuota`/`doQuotaRefresh` lazy (L3077–3115),
  `quotaFail` (L3117); normalized contract mọi field optional
  (`numOrNull` L3227): progress bar `qprog` (L3278), window+credit rows
  (`qWindowEl` L3293, `qCreditsEl` L3315, `qPurchasedEl` L3347,
  `renderNormalized` L3356), usage group rows + weekly + history
  (L3370–3503), balance (L3505); countdown `resetIn` dùng `served_at`
  (L3261) — export `window.__phResetIn` (L3271) cho fixture headless.
- Settings (L3554–3666): `field()` helper (L3668) + `setBaseline`
  dirty-check; save PUT; discard dùng `window.confirm` `t("set.discard")`
  (L2042).

### 4.5 Routing view (`viewRouting`)

- Hub tabs `hubTabs` roving tabindex (`renderHubTabs` L3704,
  `selectHubView` L3715); `startRoutePoll` GET `/routing` **mỗi 5s**
  `rtTick` (L3701, L3740–3754) chỉ khi tab routing đang xem; models
  cache `RT_MODELS_TTL_MS` 30s (L3702, `fetchRouteModels` L3780);
  `fetchRouteModelDefs` qua host `/v8/management` per-channel (L3819–3871).
- `renderRouting` (L3955–4051): toggle enabled (PUT `/routing`), alias
  list `aliasCard` (L4053–4173): display name, `public_id`/`smart/` +
  alias fallback (L4065), usage string `<instance>/smart/<alias>`
  (L4170), per-target live state (`targetStateOf`/`liveTargetState`
  L3908–3948 — backend embed `cooldown_until`/`probing`/`failures` trên
  target, tolerate thêm `state` map keyed `provider|model`), badge
  text qua key `rt.state.cooldown`; actions edit/disable/delete
  (`openConfirm` L4108), copy public id → announce (L4083).
- `eventsSection` (L4175–4226): lịch sử events gần nhất.
- Route drawer (`#routeDrawer`, `add-panel` chung class): `openRouteForm`
  create/edit (L4458–4486), alias input + display name, target rows
  `rtRow` (L4303–4389) — model dropdown (datalist `rtResetDatalists`
  L4409, `fetchRouteModels`), reasoning select per-model levels từ
  host defs (`rtReasonLevelsFor` L4238, fallback `RT_REASONING` L4231,
  `rtFillReason`/`rtSyncReason` L4250–4289), reorder `rtMoveRow`
  (L4400), `rtRenumber` (L4390); `submitRoute` POST/PUT aliases
  (L4511–4564); `requestCloseRoute` dirty → `window.confirm`
  `t("rt.discard")` (L4565–4574).

### 4.6 Feedback layer

- `toast(msg, kind)` (L1054–1074): auto-dismiss 4.2s, spinner icons,
  đưa vào `#toasts` (aria-live region).
- `openConfirm` modal (L1080–1116): `role=dialog aria-modal`, nút
  Cancel/OK (danger → `primary-danger`), Esc qua `closeTop`/`_cancel`,
  focus OK, restore focus về opener.
- `window.confirm` native vẫn dùng 3 chỗ (L1985, L2042, L4569) —
  inconsistency.

---

## 5. Component inventory

Định vị bằng selector CSS (`app.css`) ↔ builder JS (`app.js`) ↔ DOM
(`index.html`).

| Component | CSS | JS | Notes |
|---|---|---|---|
| Topbar/brand + actions | `.top` L122, `.brand` L131, `.top-actions` | `initHeader` L1269 | sticky `top: --chrome-top`, z-30 |
| Skip link | `.skip` L107 | — | index.html L66, `:focus` reveal L113 |
| Toasts | `#toasts` L854 | `toast` L1054 | z-90, fixed top-right, aria-live |
| aria-live region | `.sr` L102 | `announce` L1076 | `#live` index.html L67 |
| Buttons | `.btn` L153–195 (primary/ghost/icon/danger/link/sm) | mọi builder | `.btn.icon` 40×40, `.spinner` inline |
| Inputs/labels/errs | `.input` L225, `.lbl` L221, `.err` L246 | `fieldErr` L1871 | `.input:focus` ring L233 |
| Modal confirm | `.modal` L469–470, `.modal-panel` L837 | `openConfirm` L1080 | z-60 |
| Drawer + backdrop | `.drawer` L469, `.backdrop` L473, `.drawer-panel` L477 | `openDrawer` L1120 | z-40, width `min(720px,100%)` |
| Detail tablist | `.tablist` L535, `.tab` L546 (đã fix scroll ngang ở v0.2.4 — CHANGELOG L54+) | `renderTabs`/`selectTab` L2065–2120 | panels `role=tabpanel` index.html L150–155 |
| Hub tabs | `.hubtabs` L921 | `renderHubTabs` L3704 | index.html L113–116 |
| Summary stat cards | `.summary` L304 grid 4 cột | `renderSummary` L1365 | `.stat` L309, `.stat-ic` L315 |
| Issue banner | `.banner` L292 | `renderBanner` L1422 | split warn/err L1406 |
| Chips filter | `.chip` L354 | `renderChips` L1476 | `aria-pressed` |
| Search toolbar | `.search` L346, `.toolbar` L342 | debounce L1491 | input `type=search` |
| Provider card | `.pcard` L372, `.glogo` L386, hover L379 | `providerCard` L1564 | `role=listitem` L1566, `:hover/:focus-within` |
| Dropdown menu | `.menu` L451 (z-80) | `openMenu` L1636 | `role=menu/menuitem`, focus first item |
| Add/route form | `.drawer-panel` L477, `.sel-cards` L796; `add-panel` chỉ là class HTML dùng chung, không có rule CSS | `renderAdapterCards` L1776, `openRouteForm` L4458 | shared drawer class |
| Key rows (add) | `.key-row` L736 | `addKeyRow` L1829 | remove per row, eye toggle |
| Keys panel (detail) | key list classes | `renderKeys` L2491 | masked label + auth_file mono |
| Account panel (cc) | account classes | `renderAccount` L2901 | states: notconnected/waiting/connected |
| Quota widgets | `.qbar` L659, `.qbar-fill` L663 | `qprog` L3278, `renderUsageSec` L3484 | `role=progressbar` + aria-valuenow; countdown `fmtCountdown`/`resetIn` |
| Settings form | `.field` L236 | `field` L3668, `renderSettings` L3554 | dirty baseline |
| Alias card (routing) | `.rt-top` L926, `.rt-target` L937 | `aliasCard` L4053 | live target state dots |
| Events list | `.rt-evtable` L959, `.rt-scroll` L971 | `eventsSection` L4175 | recent history |
| Route target row | `.rt-trow` L972, `.rt-rowmove` L986 (datalist + select) | `rtRow` L4303 | reorder buttons, reasoning select |
| Skeleton | `.skel` L328 | `skeletonCards` L1506, L1392 | shimmer |
| Empty state | `.empty` L433 | `emptyState` L1547 | icon+title+sub+CTA |
| Spinner | `.spinner` L884, `.spinner.lg` L889 | innerHTML chèn | boot card + button loading |

Icon set `ICONS` (L870–899) — 28 icon SVG inline: plus, x, check,
search, refresh, sun, moon, globe, layers, key, box, server, cloud,
dots, chevDown, chevRight, eye, eyeOff, warn, info, trash, copy,
power, link, gauge, term, user, route; `aria-hidden` hầu hết qua
wrapper.

---

## 6. Design tokens

### 6.1 Có sẵn

`app.css` `:root` L6–50 + `[data-theme="dark"]` L52–79. Palette
warm-neutral mượn tinh thần CPAMC:

- Màu: `--bg-primary/secondary/tertiary`, `--text-primary/secondary/
  tertiary`, `--border-color`, `--border-primary`, `--primary-color`,
  `--primary-hover`, `--success-color`, `--warning-color`,
  `--error-color`, `--amber-color`, badge pairs `--success-badge-*`,
  `--failure-badge-*` (error/failure).
- Derived aliases L32–44: `--bg-card`, `--bg-raised`, `--bg-hover`,
  `--ring`, `--warning-text`, `--danger-bg/-text`, `--backdrop`,
  `--scrim`, `--focus-ring`.
- Font stacks: `--font-sans`, `--font-mono` (L41–46).
- Layout hook: `--chrome-top` (L47–50) — duy nhất cho cơ chế iframe.
- Shadow: `--shadow`, `--shadow-lg` (2 mức).
- Radius token chỉ `--radius-md: 8px` (L28).

### 6.2 Đo lường sử dụng

- `var(--*)` dùng 285 lần; nhiều nhất `--text-secondary` 41,
  `--border-color` 40, `--text-primary` 24, `--text-tertiary` 22.
- **Không có spacing scale, không có type scale token:**
  - 91 khai báo `font-size` với 14 giá trị khác nhau — `12.5px` ×25,
    `13px` ×16, `12px` ×16, `13.5px` ×10, `11px/11.5px` còn sót.
  - `border-radius` literal 13 giá trị khác nhau (10px ×14, 8px ×7,
    5px ×4, 12px ×4, 7px/14px ×2, 3px/2px/1px, 99px ×2 vs 999px ×4).
  - z-index rải literal: 60 skip-link L107, 30 `.top` L122, 80 `.menu`
    L451, 40 drawer L469, 60 modal L470, 5 sticky header L535,
    90 toasts L854.
- Durations literal `.18s` v.v. rải rác; chỉ có 1 block
  `prefers-reduced-motion` L991–997.
- Inline style trong JS: skeleton blocks hardcode `width/height/px`
  (~9 chỗ, vd. L1392, các `.skel` L1510).

### 6.3 Contrast đo lại (WCAG AA 4.5:1 text)

| Cặp | Ratio | Đánh giá |
|---|---:|---|
| light `--text-primary` #2d2a26 / #faf9f5 | 13.55 | PASS |
| light `--text-secondary` #6d6760 / #faf9f5 | 5.30 | PASS |
| light `--text-tertiary` #a29c95 / #faf9f5 | **2.58** | FAIL (dùng 22×) |
| light `--text-tertiary` / `--bg-primary` #f0eee8 | **2.34** | FAIL |
| light `--primary-color` #8b8680 / #faf9f5 | **3.43** | FAIL text / borderline UI |
| nút primary: trắng / `#8b8680` | **3.61** | FAIL text |
| light `--warning`/`--error` #c65746 / #faf9f5 | **4.11** | FAIL (4.5:1) |
| light `--success` #10b981 / #faf9f5 | **2.41** | FAIL |
| dark `--text-tertiary` #9c958d / #151412 | 6.22 | PASS |
| dark `--warning-text` #f1b0a6 / #151412 | 10.08 | PASS |
| `--focus-ring` `#8b8680` alpha 0.3 (light) | yếu | dễ mất trên nền ấm |

Light theme là vùng lỗi contrast chính; dark theme tương đối ổn.

---

## 7. Responsive

- Breakpoints: `@media (max-width: 1023px)` L899 (summary 4→2 cột);
  `@media (max-width: 639px)` L902 là "mobile" chính — `.top` padding,
  `.brand-sub` ẩn, `.page` padding, summary 2 cột, grid 1 cột,
  `.drawer-panel` full-width không border-left, `.sel-cards` 1 cột,
  `.toolbar` dọc, `.search` full-width (L902–915); `@media (max-width:
  520px)` L730 chỉ co quota labels (`.quse-model`, `.qbar-label` →96px).
  Hai ngưỡng mobile không đồng nhất (520 chỉ riêng quota; mọi thứ khác
  dùng 639) — cần chuẩn hóa trong token system.
- Grid provider: `repeat(auto-fill, minmax(320px, 460px))` L370 → tự
  co; summary `repeat(4,1fr)` L305 → 2 cột <1023px.
- Drawer `width: min(720px, 100%)` L477 → full-width <639px.
- Menu clamp theo `innerWidth` + `chromeTop` (L1660–1667).
- `--chrome-top` dịch toàn bộ top-anchored layers khi framed
  (`.drawer,.modal` top L469; `.top` sticky L122; skip L113; toasts
  L854); `html.framed` **ẩn nút lang + theme** (L130).
- `prefers-reduced-motion: reduce` L991–997 (1 block cuối file).
- Khoảng trống: chưa rà soát touch target <40px trên mobile, chưa có
  breakpoint cho drawer content mật độ cao (quota widgets, route rows);
  `.skel` inline `style` px không scale; viewport meta chuẩn
  (`index.html` L5).

---

## 8. Accessibility

### 8.1 Đã có (khá đầy đủ về mặt cấu trúc)

- Landmarks: `<header>`, `<main id="main">` (index.html L71, L87),
  skip link (L66), `#live` `aria-live=polite` (L67), `#toasts`
  `aria-live` + `aria-label` (L68).
- Hệ tab đúng pattern ARIA: hub tabs `role=tablist/tab/aria-selected/
  aria-controls/tabindex` (index.html L113–130) + roving tabindex +
  Home/End trong JS (L2075–2090, tương tự detail tabs).
- Drawers/modal `role=dialog aria-modal="true" aria-labelledby`
  (index.html L137, L162, L236, L279); `aria-hidden` toggle trên
  wrapper.
- Focus: `::focus-visible` ring (app.css L99), focus trap trong layer
  `trapKeydown` (L1018–1052), autofocus `[data-autofocus]`/first
  focusable (L1123–1127), `restoreFocus` (L1133).
- Form errors `role=alert` (index.html L100, L172, L180, L187, L217,
  L246, L251, L261); labels `for=` đầy đủ; `aria-labelledby` cho
  `role=group` key rows (L191, L260).
- Menu: `role=menu/menuitem`, `aria-haspopup`, `aria-expanded` sync
  (L1584–1586, L1670, L1676); ArrowUp/Down/Escape/Tab (L1687–1698).
- Provider grid `role=list` + card `role=listitem` (L125, L1566).
- Quota progress bar `role=progressbar` + `aria-valuemin/max/now` +
  `aria-label` (`qprog` L3278–3289) — đúng pattern.
- Toasts/announce qua `aria-live`; `relTime` có chuỗi i18n; reduced
  motion block L991.
- Icons `aria-hidden`; `aria-label` cho icon-only buttons (L1584, L82
  html `aria-label="Refresh"` dự phòng khi i18n chưa chạy).

### 8.2 Gaps

- Contrast light theme FAIL ở tertiary text, primary button,
  success/warning (§6.3).
- `role=menu` container nhưng menu **nằm ngoài layer stack**: không
  trap khi Tab vòng (Tab đóng menu — hợp lệ theo pattern), chưa có
  `aria-controls`, anchor không trỏ `id`.
- Confirm modal `aria-labelledby="modalTitle"` tham chiếu `id` được
  gán động mỗi lần mở (L1085) — hoạt động nhưng dễ vỡ nếu đổi builder.
- `window.confirm` native 3 chỗ (L1985, L2042, L4569) không style,
  không qua focus trap.
- `aria-live` dùng ít: `announce()` chỉ 3 call-site (L2164, L2443,
  L4083); trạng thái async quan trọng (loading, connect-waiting, poll
  lỗi) không announce.
- Skeleton/loading không `aria-busy`; stat skeleton `<span class="skel"
  style=…>` đọc được như text trống.
- `::focus-visible { outline: none; box-shadow: var(--focus-ring) }`
  (L99) — focus ring là box-shadow alpha 0.3, dễ chìm; một số
  control (chip, card) chưa chắc thể hiện rõ state focus.
- Không `aria-current` cho trạng thái nav; chips filter dùng
  `aria-pressed` (đúng) nhưng thiếu nhóm label cho group `statusChips`.
- Keyboard: drag-order route targets chỉ có nút ↑/↓ (`rtMoveRow`
  L4400) — OK cho keyboard, nhưng screen reader không được báo thứ tự.
- `html lang` set động đúng (L840) nhưng `<html lang="en">` tĩnh
  (index.html L2) — SR sẽ đọc mặc định en trước khi boot.
- `autocomplete="off"` + `type="password"` trên key input hợp lý;
  nhưng không `name`/`form` thật → password manager không hỗ trợ.

---

## 9. i18n

### 9.1 Cơ chế

- `I18N` object phẳng: `en` L76–432, `vi` L434–790; **330 keys mỗi
  locale, parity 100%** (đếm line `^    "…":` cả hai block; không key
  lệch nào).
- `t(key, vars)` L834 với interpolate `{n}`…; `plural(one,many,n)`
  L1246 (2 form — đủ cho en/vi nhưng kém tổng quát).
- Áp dụng: `data-i18n` (textContent), `data-i18n-aria`, `data-i18n-ph`,
  `data-i18n-title` — `applyI18n` L839–853; `documentElement.lang` set
  động L840.
- Resolution order `resolveLang` L823: `provider-hub-lang`
  sessionStorage override > blob `cli-proxy-language` của CPAMC
  (`cpamcLang` L795) > `parentLang` (L812) > `navigator` (`normLang`
  L820).
- Dynamic keys: `t("tabs." + name)` (L2075) → `tabs.*`; `plural()` →
  `common.modelsOne/Many`, `common.keysOne/Many`, `quota.reqOne/Many`,
  `rt.aliasesOne/Many`; `status.*`, `adapter.*`, `act.*` qua biến
  (L1250, L1257, L1728–1729). **Static grep t() thiếu ~40 key** — cần
  cẩn thận khi bóc tách/kiểm tra dead keys.

### 9.2 Vấn đề phát hiện

- `data-i18n` trong HTML: 45 attr, **tất cả resolve**; t() dùng ~249
  key trực tiếp + nhóm dynamic.
- **VI chưa dịch / giữ nguyên EN** (21 cặp giá trị trùng nhau; một số
  là tên riêng đúng nhưng vài cái là chuỗi UI thật):
  - `auth.label` = "Management key" (vi L458 vùng ~; rõ ràng chưa dịch);
  - `quota.reqOne`/`quota.reqMany` = "{n} request(s)";
  - `rt.enabled` = "Smart routing", `rt.aliasesOne/Many` = "{n} virtual
    model(s)", `rt.state.cooldown` = "Cooldown {t}";
  - `common.modelsOne` = "{n} model", `tabs.models` = "Models";
  - các cái có thể chấp nhận: `Base URL`, `ID`, `Adapter`, `Key`,
    `Alias`, `Ollama Cloud`, `Command Code`, `user_…`, `sk-…`.
- Hardcode strings ngoài hệ i18n:
  - `"key " + k.index` fallback label (L2506);
  - `"smart/" + alias` + `"<instance>/smart/" + alias` (L4065, L4170);
  - nhãn nút ngôn ngữ `"EN"/"VI"` (L1281, L1297);
  - brand `<h1>Provider Hub</h1>` (index.html L74);
  - dấu ngoặc typographic `“id”` trong confirm delete (L1705);
  - `header` fallback `aria-label="Refresh"`/`title=""` (index.html
    L82 — title rỗng tĩnh).
- `fmtDateTime`/`fmtDay*` map locale đúng (`vi-VN`/`en-US`, L2895,
  L3235, L3243); `fmtUsd` hardcode `"$"+toFixed(2)` (L3228);
  `fmtCountdown` theo i18n `quota.dur*` (L3251–3258).
- Không có external resource (font/icon) → i18n self-contained;
  `<html lang="en">` tĩnh + script boot set lại (gây flash ngôn ngữ
  rất ngắn).

---

## 10. Technical debt / duplication

1. **File đơn 4,760 dòng** chia section bằng banner comment; không có
   module boundary; nhiều state global chéo (§2.3) — redesign phải quyết
   định chia file hay giữ (đang bị ràng buộc inline `</script>` —
   `management_test.go` L216 fail nếu asset chứa `</script`).
2. **3 drawer triển khai riêng**: detail (`openDetail` L2015 +
   `requestCloseDetail` L2040), add (`openAdd`/`requestCloseAdd`
   L1747/L1974), route (`openRouteForm`/`requestCloseRoute`
   L4458/L4565) — cùng pattern open/focus/dirty/close nhưng lặp logic
   dirty-guard (`routeState.dirty`, `addState.dirty`, `setBaseline`/
   `detail.settingsDirty` 3 cơ chế khác nhau).
3. **Confirm 2 hệ**: `openConfirm` styled (L1080) vs `window.confirm`
   native 3 chỗ (L1985, L2042, L4569) — chọn 1 cho redesign.
4. **Polling rải rác**: `watchSession` 3s (L52), `statusPoll` 15s
   (L4580), `routePoll` 5s (L3701/3742), `connPoll` 2s cap 5min
   (L2670/2738), TTL model defs 30s (L3702) — quản lý thủ công qua
   `stopAll`/`stopStatusPoll`/`ccStopPoll`/`stopRoutePoll`; dễ leak
   (đã có comment "must not leak" L2019). Redesign nên có 1 lifecycle.
5. **Render full-rebuild**: `renderAll`/`renderRouting`/`renderDetail`
   clear+rebuild DOM → mất focus/selection; status poll 15s rebuild
   cả grid khi drawer mở (`syncDetailAfterLoad` L1339 patch lại —
   fragile); `renderGrid` rebuild khi type search (debounce L1491).
6. **Skeleton inline style** px trong JS (L1392, L1510 vùng 1506–1521)
   — vi phạm tách style/không token hóa.
7. **Spinner trong nút** lặp pattern `innerHTML = '<span
   class="spinner"></span> ' + esc(t(...))` (L1936, L2230, L3151,
   L4545, v.v.).
8. **Icon SVG inline strings** (28 icon trong `ICONS`) — không có
   sprite/component; `innerHTML` trực tiếp 18 chỗ ngoài ICONS (đều
   static/spinner/toast icon — an toàn nhưng rải rác).
9. **Adapter branching rải rác**: `inst.adapter === "commandcode"` và
   `adapterIcon`/`adapterLabel`/tab quyết định ở nhiều chỗ (L1999,
   L2214, L2901, L1257, L900) → thêm adapter mới phải sửa nhiều điểm.
10. **Duplicated select-card/row builders**: adapter cards (L1776) vs
    route target rows (L4303) cùng pattern grid+select nhưng 2 code path.
11. **`keysDraft`/`keysAddBusy` workaround** (L985–986) để giữ input khi
    re-render — symptom của render-full-rebuild.
12. **Magic numbers**: toast 4.2s (L1068), focus delay 60ms/80ms/30ms,
    menu width 190px (L1660), skeleton sizes literal, z-index (§6.2),
    `RT_REASONING` fallback list (L4231) mirror backend.
13. Không lint/format/test cho JS/CSS; `cssEsc` (L1969) hand-rolled.
14. `gitignore`/repo chứa `.superpowers/` SDD cũ của đợt UI V2 — hữu
    ích để đối chiếu checklist nhưng không phải source of truth.

---

## 11. UI test harness + browser automation

### 11.1 Hiện trạng

- **Không có `package.json`, `node_modules`, playwright/puppeteer
  config hay `.spec.*`** trong repo (find toàn cục = 0).
- Go tests `internal/management/management_test.go` cover: header
  security + CSP (L159–186), asset composition `TestUIComposedAssets`
  (L190–220) — kiểm tra marker đã resolve, `</style>`/`</script>` tồn
  tại, `uiHTML` chứa cssAsset/jsAsset, **cấm `</script` trong app.js**
  (L216). Không test hành vi UI.
- `poc/tests/` (10 script `.sh`): `integration.sh` T8c (L319–324) chỉ
  `curl` kiểm tra `GET /ui` trả 200 + có `<html`; T12 (L598–624) test
  create qua API rồi kiểm publish — **không render**, không chạy JS.
  Các script khác (`routing_mgmt.sh`, `security_mgmt.sh`, `stability.sh`,
  `live_*.sh`, `protocol_compat.sh`, `routing_phase2.sh`,
  `routing_poc.sh`, `staging.sh`) là curl-based API/integration.
- `poc/run_poc.sh`, `poc/mocks/main.go` — mock upstream Go; `poc/README.md`
  + `poc/CONTRACT.md` mô tả harness; `.so` mặc định POC artifact.
- `scripts/` chỉ có `build_all.sh`, `release.sh`, `cccatalog/` — không
  liên quan UI.
- `window.__phResetIn` (app.js L3271) — export hàm `resetIn` "for the
  headless fixture" (comment) → từng có fixture headless đo countdown,
  **không còn trong repo** (không file test nào dùng nó).
- Screenshots `.openchamber/screenshots/` 50 ảnh 20–21/10/2025 (auth
  light, dash dark EN, mobile dash, cc-* states, quota v22/v23, v2-*)
  — tạo thủ công, **cũ**, không có routing UI (tồn tại từ v0.3.0).
- Hệ thống hiện tại có sẵn runtime: `node v24.22.2`, `npx` có, cache
  `~/.cache/ms-playwright` chromium-1234/1248/1254 + headless shells,
  `npx playwright --version` = **1.65.1** → có thể dựng E2E mà không
  cần cài browser. `openchamber_web` tool (browser panel) cũng khả dụng.

### 11.2 Gap

- Redesign cần: snapshot/screenshot baseline mới (plan yêu cầu
  `artifacts/ui-redesign/before/` nhưng dir chưa có), harness headless
  tái tạo (Playwright 1.65.1 sẵn; cần fixture serve `uiHTML` + stub
  `/v0/management/*` — `__phResetIn` là hook còn sót lại chứng tỏ từng
  có pattern này), và scripted a11y check (axe) — hiện tất cả đều
  **không tồn tại**.

---

## 12. Rủi ro cho redesign (điểm phải giữ / dễ vỡ)

1. **Single-file CSP contract**: mọi style/script phải inline; cấm
   external resource, cấm chuỗi `</script` trong JS (`management_test.go`
   L216) và `</style>` trong CSS. Redesign chia file → phải đổi `ui.go`
   composer + giữ marker mechanism (hoặc viết composer mới tương đương).
2. **Auth binding contract** (comment `app.js` L4–6 + `ARCHITECTURE.md`
   L82): chỉ đọc 2 localStorage key `cli-proxy-auth` + `isLoggedIn`;
   sessionStorage mgmt key; watcher 3s; không postMessage, không key
   vào URL/log. Mọi refactor boot phải giữ nguyên.
3. **Parent-iframe coupling**: đọc `window.parent.document` cho theme
   sync (`data-theme` + MutationObserver) và chrome offset
   (`header.main-header`). Cross-origin-safe (try/catch) — redesign không
   được giả định parent DOM shape mới nếu CPAMC chưa đổi; mọi top-fixed
   layer phải trừ `--chrome-top`.
4. **`html.framed` ẩn lang/theme buttons** (app.css L130): nếu redesign
   di chuyển 2 nút này, phải giữ hành vi tương đương khi framed.
5. **Host routing exact-match**: không path param → giữ `?id=`; prefix
   `API`/`apiHost` hardcode — đổi path là đổi contract.
6. **`served_at` clock contract**: countdown quota/reset phụ thuộc
   `view.served_at` UTC (`manage.go` L1090) — UI redesign phải giữ
   cơ chế hoặc hiện "Not available" theo non-goal "không fake data".
7. **Poll lifecycle**: timing đang tinh chỉnh để không leak (comment
   L2019); thay kiến trúc render (ví dụ partial update) phải giữ guard
   tương đương: route poll chỉ khi tab active, status poll chỉ khi
   detail mở, conn poll cap 5 phút.
8. **Re-render mất focus**: nếu redesign giữ full-rebuild, mọi vấn đề
   focus/scroll hiện có sẽ lặp lại; nếu chuyển partial render, cần
   reconcile draft states (`keysDraft`, `modelQuery`, `searchDebounce`,
   `routeState.dirty`, `setBaseline`).
9. **Dynamic i18n keys** (`t("tabs."+x)`, `plural`, `status.*`,
   `adapter.*`): đổi cấu trúc key phải cập nhật cả call-site động;
   `data-i18n*` attr pipeline cũng phụ thuộc DOM tĩnh của index.html.
10. **Backend payload fields** UI phụ thuộc: `managed`, `persisted`,
    `catalog.stale`, `disabled`, masked `keys[].label/index/auth_file`,
    `public_ids`, `targets[].reasoning`, per-target
    `cooldown_until`/`probing`/`failures` (hoặc `state` map) —
    non-goal "không đổi API contract" nghĩa là UI phải render đủ các
    field này hoặc hiển thị Unknown.
11. **Reasoning levels per-model**: `fetchRouteModelDefs` gọi host
    `/v8/management` (ngoài plugin API) — fallback `RT_REASONING`
    (L4231) nếu host thiếu; redesign giữ fallback.
12. **`data-i18n` không re-run sau render động**: `applyI18n` chạy 1
    lần boot + khi `cycleLang` re-render explicit (L1299–1302) — code
    mới render sau phải tự `t()` hoặc gọi `applyI18n` lại.
13. **Drawer shared class `.add-panel`**: route drawer reuse CSS của
    add drawer (index.html L236) — đổi selector sẽ ảnh hưởng cả hai.
14. **Window.confirm → openConfirm**: nếu thay, phải map Esc path
    (`closeTop`→`_cancel`) + dirty semantics.
15. **Overlay persistence**: instances UI-managed lưu
    `<auth-dir>/provider-hub.overlay` (README L107); badge
    "not persisted" trong UI — redesign không được ẩn mất trạng thái
    này.
16. `ui.go` comment + test ghim marker lines (`cssMarker`/`jsMarker`,
    L20–23); đổi `<link>/<script>` lines trong index.html phải đồng bộ
    marker constants trong `ui.go` và test L195.

---

## Gap list (ưu tiên — không kèm thiết kế giải pháp)

### P0 — chặn release / sai chuẩn nghiêm trọng

1. Contrast light theme FAIL ở 4 nhóm màu dùng rộng (tertiary 22×,
   primary button, success, warning/error 4.11) — §6.3.
2. Không có browser E2E/screenshot baseline nào cho UI mới
   (routing UI chưa từng được chụp) — §11; `artifacts/ui-redesign/`
   plan nhắc nhưng thiếu.
3. VI locale có chuỗi chưa dịch (`auth.label`, `quota.req*`,
   `rt.enabled`, `rt.aliases*`, `rt.state.cooldown`, `common.modelsOne`,
   `tabs.models`) — §9.2.
4. Hai hệ confirm: `window.confirm` native vs `openConfirm` styled
   (L1985, L2042, L4569) — §4.3/§10.3.

### P1 — nợ kiến trúc nổi bật

5. Không có design token cho spacing/type/radius/z-index/duration —
   91 font-size literal (14 giá trị), 13 radius literal, 7 z-index
   literal — §6.2.
6. 3 drawer song song + 3 cơ chế dirty-guard khác nhau — §10.2.
7. Render full-rebuild mất focus/scroll; `syncDetailAfterLoad` fragile;
   `keysDraft` workaround — §10.5/§10.11.
8. 5 poll/timer tự quản lý, lifecycle phân tán — §10.4.
9. Breakpoints không nhất quán (520px chỉ riêng quota labels vs 639px
   mobile chung), `.framed` coupling, inline-style skeleton px — §7.
10. Focus ring alpha 0.3 yếu + `outline:none` mà không fallback
    (app.css L99) — §8.2.
11. `aria-live`/announce coverage mỏng (3 call-site) — §8.2.

### P2 — nợ vừa

12. Monolith 4,760 dòng không module; adapter branching rải; magic
    numbers — §10.1/§10.9/§10.12.
13. Hardcoded non-i18n strings (`key N`, `smart/`, EN/VI, brand,
    `“id”`, fallback title rỗng) — §9.2.
14. Menu ngoài layer stack (pattern riêng, Esc xử lý kép) — §2.3/§8.2.
15. `<html lang="en">` tĩnh vs runtime switch — §9.2.
16. `__phResetIn` export cho fixture đã mất — dead hook hoặc cần
    fixture mới (§11.1).
17. Screenshots cũ + TEST_REPORT.md thiếu — baseline docs chưa đủ
    (§1, §11).

### P3 — polish

18. z-index/px/duration literal; skeleton inline styles — §6.2.
19. `fmtUsd` không `Intl.NumberFormat`; `plural` 2-form; `.btn.icon`
    40px vs touch target — §9.2/§7.
20. Password manager không hỗ trợ được key input (không `<form>`);
    `aria-controls` thiếu trên menu button — §8.2.
