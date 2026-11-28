# Embedded layout — scroll owner, host chrome offset & full width

Bản sửa layout nhúng của Provider Hub trong CPAMC (v0.8.0, 2026-11-28):
loại bỏ overlap giữa header plugin và nội dung khi cuộn, và mở rộng page
container theo đúng vùng host cấp.

## 1. Triệu chứng

- Khi cuộn trong tab `Sử dụng token`, nội dung (stat cards, chart) vẽ
  xuyên lên vùng phía trên Provider Hub header; header sticky trôi lệch
  khỏi vị trí mong muốn.
- `.page` giới hạn `max-width: 1280px` → khoảng trống lớn hai bên trên
  màn hình rộng, header và content không cùng lề.

## 2. Root cause

1. **Document là scroll owner**: `body { padding-top: var(--chrome-top) }`
   chỉ chừa một dải trong document space. Khi document scroll, vùng
   viewport 0–`chrome-top` không được bảo vệ — `.top` sticky ở
   `top: chrome-top` nên content nằm phía trên header (đo:
   `elementFromPoint(w/2, 40)` trả `.ug-card` tại scrollY=700 trong
   shell; trên CPAMC thật `documentElement.scrollTop=500` trong khi
   `.page` scrollTop=0).
2. **Width restriction**: `.page { max-width:1280px; margin:0 auto }`.
3. **Bug phụ**: `.tswitch input { position:absolute }` không có `inset`
   → input giữ static position trong initial containing block, kéo
   `documentElement.scrollHeight` vượt viewport → "fake document scroll"
   ở tab Routing.

## 3. Kiến trúc sau sửa

```
Viewport (iframe)
┌─────────────────────────────────────┐ ← y=0: band chỉ có nền body
│  body padding-top = --chrome-top    │   (CPAMC header đè lên vùng này)
├─────────────────────────────────────┤ ← y=chrome-top
│ .shell  height:100%  flex column    │
│ ┌─────────────────────────────────┐ │
│ │ .top  static, flex:none         │ │ header chiếm layout space thật
│ ├─────────────────────────────────┤ │
│ │ .page flex:1  overflow-y:auto   │ │ ← scroll owner DUY NHẤT
│ │   nội dung 3 tab                │ │   (bị clip tại container)
│ └─────────────────────────────────┘ │
└─────────────────────────────────────┘
```

- `html`, `body` `overflow:hidden` → document không bao giờ scroll; band
  `0..chrome-top` không thể chứa nội dung bất kể scroll position.
- `.top` không còn sticky/z-index — normal flow, chiếm space thật.
- `.page`: `width:100%; max-width:none; min-width:0; margin:0`,
  padding `var(--sp-6)`, `overflow-y:auto`, `overscroll-behavior:contain`,
  scrollbar thin theo token. Áp dụng chung cho cả 3 tab.
- `initChromeOffset()` đo **covered band** =
  `header.getBoundingClientRect().bottom − frameElement.getBoundingClientRect().top`
  (đúng cho mọi geometry: host đặt iframe sau header, dưới header, hoặc
  partial overlap), cộng thêm `ResizeObserver` trên header host và
  `scroll`/`resize` listener trên parent window — offset luôn đúng khi
  host đổi kích thước (responsive header 55–80px trên CPAMC thật).
- `.tswitch` thêm `position:relative`, input `inset:0;margin:0` → input
  neo trong switch, root scrollHeight sạch.

## 4. File đã sửa

- `internal/management/assets/app.css` — base overflow, `.shell`,
  `.top`, `.page` (+ scrollbar của `.page`), `.tswitch`/`input`.
- `internal/management/assets/app.js` — `initChromeOffset()`, listeners
  trong `initHeader` (ResizeObserver + parent scroll/resize).
- `poc/tests/ui_layout_shell.mjs` — regression harness (synthetic
  framed shell, 412 checks).

Không sửa `index.html`, không đổi selector nào mà composed tests dựa
vào; không đụng backend.

## 5. Verify

### Synthetic shell (PoC 18317, framed giả lập CPAMC)

`node poc/tests/ui_layout_shell.mjs` → **412 PASS / 0 FAIL**

6 viewports (1920×1080 → 390×844) × framed + standalone: page width ==
container, không horizontal overflow, scroll owner duy nhất là `.page`,
band `0..chrome-top` luôn sạch khi scroll top/mid/bottom ở cả 3 tab,
usage có data + empty, drawer/menu/toast, light+dark.

### CPAMC thật (Docker `cli-proxy-api` :8317)

`/management.html#/plugin-pages/provider-hub/0` → **60 PASS / 0 FAIL**

- `chrome-top` đo thật: 57–80px theo viewport/sidebar-state (responsive).
- `.page` width == iframe width mọi viewport (390→1920, kể cả sidebar
  collapsed: 1224→1380 tại 1440).
- Không horizontal overflow; document không scroll; content không lọt
  band 0..chrome-top khi cuộn giữa/cuối tab Usage.
- Sidebar collapse/expand + window resize: layout reflow đúng.
- Theme: host `data-theme` → plugin sync (dark/light), vì click test
  chưa toggle được chủ host nên đã đổi attribute trực tiếp.
- Drawer/modal/menu/toast: detail drawer + add-provider drawer mở đè
  đúng; `...` menu fixed trong viewport; export CSV download đúng file
  + toast; không console/page error.

Screenshot (môi trường verify, không nằm trong repo):

- Before: `/tmp/opencode/cpamc-audit/cpamc-before-usage-scrolled.png` —
  stat cards nằm **phía trên** Provider Hub header, `.top` sticky y=80,
  `documentElement.scrollTop=500`.
- After: `/tmp/opencode/cpamc-audit/cpamc-after-usage-scrolled.png`,
  `/tmp/opencode/cpamc-audit/cpamc-1440x900-usage-mid.png`,
  `cpamc-{viewport}x{h}.png`, `cpamc-1440-collapsed.png`,
  `cpamc-drawer2.png`, `cpamc-menu.png`, `cpamc-export.png`.

## 6. Giới hạn từ CPAMC host

- Host kiểm soát width của iframe (sidebar + header mở/đóng) — plugin
  fill đúng vùng được cấp; **không** dùng `100vw` hay `overflow` vào
  sidebar.
- Host header height responsive (≈55–80px); đo live, không hardcode.
- Plugin chỉ hoạt động trong vùng content mà host phân bổ; với CPAMC
  mobile off-canvas sidebar, iframe nhận full width — đã verify 390px.
