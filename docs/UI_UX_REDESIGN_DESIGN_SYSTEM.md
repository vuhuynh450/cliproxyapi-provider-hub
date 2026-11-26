# CPAMC Design System — Nghiên cứu từ source code

> Phase 1 của UI/UX Redesign. Mọi giá trị trong tài liệu này được **trích từ
> source code** của Cli-Proxy-API-Management-Center (CPAMC), không phỏng đoán
> từ screenshot. Mục nào không verify được được đánh dấu `UNVERIFIED`.

## 0. Meta — version đã research

| Mục | Giá trị |
|---|---|
| Repo | `github.com/router-for-me/Cli-Proxy-API-Management-Center` |
| Tag research | **v1.29.2** = commit `3866a168` (2026-11-24, = main HEAD lúc clone) |
| Clone | `/tmp/opencode/research/cpamc` (shallow) |
| Host SDK | `/tmp/opencode/research/sdk/CLIProxyAPI-v8.1.4` (v8.1.4) |
| License | **MIT** — `LICENSE` line 1: "MIT License, (c) 2026 Router-For.ME" |

**Cách host pin version**: không pin. `internal/managementasset/updater.go:31-32`
— host gọi `api.github.com/.../releases/latest`, tải asset `management.html`,
fallback `https://cpamc.router-for.me/`; kiểm tra mỗi 3h (`updateCheckInterval`).
Tức production v8.1.4 luôn chạy **release mới nhất** của CPAMC — hôm nay là
v1.29.2, research đúng version này.

> ⚠️ Lưu ý lớn: CPAMC hiện tại đã là **React SPA** (rewrite), không còn là
> vanilla JS như bản cũ mà Provider Hub tham khảo ban đầu. Xem §1.

## 1. Repo structure & build stack

| Tầng | Công nghệ | Nguồn |
|---|---|---|
| UI | React 19 + react-router-dom 7 (hash router), zustand 5 (state + `persist`), i18next, motion | `package.json` |
| Style | **SCSS**: `src/styles/*.scss` global + `*.module.scss` per-component (CSS Modules, scoped name `[name]__[local]___[hash]`) | `vite.config.ts` `css.modules` |
| Build | Vite 8 + `vite-plugin-singlefile` → **một file `management.html` duy nhất** (inline JS/CSS) — giống hệt cơ chế `go:embed` của Provider Hub | `vite.config.ts` |
| Markup entry | `index.html` (~30 dòng, chỉ chứa `<div id="root">`) | `index.html` |
| Editor | CodeMirror 6 (`@uiw/react-codemirror`) cho YAML/config editor | `package.json` |

`package.json` khai báo `bun@1.4.3` làm package manager; `npm test`/`bun test`
chạy unit tests trong `tests/`.

### Layout file style

```
src/styles/
  variables.scss    53 dòng — SCSS vars: màu cơ sở, spacing, radius, shadow,
                    transition, breakpoint, z-index, font stacks
  themes.scss      253 dòng — CSS custom properties cho 3 themes (:root /
                    [data-theme='white'] / [data-theme='dark'])
  components.scss  576 dòng — class conventions toàn cục: .btn, .input, .card,
                    .modal, .empty-state, .item-row, .status-badge…
  layout.scss     1058 dòng — app-shell, sidebar, header, content, responsive
  global.scss       47 dòng — body, scrollbar, modal scroll-lock
  mixins.scss       53 dòng — @mixin mobile/tablet/text-ellipsis/button-reset
  reset.scss        32 dòng — CSS reset tối thiểu
```

Ngoài ra mỗi feature có `*.module.scss` riêng (106 file SCSS, ~25.8k dòng tổng).

## 2. Design tokens (CSS custom properties)

Nguồn: `src/styles/themes.scss`. Ba theme: **light** (`:root`, mặc định, "极简暖灰"
warm-neutral), **white** (`[data-theme='white']`, nền trắng tinh), **dark**
(`[data-theme='dark']`, nền `#191919`-ish).

### 2.1 Light (`:root`, themes.scss:6-93)

| Token | Giá trị | Vai trò |
|---|---|---|
| `--bg-secondary` | `#faf9f5` | nền page (paper feel) |
| `--bg-primary` | `#f0eee8` | nền card/container |
| `--bg-tertiary` | `#e9e6df` | hover/nền phụ |
| `--bg-hover` | `var(--bg-tertiary)` | |
| `--bg-quinary` | `#f6f4ee` | |
| `--bg-error-light` | `rgba(198,87,70,.1)` | |
| `--floating-surface` | `#fffdf9` | nền floating (toast/tooltip/popover) |
| `--floating-shadow` | `0 12px 26px rgba(0,0,0,.14)` | |
| `--text-primary` | `#2d2a26` | |
| `--text-secondary` | `#6d6760` | |
| `--text-tertiary` | `#a29c95` | |
| `--text-quaternary` | `#c0bab3` | |
| `--text-muted` | `var(--text-tertiary)` | |
| `--border-color` | `#e3e1db` | border/divider chính |
| `--border-secondary` | `var(--border-color)` | |
| `--border-primary` | `#d5d2cb` | border đậm hơn |
| `--border-hover` | `#cecac4` | |
| `--primary-color` | `#8b8680` | action color (xám ấm, cố tình trầm) |
| `--primary-hover` | `#7f7a74` | |
| `--primary-active` | `#726d67` | |
| `--primary-contrast` | `#ffffff` | |
| `--success-color` | `#10b981` | |
| `--quota-medium-color` | `#e0aa14` | quota warning vàng |
| `--warning-color` | `#c65746` | ⚠️ warning == error trong CPAMC |
| `--error-color` | `#c65746` | đỏ gạch ấm, không phải đỏ chuẩn |
| `--danger-color` | `var(--error-color)` | |
| `--info-color` | `var(--primary-color)` | info = primary |
| `--warning-bg/-border/-text` | `rgba(198,87,70,.12)` / `.35` / `var(--warning-color)` | |
| `--success-badge-bg/-text/-border` | `#d1fae5` / `#065f46` / `#6ee7b7` | |
| `--failure-badge-bg/-text/-border` | `rgba(198,87,70,.14)` / `#8a3a30` / `.35` | |
| `--count-badge-bg/-text` | `rgba(139,134,128,.18)` / `var(--primary-active)` | |
| `--shadow` | `0 1px 2px 0 rgb(0 0 0/.08)` | |
| `--shadow-lg` | `0 10px 18px -3px rgb(0 0 0/.1)` | |
| `--radius-md` | `8px` | |
| `--amber-color` / `--amber-text` | `#d97706` / `#92400e` | warning mềm (được dùng, không phải error) |
| `--amber-10` / `--amber-30` | `color-mix(--amber-color 10/30%)` | |
| `--destructive-color` | `var(--error-color)` | + `--destructive-10/-30` (10/30%) |
| `--primary-8/-10/-30` | `color-mix(--primary-color 8/10/30%)` | tint phụ |
| `--muted-bg` / `--muted-foreground` | `var(--bg-tertiary)` / `var(--text-secondary)` | |
| `--accent-bg` | `var(--bg-tertiary)` | |
| `--glass-*` | blur 12px + `color-mix(bg 82% transparent)` | glassmorphism cho popover/header |
| `--viz-success` / `--viz-failure` | `#10b981` / `#c65746` | chart colors: **xanh chỉ dành cho "live traffic"** |
| `--ease-out-strong` | `cubic-bezier(.23,1,.32,1)` | |
| `--dur-press` / `--dur-hover` | `160ms` / `200ms` | quy tắc: UI ≤ 300ms |

### 2.2 White (`[data-theme='white']`, themes.scss:96-163)

Giống light nhưng `--bg-*` chuyển sang `#ffffff`/`#f6f6f6`, border `#e5e5e5`/`#d9d9d9`/`#cccccc`, `--floating-surface: #fff`. Không có `--viz-*` riêng (kế thừa `:root`).

### 2.3 Dark (`[data-theme='dark']`, themes.scss:166-241)

| Token | Giá trị |
|---|---|
| `--bg-secondary` | `#151412` |
| `--bg-primary` | `#1d1b18` |
| `--bg-tertiary` | `#262320` |
| `--bg-hover` | `#2e2a26` |
| `--bg-quinary` | `#191714` |
| `--floating-surface` | `#2a2723` |
| `--text-primary/-secondary/-tertiary/-quaternary` | `#f6f4f1` / `#c9c3bb` / `#9c958d` / `#6f6962` |
| `--border-color/-primary/-hover` | `#3a3530` / `#4a453f` / `#5a544d` |
| `--primary-color` | `#8b8680` (giữ nguyên), hover `#9a948e`, active `#a6a099` |
| `--quota-medium-color` | `#ffd862` |
| `--warning-bg/-border/-text` | `rgba(198,87,70,.22)` / `.45` / `#f1b0a6` |
| `--success-badge-*` | `rgba(6,78,59,.3)` / `#6ee7b7` / `#059669` |
| `--failure-badge-*` | `rgba(198,87,70,.24)` / `#f1b0a6` / `.5` |
| `--shadow` | `0 1px 3px 0 rgb(0 0 0/.3)` |
| `--amber-color/-text` | `#f59e0b` / `#fcd34d` |
| `--viz-success/-failure` | `#0fae78` / `#cf4b3a` (giảm sáng cho contrast+colorblind) |

### 2.4 Quy tắc "glass" tự tắt (themes.scss:243-252)

`@media (max-width:768px), (prefers-reduced-motion: reduce), (prefers-reduced-transparency: reduce)` → tắt backdrop-filter, glass về solid.

## 3. Typography

Nguồn: `variables.scss:47-53` + dùng thực tế trong các module.

| Token | Giá trị |
|---|---|
| `$font-family` | `-apple-system, BlinkMacSystemFont, 'Segoe UI', 'Roboto', 'Oxygen', 'Ubuntu', 'Cantarell', 'Fira Sans', 'Droid Sans', 'Helvetica Neue', sans-serif` |
| `$font-mono` | `ui-monospace, 'SF Mono', 'Cascadia Mono', 'JetBrains Mono', 'Fira Code', Menlo, Consolas, 'Liberation Mono', monospace` |
| `body` base | `line-height: 1.5`, `-webkit-font-smoothing: antialiased` (`reset.scss`) |
| Letter-spacing title | `-0.025em` (pageTitle), `-0.035em` (hero), `-0.02em` (stat) |

### Size scale thực tế (phổ biến nhất, theo thống kê 106 file SCSS)

| Vai trò | font-size | weight | ví dụ |
|---|---|---|---|
| Page title (h1 trong content) | **28px** | 700 | `SystemPage.module.scss:5`, `LogsPage.module.scss:23` |
| Hero/metric lớn | `clamp(44px,6.2vw,80px)` / `clamp(42px,5.6vw,62px)` | 700/600 | dashboard |
| Stat value | `clamp(22px,2.6vw,30px)` / `clamp` tương tự | 600-650 | dashboard |
| Card title / section | **18px** | 700/650 | `.card-header .title` (`components.scss:164`), Sheet `.title` 18px/600 |
| Label nhóm (eyebrow) | 10-11px uppercase | 700, ls `.08em-.14em` | `.nav-group-label` 10px/`0.08em`; Sheet `.eyebrow` 11px/`0.05em` |
| Body/label mặc định | **13px** (126 lần), **12px** (132), **12.5px** (65) | 500-600 | |
| Input text | 14px (`form-group`, `sharedForm`) / 13px (Select trigger) | 500 | |
| Meta/hint | 13px (`components.scss:119`), 12px, 11.5px | | |
| Button | mặc định kế thừa `font: inherit`, weight **600**, `.btn-sm` 14px | | |
| Nhỏ nhất | 9-10.5px (nav badge collapsed, 9px) | 700 | |

## 4. Spacing / radius / shadow / duration / z-index

Nguồn: `variables.scss:15-44` + dùng thực tế.

| Nhóm | Giá trị |
|---|---|
| Spacing | `4 / 8 / 16 / 24 / 32 / 48` (xs/sm/md/lg/xl/2xl). Riêng component dùng nhiều giá trị rời: 6, 10, 12, 14, 20px. |
| Radius | `4 / 8 / 12 / 9999` (sm/md/lg/full). `.btn`/`input`/`item-row` 8; `.card`/`modal`/`.empty-state`/notification 12; badge/pill/checkbox-track `radius-full`; nav-item 9px, sub-item 8px, `.sidebar-toggle-floating` 14px, `header-actions` 16px |
| Shadow | SCSS: `sm: 0 1px 2px .05`; `md: 0 4px 6px -1px .1`; `lg: 0 10px 15px -3px .1`. CSS: `--shadow` (1px 2px .08) + `--shadow-lg` (10px 18px -3px .1) + `--floating-shadow` (12px 26px .14) |
| Duration | `150ms` (fast: hover/border), `300ms` (normal: sidebar/width), `160ms` (--dur-press), `200ms` (--dur-hover); modal 300-350ms; sheet 280-320ms; `body` bg transition 300ms |
| Z-index | `dropdown:1000` (sidebar `-1`, top-blur `-2`, header `+1`, popover `+2`); `modal/sheet overlay:2000`; select dropdown `2010` (`selectPosition.ts:6`); tooltip `2020` (`$z-modal+20`); `notification:3000` |

## 5. Component conventions

### 5.1 Button — `.btn` (`components.scss:4-85`, `Button.tsx`)

```scss
.btn { inline-flex; gap 8px; border 1px transparent; radius 8px;
       padding: 10px 14px; font-weight:600; transition all 150ms;
       background: --bg-secondary; color: --text-primary; }
```

| Variant | Lớp | Hành vi |
|---|---|---|
| Primary | `.btn-primary` | bg `--primary-color`, chữ `--primary-contrast` (#fff) |
| Secondary | `.btn-secondary` | bg `--bg-tertiary` + border `--border-color` |
| Ghost | `.btn-ghost` | transparent, hover → `--bg-tertiary` |
| Danger | `.btn-danger` | bg `--error-color` hardcoded `#c65746`, hover `lightness -5%` |
| Full | `.btn-full` | `width:100%` |
| Size sm | `.btn-sm` | `padding:8px 10px; font-size:14px` |
| Disabled | `:disabled` | `opacity:.6` |

**Không có** `.btn-outline` — "outline" thực chất là `.btn-secondary`.
Icon-only button = `.btn` + width/height bằng `--floating-control-size` (38px,
`layout.scss:174-201`), icon 20px mặc định (`IconProps size=20`).

### 5.2 Input / textarea — `.input` (`components.scss:87-104`)

```scss
.input, textarea { width:100%; border:1px --border-color; radius:8px;
  padding:10px 12px; bg:--bg-secondary; }
:focus { outline:none; border-color:--primary-color;
         box-shadow:0 0 0 3px rgba(#8b8680,.18); }   // focus ring
```

- `Input.tsx` wrap trong `.form-group` (col gap 4px, `label` weight 600,
  `.hint` 13px `--text-secondary`).
- `hint` render `.hint` hoặc `.visually-hidden-focusable` khi có label (đưa vào
  `InfoTip` sau label — pattern "hint dưới tooltip").
- `error` render `.error-box` (`components.scss:560`): bg `rgba(error,.1)`,
  border `rgba(error,.4)`, radius 8px.
- `[aria-invalid='true']`: border `--danger-color` 55% (ví dụ
  `sharedForm.module.scss:126`), một số chỗ vẽ ring đỏ.

### 5.3 Select (`Select.module.scss`, `Select.tsx`)

- `.trigger`: h 40px, radius 8px, bg `--bg-primary`, shadow `--shadow`,
  `font-size:13px`, caret `.triggerIcon` rotate 180° khi expanded.
- `.triggerSm`: h 28px, font 12px.
- `.dropdown`: **`position:fixed`, z-index 2010** (JS định vị qua
  `selectPosition.ts`), bg `--bg-primary`, radius **12px**, shadow-lg,
  max-h 240px, option padding 8px 12px radius 8px.
- `.optionActive`: border `primary 50%`, bg `primary 10%`, weight 600.

### 5.4 ToggleSwitch (`ToggleSwitch.module.scss`)

Track `44×24px`, radius-full, bg `--border-color` → `--primary-color` khi
checked; thumb `18×18px` trắng, translateX(20px); transition 200ms
ease-out-strong; focus ring `2px --text-primary` outline trên track.

### 5.5 Card — `.card` (`components.scss:144-171`)

`bg --bg-primary; border 1px --border-color; radius 12px; shadow --shadow;
padding 24px`. `.card-header` flex space-between, `.title` 18px/700.
Component: `Card.tsx` (title + extra slot). Layout variants:
`CardLayoutSwitch.tsx` — radio group `even | stacked | compact` (list/grid
toggle) cho dashboard card.

### 5.6 Table — **KHÔNG TỒN TẠI**

CPAMC không dùng `<table>`. List = `.item-list` + `.item-row`
(`components.scss:518-558`): border 1px, radius 8px, padding 16px,
`.item-title` bold, `.item-subtitle` mono + `word-break: break-all`,
`.item-actions` gap 8px.

### 5.7 Modal (`.modal`, `Modal.tsx`, `components.scss:246-445`)

- Overlay `.modal-overlay`: `rgba(0,0,0,.35)`, z-index **2000**, padding 24px,
  fade-in 250ms / fade-out 350ms.
- `.modal`: bg `--bg-primary`, radius 12px, `transform-origin` gần nút close
  (`calc(100% - 28px) 28px`), **scale-in 300ms `cubic-bezier(.34,1.56,.64,1)`**
  (spring nhẹ), closing = collapse về nút close.
- Default width `520` (`Modal.tsx width=520`), max-height `90vh`.
- `.modal-close-floating`: 32×32 radius-full góc trên phải.
- `.modal-body` max-height `65vh`; `.modal-footer` top-border + flex-end.
- Mobile (`≤768px`): footer `column-reverse`, nút full-width.
- `ConfirmationModal` = Modal + Button ghost/primary|danger, qua
  `useNotificationStore.confirmation` (global confirm service).

### 5.8 Sheet (right drawer — `Sheet/Sheet.module.scss`)

- `.overlay`: `rgba(0,0,0,.45)` + `blur(2px)`, z-index **2000**, fade 280ms.
- `.content`: slide-in từ phải 320ms `cubic-bezier(.16,1,.3,1)`,
  border-left + `-8px 0 32px .16` + `--floating-shadow`.
- Kích thước: `.sizeMd` `min(640px,100vw)`, `.sizeLg` `min(720px,100vw)`,
  `.sizeXl` `min(960px,100vw)`; ≤640px → `100vw`.
- `.header` padding `20px 56px 20px 24px` + `.eyebrow` 11px uppercase;
  `.body` padding 24; `.footer` sticky-bottom, padding `16px 24px`, top-border.

### 5.9 Dropdown menu / popover

- Language/theme menu trong `main-header`: `.language-menu-popover` /
  `.theme-menu-popover` (`layout.scss:216-282`) — absolute, top `+12px`,
  border 74% transparent, bg `88%` + glass blur 16px, shadow `0 20px 48px .22`.
- `.theme-card`: 72×52 preview mini của từng theme (header/sidebar/content
  vẽ màu thật) — picker trực quan.

### 5.10 Toast/notification (`NotificationContainer.module.scss`)

- Container: **fixed top-center** (`inset-inline:0; margin-inline:auto`),
  `top: max(1rem, safe-area)`, z-index **3000**, stack gap 8px.
- `.notification`: `--floating-surface`, radius 12px, shadow-lg + shadow,
  `max-width: min(26rem,100%)`, icon tròn 28px tint theo variant
  (`success`/`warning`/`error`/`info` → dùng badge tokens), `@starting-style`
  fade+scale, exit `translateY(-6px) scale(.98)` 160ms.
- Đây là **notification center**, không phải toast góc dưới — position top-center.

### 5.11 Badge / status dot

- `.status-badge` (`components.scss:173`): radius-full, `4px 10px`, 13px,
  variant `success|warning|error|muted` theo `--*-badge-*` tokens.
- `.pill` (`components.scss:211`): `4px 10px`, radius-full, 12px.
- `.nav-badge` (`layout.scss:648-663`): min-w 18px h 18px, 10.5px/700.
- Status dot convention (`ProviderTile.module.scss:125-160`):
  `.statusDot` 6×6 radius-full `currentColor`; trạng thái gán trên cha
  `[data-status='waiting'|'success'|'error']` → màu từ `--viz-*`;
  `waiting` có `oauth-dot-breathe 1.6s` (opacity pulse).

### 5.12 Skeleton (`Skeleton/Skeleton.module.scss`)

Linear-gradient `--bg-tertiary → --bg-hover`, `background-size 200%`,
`shimmer 1.5s ease-in-out infinite`; `prefers-reduced-motion` → static.

### 5.13 Pagination (`QuotaPage.module.scss:207-219`)

`.pagination` flex center gap 14px; `.pageInfo` mono 12px tabular-nums
`--text-tertiary`. (Chỉ có ở quota; không phải convention toàn cục.)

### 5.14 Tooltip (`Tooltip/Tooltip.module.scss` + `.nav-tooltip`)

- `.tooltip`: portal+fixed, z-index **2020**, `max-width:min(280px,100vw-16px)`,
  padding `7px 10px`, radius 8px, **light: bg `--text-primary` / chữ
  `--bg-secondary`** (đảo màu), dark: `--floating-surface`/`--text-primary`,
  shadow `--floating-shadow`, 12px/500, `code` inline mono + `currentColor 14%`.
- `.nav-tooltip` (collapsed sidebar): nền cứng `#24211c` chữ `#f6f4f1`,
  `max-width:min(320px,…)`, fade-in 150ms.
- InfoTip: icon `?` nhỏ cạnh label mở tooltip chứa hint (`Input.tsx`).

### 5.15 Tabs / TabBar

Không có component `Tabs` chung; mỗi page tự viết. Convention phổ biến
(`LogsPage.module.scss:25-42`): `.tabBar` inline-flex gap 4 padding 3
radius 10 bg `--bg-tertiary`; `.tabItem` button-reset padding `8px 14px`
radius 7 color `--text-secondary` 13px/500; `.tabActive` bg `--bg-primary`
`--text-primary` (+ shadow nhẹ). Variant khác: `configTabsAccessibility.test`
cho thấy config dùng tab bar riêng.

### 5.16 Checkbox

`SelectionCheckbox.module.scss` — custom checkbox (không phải native),
kèm `.check` pattern cho checkbox-as-switch (`sharedForm` ghi chú
"复选框以开关形态呈现").

## 6. Layout

Nguồn: `layout.scss`, `MainLayout.tsx`.

| Phần | Giá trị |
|---|---|
| App shell | `.app-shell`: flex-col, `min-height/height:100vh`, `overflow:hidden`, bg `--bg-secondary` |
| Header | `.main-header`: **fixed top, full-width, `height:80px`** (--header-height; mobile 74), `pointer-events:none` — chỉ là khung nổi chứa floating controls; `z-index:1001` |
| Top blur | `.top-gradient-blur`: fixed, `height:141px`, gradient `--bg-secondary` mờ dần + glass blur 22px + mask fade — lớp ambient phía trên content |
| Sidebar | `.sidebar`: `width:216px` (--sidebar-panel-width), collapsed `60px` (--sidebar-collapsed-width), `height:100vh`, `padding:14px 10px`, bg `--bg-primary`, border-right `border-color 78%`; item `.nav-item` padding `6px 10px` radius 9px 13px/600, icon 18px + svg 16px; active = `text-primary 10%` bg + border `--border-hover 70%` |
| Content | `.main-content`: `padding: 70px clamp(20px,3vw,48px) 40px`, gap 24px; **không có max-width toàn cục** — mỗi page tự giới hạn (dashboard `.page` `max-width:1120px`) |
| Plugin resource | `.app-shell.plugin-resource-shell`: ẩn `.top-gradient-blur`; `.main-content-plugin-resource`: `padding:0`, `overflow:hidden` — **iframe plugin chiếm toàn bộ vùng content, không padding, không scroll** |
| Floating control | `--floating-control-size:38px` (mobile 36) — icon button tròn trong `.header-actions` (glass pill góc phải, top `--shell-gutter:24px`) |
| Sidebar toggle | `.sidebar-toggle-floating`: 24×52px pill bám mép sidebar (`left:sidebar-width - 12px`, `top:50%`) |

### Breakpoints thực tế

| Query | File/số lần |
|---|---|
| `max-width:768px` (`$breakpoint-mobile`) | chính: `layout.scss:830`, `mixins mobile`, `themes.scss:243` |
| `1024px` (`$breakpoint-tablet`) | khai báo, ít dùng trực tiếp |
| `max-width:900px` | 9 chỗ feature |
| `max-width:760/720/640/560/520/480/460px` | tùy feature (Sheet: 640) |
| `prefers-reduced-motion` | 79 lần |
| `(hover:hover) and (pointer:fine)` | 97 lần — gating hover cho desktop |

Mobile `≤768px`: sidebar → fixed `translateX(-100% -24px)` + `.open`, backdrop
`rgb(8 8 8/.46)` + blur(4px); `.mobile-sidebar-actions` hiện; `--sidebar-panel-width`
→ `min(280px, 100vw - 24px)`.

## 7. Theme mechanism — phần critical

### 7.1 Cách CPAMC set theme

`src/stores/useThemeStore.ts` (zustand + persist):

```ts
type Theme = 'light' | 'white' | 'dark' | 'auto'        // types/common.ts:5
type ResolvedTheme = 'light' | 'dark'
type AppliedTheme = 'light' | 'white' | 'dark'

resolveTheme('auto') → getSystemTheme() (prefers-color-scheme)
                     → 'dark' ? 'dark' : 'white'        // auto → dark | white
applyTheme(resolved):
  'dark'  → documentElement.setAttribute('data-theme','dark')
  'white' → setAttribute('data-theme','white')
  'light' → removeAttribute('data-theme')                // light = :root mặc định
```

- Storage: zustand `persist` key **`cli-proxy-theme`**
  (`utils/constants.ts:33`) → localStorage value là JSON
  `{"state":{"theme":"auto","resolvedTheme":"light"},"version":0}`.
- Persisted theme là **lựa chọn của user** (`'auto'|'white'|'light'|'dark'`),
  không phải resolved — resolved luôn tính lại qua `prefers-color-scheme`.
- `initializeTheme()` (gọi ở `App.tsx:useEffect`): apply ngay + lắng nghe
  `matchMedia('(prefers-color-scheme: dark)')` `change` — chỉ re-resolve
  khi `theme === 'auto'`.
- UI switch: `.theme-menu` popover trong header (`MainLayout.tsx:1086-1160`),
  4 thẻ `.theme-card` (auto/light/white/dark) với preview mini.
- **Không có inline pre-CSS script** trong `index.html` → resolved theme chỉ
  áp sau khi React hydrate; `data-theme` được set trên `<html>`.

### 7.2 Language

Cùng pattern: persist key **`cli-proxy-language`**, type
`Language = 'zh-CN'|'zh-TW'|'en'|'ru'|'vi'|'ko'|'tr'` — đã có tiếng Việt.

### 7.3 Plugin resource (iframe) kế thừa theme thế nào

`PluginResourcePage.tsx`:

```tsx
<iframe src={resolvePluginAssetURL(menu.path, apiBase)}
        referrerPolicy="no-referrer"
        allow="clipboard-read; clipboard-write" />
```

`resolvePluginAssetURL` (`pluginResources.ts:26-33`): path bắt đầu `/` →
`${apiBase}${path}`. Vì `management.html` được host serve tại **cùng origin**
(`/management.html` trên host CLIProxyAPI, `server_routes.go:58`), plugin iframe
= **same-origin** với CPAMC trong mọi deployment chuẩn.

**CPAMC KHÔNG truyền theme chủ động cho iframe**: không query param, không
postMessage, không copy attribute. Plugin phải **tự đọc**:

- `window.parent.document.documentElement.getAttribute('data-theme')`
  (same-origin → đọc được) — đây là **resolved theme** (`dark|white|light`).
- Hoặc đọc `localStorage['cli-proxy-theme']` (same-origin → cùng store) rồi
  parse JSON zustand (`state.theme`) và tự resolve `auto` qua
  `matchMedia('(prefers-color-scheme: dark)')`.
- Live-sync: `MutationObserver` trên `parent.document.documentElement`
  attribute `data-theme` (CPAMC set/remove attribute mỗi lần đổi theme).

**Route plugin**: host đăng ký GET route `Menu != ''` → resource **public**
`/v0/resource/plugins/<id>/<path>` (`internal/pluginhost/management.go:20,161-198`
— `resourceRouteFromManagementRoute`; `internal/pluginhost/snapshot.go:133-147`
— danh sách menu). Nhánh `pluginResourceNoRoute`
(`internal/api/server_management.go:292-307`) **không** chạy
`s.mgmt.Middleware()` → iframe không cần API key. Provider Hub đăng ký
`GET /v0/resource/plugins/provider-hub/ui`
(`internal/management/management.go:395`).

**Hiện trạng Provider Hub đã đúng hướng** (`index.html:6-62`): đọc
`sessionStorage['provider-hub-theme']` (manual override) → parent `data-theme`
→ `prefers-color-scheme`; `MutationObserver` sync live; xử lý `'white'` như
light. ✅ Cơ chế này hợp với CPAMC — chỉ cần giữ. (Điểm lệch duy nhất: CPAMC
`auto`-light resolve ra **white**, trong khi Provider Hub chỉ có 2 theme;
fallback `prefers-color-scheme` của iframe tự xử lý được điều này.)

**Chrome offset**: header `.main-header` của CPAMC fixed `height:80px` phủ lên
vùng iframe. Plugin phải đo `parent.document.querySelector('header.main-header')`
height và đẩy top-anchored UI xuống — Provider Hub đã làm qua
`initChromeOffset()` + `--chrome-top` (`app.js:943-957`).

## 8. Icon system

`src/components/ui/icons.tsx` (59 export `Icon*`):

- **Inline SVG, bộ Lucide** (ISC), embed paths thủ công — comment dòng 3-4:
  "to keep the WebUI single-file/offline friendly".
- `viewBox 0 0 24 24`, `fill:none`, `stroke:currentColor`, `strokeWidth:2`,
  `strokeLinecap/Linejoin:round`, `aria-hidden`, `focusable:false`.
- `IconProps.size` mặc định **20**; các chỗ dùng phổ biến 16-20px (nav 16,
  button 20, empty-icon 20, logo 22). Provider-hub brand icons ngoài
  `assets/icons/` (SVG provider logos, `-dark` variants cho dark theme).

## 9. UX patterns

| Pattern | Cách CPAMC làm | Nguồn |
|---|---|---|
| Empty state | `.empty-state`: dashed border + icon 42px vòng tròn + `.empty-title` bold + `.empty-desc` + action button | `components.scss:458`, `EmptyState.tsx` |
| Loading | `.loading-spinner` 16px border-3 `currentColor`, `spin .8s`; page-level `Skeleton` shimmer; login có `DotMatrixHero` animation riêng | `components.scss:220-244` |
| Error | `.error-box` (bg error 10% + border 40%); notification `error`; field `aria-invalid` | `components.scss:560` |
| Confirm | `ConfirmationModal` global qua `useNotificationStore.confirmation` — `showConfirmation({title,message,onConfirm,variant})` | `ConfirmationModal.tsx` |
| Form validation | `aria-invalid` trên input → border danger 55%; `.error-box` dưới field; hint gấp vào `InfoTip` khi có label | `Input.tsx`, `sharedForm.module.scss:126` |
| Sticky footer | Sheet `.footer` (border-top + padding), không sticky CSS — Sheet layout flex col + `flex-shrink:0` | `Sheet.module.scss:121` |
| List/grid toggle | `CardLayoutSwitch` radio group icon-only: `even / stacked / compact`, keyboard arrow nav | `CardLayoutSwitch.tsx` |
| Scroll lock | `html.modal-open/body.modal-open { overflow:hidden }` khi modal/sheet mở (`scrollLock.ts`) | `global.scss:17-23` |
| Refresh toàn trang | Nút refresh trong `.header-actions` → `useHeaderRefresh` hook + event `plugin-resources-refresh` | `pluginResources.ts:5-8` |
| Focus visible | `outline:none` + `box-shadow: 0 0 0 2-3px rgba(primary,.18-.26)` hoặc `outline:2px --text-primary` | nhiều file |
| Tooltip | hover `.tooltip` portal; `InfoTip` cho hint; `.nav-tooltip` cho collapsed rail | §5.14 |
| Page transition | `PageTransition` layer animation giữa các route | `PageTransition.scss` |
| Arrival animation | `.app-shell--arriving` sau login: sidebar fade+slide 560ms, header chrome 460ms | `layout.scss:1012-1057` |

## 10. CPAMC vs Provider Hub — điểm khác biệt cần chú ý

Bảng đối chiếu để **tránh copy mù quáng**:

| # | CPAMC (thực tế) | Provider Hub hiện tại | Gợi ý |
|---|---|---|---|
| 1 | React 19 + SCSS modules + zustand | Vanilla JS single-file + plain CSS (998 dòng) | Giữ vanilla; chỉ mượn **tokens + conventions**, không mượn code React |
| 2 | 3 theme: light/white/dark + `auto` | 2 theme: light/dark + override `provider-hub-theme` | Thêm `[data-theme='white']` set hoặc chấp nhận white→light; quyết định ở Phase 10 |
| 3 | Không có `<table>` — toàn `.item-row`/card | Tương tự (cards + grid) | Không cần đổi |
| 4 | Header = floating pill + top-gradient-blur, không thanh title | `.top` là bar brand + actions rõ ràng | Cân nhắc giảm chiều cao chrome riêng vì CPAMC đã có chrome ngoài |
| 5 | Sidebar riêng 216px + collapsed rail | Không có sidebar (page = iframe content) | KHÔNG thêm sidebar — iframe không có chỗ |
| 6 | `.main-content` padding `70px … 40px`, max-width do page tự đặt | `.page` max-width 1280px | Khi iframed: top padding phải = `--chrome-top` (đã có); cân nhắc max-width 1120 như dashboard CPAMC |
| 7 | `.btn` variants: primary/secondary/ghost/danger + sm/full | `primary/ghost/danger/icon/sm/link` + `primary-danger` | Ánh xạ `.btn.icon` → convention floating-control 38px |
| 8 | ToggleSwitch 44×24 custom | `.check` switch variant | Verify kích thước/track color |
| 9 | Notification top-center z-3000, radius 12, icon tròn | `.toast` góc… (kiểm tra) | Align vị trí + token `--floating-surface` |
| 10 | Sheet right 640/720/960 + slide 320ms | `.drawer` right 720 / add 520 | Sát convention — giữ, chuẩn hóa animation curve `cubic-bezier(.16,1,.3,1)` |
| 11 | Focus ring `rgba(#8b8680,.18) box-shadow 3px` | `--focus-ring: 0 0 0 3px #8b86804d` (~30%) | Nhất quán hóa về 18% |
| 12 | `--viz-*` cho chart, `--success-color` cho badge | dùng chung `--success-color` | Tách `--viz-*` nếu làm dashboard chart |
| 13 | `--warning-color` == `--error-color` (#c65746), warning mềm = amber | cùng mô hình (warning=error) + amber | Giữ nguyên |
| 14 | `line-height` base 1.5 | (giả định tương tự) | verify |
| 15 | Theme storage key `cli-proxy-theme` (zustand JSON) | đọc parent `data-theme` trực tiếp | Giữ approach hiện tại — an toàn hơn parse JSON |
| 16 | `managementV8Api` = Management API v8 | host v8.1.4 → `/v8/management` + `/v0/resource` | OK |

## 11. License & quy tắc sử dụng

- CPAMC = **MIT License** (`LICENSE`, (c) 2026 Router-For.ME): được copy
  thoải mái kèm copyright notice. Copy **design tokens/class conventions**
  (CSS custom properties, spacing, radius) là an toàn — đây là visual language,
  không phải code có đạo tạo.
- Icon Lucide (ISC) — embed path là OK.
- Nếu copy nguyên văn đoạn CSS có tính chất độc đáo (animation keyframes
  phức tạp), thêm comment credit `// Adapted from CPAMC (MIT)` trong `app.css`.
- **Không** bê nguyên CSS của CPAMC vào Provider Hub: stack khác nhau
  (React+SCSS modules vs vanilla+plain CSS), naming khác. Chỉ chuẩn hóa
  tokens + component proportions.

---

### Phụ lục A — file:line nhanh cho Phase 2

| Cần | Đọc |
|---|---|
| Toàn bộ tokens | `cpamc/src/styles/themes.scss` (toàn file) |
| SCSS scale | `cpamc/src/styles/variables.scss` |
| Button/Input/Card/Modal/Empty/Badge | `cpamc/src/styles/components.scss` |
| Shell layout | `cpamc/src/styles/layout.scss` |
| Theme store | `cpamc/src/stores/useThemeStore.ts` |
| Iframe plugin | `cpamc/src/features/plugins/PluginResourcePage.tsx` + `pluginResources.ts` |
| Host download/serve | `sdk/CLIProxyAPI-v8.1.4/internal/managementasset/updater.go`, `internal/api/server_routes.go:58`, `internal/api/server_management.go:292-307` |
| Plugin menu registration | `sdk/CLIProxyAPI-v8.1.4/internal/pluginhost/snapshot.go:133-147` |

### Phụ lục B — UNVERIFIED

- Hành vi CPAMC khi `apiBase` ≠ origin (deployment tách panel): `resolvePluginAssetURL`
  trả URL absolute khác origin → iframe cross-origin → không đọc được parent
  `data-theme` lẫn localStorage — Provider Hub fallback `prefers-color-scheme`
  đúng cho case này.
- `pageInfo` markup chi tiết của pagination (chỉ có SCSS, chưa đọc JSX).