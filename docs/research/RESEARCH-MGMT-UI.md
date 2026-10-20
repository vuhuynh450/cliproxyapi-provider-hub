# Khả thi Provider Manager UI nhúng CLIProxyAPI qua `management` capability

Phạm vi: plugin native `provider-hub` (`.so` c-shared, JSON-RPC theo ABI v1 / schema v6), CLIProxyAPI **v8.0.35** (`ae3ee3b`, checkout tại `/tmp/opencode/research/sdk/CLIProxyAPI`).

Chú thích mức độ chứng cứ:
- **[verified-src]** — đọc trực tiếp trong source v8.0.35, kèm `file:line`.
- **[verified-ext]** — đọc trong repo CPAMC (`router-for-me/Cli-Proxy-API-Management-Center`, nhánh `main`) hoặc plugin mẫu.
- **[inferred]** — suy ra từ code, chưa chạy thử.
- **[unverified]** — không tìm được bằng chứng.

---

## 1. `management` capability — schema JSON-RPC

### 1.1 Khai báo capability

`capabilities.management_api: true` trong kết quả `plugin.register`/`plugin.reconfigure` → host dựng `plugin.Capabilities.ManagementAPI = adapter` (`internal/pluginhost/rpc_client.go:166-168`, `rpc_schema.go:47`).

Host gọi RPC `management.register` mỗi lần dựng lại bảng route (`internal/pluginhost/rpc_client.go:619-634`), rồi `management.handle` cho mỗi request khớp route (`rpc_client.go:637-644`).

### 1.2 `management.register`

**Request** (host → plugin) — `ManagementRegistrationRequest` (`sdk/pluginapi/types.go:1419-1426`), marshal PascalCase vì không có json tag:

```json
{
  "Plugin": { "Name": "...", "Version": "...", "Author": "...", "GitHubRepository": "...", "Logo": "...", "ConfigFields": [...] },
  "BasePath": "/v0/management",
  "ResourceBasePath": "/v0/resource/plugins/<pluginID>"
}
```

(`internal/pluginhost/management.go:114-118` truyền `BasePath=/v0/management`, `ResourceBasePath=/v0/resource/plugins/<id>`; hằng tại `management.go:18-22`.)

**Response** (plugin → host, bên trong `result` của envelope `{"ok":true,"result":{...}}`) — `rpcManagementRegistrationResponse` (`internal/pluginhost/rpc_schema.go:131-134`):

```json
{
  "routes": [
    { "Method": "GET", "Path": "/plugins/provider-hub/status", "Description": "...", "Menu": "", "Handler": null }
  ],
  "resources": [
    { "Path": "/hub", "Menu": "Provider Hub", "Description": "..." }
  ]
}
```

- `routes[]` = `pluginapi.ManagementRoute` (`types.go:1437-1448`): `Method` (mặc định GET nếu rỗng), `Path` (exact path, không được chứa `:`, `*`, khoảng trắng — `management.go:121-155`), `Menu` + `Description` (legacy menu; xem 1.4), `Handler` — **không serialize**: host tự gán handler = RPC adapter (`rpc_client.go:624-634`). Plugin **không gửi** field `Handler` (marshal vào interface → lỗi decode phía host → toàn bộ registration fail).
- `resources[]` = `pluginapi.ResourceRoute` (`types.go:1451-1460`): `Path`, `Menu`, `Description`, `Handler` (bỏ qua).
- Chuỗi key trên wire: plugin mẫu dùng `"Path"`, `"Menu"`, `"Description"` PascalCase (`examples/plugin/simple/go/main.go:211-218`; `management-api/go/main.go:134`); ollama plugin dùng `"routes"`/`"resources"` snake cho 2 key ngoài (khớp json tag `rpc_schema.go:132-133`). Vì `encoding/json` match case-insensitive cho field không-tag, cả `"Path"`/`"path"` đều parse được bên trong từng route.

### 1.3 `management.handle`

**Request** — `rpcManagementRequest` = `pluginapi.ManagementRequest` + `host_callback_id` (`rpc_schema.go:126-129`):

```json
{
  "Method": "POST",
  "Path": "/v0/management/plugins/provider-hub/apply",
  "Headers": {"Content-Type": ["application/json"], "Authorization": ["Bearer <mgmt-key>"]},
  "Query": {"foo": ["bar"]},
  "Body": "<base64>",
  "host_callback_id": "<id>"
}
```

[verified-src] `ServeManagementHTTP` đọc toàn bộ `r.Body`, clone `Header`/`Query`/`Body` và forward (`management.go:233-270`); `host_test.go:664-680` xác nhận Method/Path/Body forward nguyên trạng + `host_callback_id` được inject và đóng khi call xong.

**Response** — `pluginapi.ManagementResponse` (`types.go:1482-1491`):

```json
{ "StatusCode": 200, "Headers": {"Content-Type": ["text/html; charset=utf-8"]}, "Body": "<base64>" }
```

- `StatusCode` 0 → 200 (`management.go:285-288`).
- `Headers` được `w.Header().Add` nguyên trạng (`management.go:280-284`) → **Content-Type hoàn toàn tùy ý**; plugin trả được HTML, JSON, JS, CSS, binary…
- `Body` là `[]byte` trên wire = **base64**. Không streaming: host ghi 1 lần (`management.go:289-293`), không Flush, không chunked API.
- Với `schema_version < 6` khi đăng ký, host HTML-escape các string trong body JSON-like (`management.go:276-278, 354-364`, `internal/htmlsanitize/htmlsanitize.go:54-59, 27-51`; test `management_test.go:126-194`). **provider-hub phải trả `schema_version: 6`** trong `plugin.register` để được raw JSON (`pluginabi.SchemaVersionRawManagementResponse`, `sdk/pluginabi/types.go:17-32`). Lưu ý: escape này chỉ áp cho management routes; resource routes không escape (xem 2.2).

### 1.4 Legacy divert

Route `Method=GET` + `Menu != ""` trong `routes[]` **không** thành management route — nó bị chuyển thành resource route (`management.go:64-68, 157-168`; test `TestLegacyGETManagementMenuRegistersAsResource`, `management_test.go:327-358`). Muốn GET authenticated thì **để `Menu` rỗng**.

---

## 2. Mount path & auth

### 2.1 Management routes: `/v0/management/...` — **authenticated**

- Plugin routes chỉ mount dưới `/v0/management/` (`management.go:19, 140-150`). KHÔNG có mount dưới `/v8/management` — NoRoute chỉ kiểm tra prefix `/v0/management` (`internal/api/server_management.go:267`); docs xác nhận "plugin-defined HTTP extensions retain their declared /v0/management routes" (`docs/management-api-v8.md:243-244`).
- Dispatch: `engine.NoRoute = pluginManagementNoRoute` (`internal/api/server.go:257`) → check prefix → `managementAvailable` (404 nếu `Home.Enabled` hoặc management disabled — `server_management.go:213-228`) → `s.mgmt.Middleware()` (auth — `server_management.go:278`) → `ServePluginAuthURL` (plugin OAuth `-auth-url` intercept, `server_management.go:282`; `handlers/management/auth_files_oauth_callback.go:164-220`) → `pluginHost.ServeManagementHTTP` (`server_management.go:286`).
- Auth = management key: `Authorization: Bearer <key>` (bất kỳ scheme nào cũng được fallback so sánh — `handler.go:305-311`) hoặc `X-Management-Key` (`handler.go:313-315`). Key so khớp theo: `localPassword` (chỉ localhost), `MANAGEMENT_PASSWORD` env, bcrypt hash `management.secret-key` (`handler.go:328-427`). Sai key ≥5 lần → ban IP 30 phút (`handler.go:329-330, 380-385`). Remote (non-localhost) cần thêm `management.allow-remote: true` (`handler.go:367-368`).
- Toàn bộ `/v0/management` **404** khi không cấu hình `management.secret-key` (và không có `MANAGEMENT_PASSWORD`/`localPassword`) — `server.go:250-256`, comment config `config.example.yaml:88`. Tức là plugin management routes chết theo khi secret trống.

### 2.2 Resource routes: `/v0/resource/plugins/<pluginID>/...` — **public, GET only**

- Mount & normalize: `normalizeResourceRoute` (`management.go:190-226`) — path tương đối resolve dưới `/v0/resource/plugins/<id>/`; chấp nhận cả full path và legacy `/plugins/<id>/`; cấm `:`, `*`, `..` (chống traversal).
- Dispatch: `pluginResourceNoRoute` (`server_management.go:293-310`) → `ServeResourceHTTP` (`management.go:297-338`).
  - Comment source: "dispatches an **unauthenticated browser-navigable** resource request" (`management.go:296`).
  - Chỉ `GET` (case-insensitive); HEAD/OPTIONS → false → 404 (`management.go:301-303`). (OPTIONS thực tế bị CORS middleware chặn trước ở 204 — `server_middleware.go:177-181`.)
  - **Không qua** `managementAvailable` → resource routes sống kể cả khi `management.secret-key` rỗng; chỉ chết khi `cfg.Home.Enabled` (cluster mode) hoặc plugins disabled (`server_management.go:300-303`).
  - Không có HTML-escape kể cả schema < 6 (`ServeResourceHTTP` không gọi `escapeManagementResponseBody` — `management.go:297-338`).
  - Request forward có `Method=GET`, `Path` full, `Headers`, `Query`; **không có Body** (`management.go:312-317`).
- Vì public: plugin phải tự chịu trách nhiệm không lộ secret/allow mutation qua resource routes.

### 2.3 Route conflict & reserved

- `reserved` = mọi route literal đã đăng ký trên gin engine với prefix `/v0/management` (`registeredManagementRouteKeys`, `server_management.go:242-253`) — gồm `GET /v0/management/plugins` nên plugin **không thể chiếm** `/plugins` gốc; convention `/plugins/<id>/...` (ollama) là hợp lệ vì `plugins/:id` chứa `:` nên không vào map reserved dưới dạng literal (không thể bị plugin chiếm nhưng cũng không match exact-key).
- Trùng giữa 2 plugin: plugin **priority cao hơn thắng**; thấp hơn bị skip + log warn (`management.go:75-78`; test `management_test.go:15-67`). Priority = `plugins.configs.<id>.priority`.
- Mọi route chỉ exact-match; không wildcard → multi-page UI phải đăng ký từng path hoặc tự parse `Query`.
- Routes được **rebuild mỗi lần config reload** (`server_reload.go:212`, `server_management.go:230-235`) → bộ route có thể đổi theo plugin config mà không cần restart.

---

## 3. CPAMC (Cli-Proxy-API Management Center) — plugin hiện diện ra sao

CPAMC là SPA ngoài (`management.html` tải từ GitHub release `router-for-me/Cli-Proxy-API-Management-Center`, fallback `https://cpamc.router-for.me/` — `internal/managementasset/updater.go:29-37`), phục vụ tại `GET /management.html` public (`server_routes.go:56`, `server_management.go:312-340`; tắt bởi `management.disable-control-panel` hoặc Home mode).

**Cơ chế nhúng plugin — [verified-ext]**:

1. CPAMC phát hiện backend hỗ trợ plugin qua response header `X-CPA-SUPPORT-PLUGIN` (host set trong `mgmt.Middleware()` — `handler.go:298`; client đọc trong `client.ts` → event `server-plugin-support-update` → `useAuthStore.supportsPlugin` → mở route `/plugins`, `/plugin-pages/*` — `MainRoutes.tsx:28-38`).
2. `GET /v0/management/plugins` (auth) trả `plugins[]` với `metadata` (name/version/author/github_repository/logo/config_fields) + **`menus[]` = {path, menu, description}** (`handlers/management/plugins.go:27-65, 467-502`). `menus` lấy từ resource routes đã normalize: `path` đã là **full path** `/v0/resource/plugins/<id>/<p>` (`snapshot.go:124-148`).
3. CPAMC `collectPluginResourceEntries` gom menus của plugin `effectiveEnabled` thành entry sidebar, route SPA `/plugin-pages/<pluginId>/<menuIndex>` (`features/plugins/pluginResources.ts:83-110`, `MainLayout.tsx:566` — sidebar drawer có logo plugin).
4. `PluginResourcePage` render **`<iframe src={apiBase + menu.path} referrerPolicy="no-referrer" allow="clipboard-read; clipboard-write">`** — không sandbox, không kèm credential gì (`features/plugins/PluginResourcePage.tsx`, cuối file).

⇒ Plugin `provider-hub` chỉ cần khai `resources: [{Path:"/hub", Menu:"Provider Hub", ...}]` là **tự động có menu item + trang iframe trong CPAMC**, không cần manifest riêng. Không có manifest khai menu nào khác ngoài `menus` của `/v0/management/plugins`.

**ConfigFields**: `Metadata.ConfigFields` → `config_fields` trong list → CPAMC render form trong `PluginsPage` edit drawer: boolean→checkbox, enum→select (validate `enum_values`), number/integer→input số, array/object→textarea JSON validate, string→text (`features/plugins/pluginConfigDraft.ts`, `PluginsPage.tsx:744`). Lưu qua `PATCH /v0/management/plugins/<id>/config` (shallow-merge object → ghi `plugins.configs.<id>` rồi reload — `plugins.go:282-321`). [verified-ext] + [verified-src] handlers.

---

## 4. CORS & browser auth

- CORS middleware toàn cục, áp cả NoRoute: `Access-Control-Allow-Origin: *`, `Allow-Methods: GET,POST,PUT,PATCH,DELETE,OPTIONS`, `Allow-Headers: *`, preflight → 204 (`server_middleware.go:170-184`, gắn `engine.Use(corsMiddleware())` ở `server.go:198`). `Allow-Origin: *` đứng một mình (không credentials) → **fetch với header `Authorization`/`X-Management-Key` từ mọi origin hoạt động**, kể cả page do plugin phục vụ.
- [verified-src] Vì management auth là header (không cookie), page plugin phải tự có key:
  - Trong iframe CPAMC cùng-origin: có thể đọc `localStorage` của CPAMC — auth state ở key `cli-proxy-auth` (obfuscated, reversible; `STORAGE_KEY_AUTH`, `useAuthStore.ts`, `secureStorage.ts`) + legacy key `managementKey`. `managementKey` chỉ persist khi `rememberPassword=true` (`partialize`, `useAuthStore.ts`). **Đây là internals không-cam-kết của CPAMC** [verified-ext nhưng fragile].
  - Standalone (mở `/v0/resource/plugins/<id>/hub` trực tiếp): phải hỏi người dùng nhập management key (giống CPAMC login) — hoặc plugin tự phát hành bearer ngắn hạn (xem §Rủi ro).
- `max-request-body-bytes` (server config `server.max-request-body-bytes`, `sdk_config.go:21-23`; mặc định ≤0 = **không giới hạn**) bọc `r.Body` bằng `MaxBytesReader` trước khi plugin đọc → body POST vào plugin bị cap theo config; lỗi → 413 (`server_middleware.go:56-75`, `management.go:248-256`).

---

## 5. Plugin mẫu ollama — implementation thực tế

`/tmp/opencode/research/sdk/cliproxyapi-ollama-plugin` (v8.0.11 era, JSON field naming vẫn khớp v8.0.35):

- `dispatch.go:37` khai `management_api: true` trong capabilities; `dispatch.go:140-147`:
  - `management.register` → `{"routes":[{"Method":"GET","Path":"/plugins/cliproxyapi-ollama/status","Description":"..."},{"Method":"POST","Path":"/plugins/cliproxyapi-ollama/refresh","Description":"..."}]}` (không `Menu`, không `resources` → authenticated API only).
  - `management.handle` → `json.Unmarshal` vào `rpcManagementRequest` (embed `pluginapi.ManagementRequest` + `host_callback_id`) → `svc.HandleManagement(ctx, req.ManagementRequest)`.
- `internal/service/catalog_api.go:123-151`: dispatch bằng `strings.HasSuffix(req.Path, "/plugins/cliproxyapi-ollama/status")` + check `req.Method` (vì host forward full path; HasSuffix chống lệch prefix). Response `jsonResponse` → `ManagementResponse{StatusCode, Headers{"Content-Type": "application/json; charset=utf-8"}, Body}`.
- **Không serve HTML/UI** — ollama chỉ dùng `routes` JSON, không `resources`.

`/tmp/opencode/research/sdk/opencode-go-cliproxyapi`: khai `management_api: true` (`internal/plugin/plugin.go:181`) nhưng **không handle** `management.register`/`management.handle` → `unknown_method` → host chỉ log warn và bỏ qua (`management.go:52-56`). An toàn tuy nhiên nên khai đúng capability.

---

## 6. Static file serving / embedded assets

- **Không có** static file server cho plugin. Mọi nội dung phải đi qua `management.handle` → `ManagementResponse.Body` ([]byte, raw bytes).
- Pattern chuẩn trong repo: **1 resource route = 1 file**, body thường là HTML blob inline trong code (`examples/plugin/simple/go/main.go:217-221`; `management-api/go/main.go:136` trả base64 HTML tĩnh). Với Go plugin, `//go:embed` cho assets nhiều file là khả thi nhưng mỗi file cần 1 resource entry (hoặc 1 route đọc `Query`/`Path`… nhưng exact-path matching chặn wildcard → thực tế: 1 entry HTML inline + nhiều entry assets nếu cần).
- Binary OK: `Body []byte` qua RPC là base64 string; host ghi raw ra socket. Ảnh/logo/JS/WASM đều được.

---

## 7. Plugin trong repo dùng management/resource routes

| Example | routes / resources | Ghi chú |
|---|---|---|
| `examples/plugin/management-api` (go/c/rust) | `resources: [{/status, Menu "Management API"}]` → serve HTML `text/html` | `management-api/go/main.go:133-136` |
| `examples/plugin/host-callback` (go/c/rust) | `resources: [{/status, Menu "Host Callback"}]` | demo `host.http.do`, `host.log` trong `management.handle` scope (`host-callback/go/main.go:135-139`) |
| `examples/plugin/host-callback-auth-files` | resource `/status?op=list|get|runtime|save` | demo `host.auth.*` callbacks từ management.handle (README đó) |
| `examples/plugin/host-model-callback` | resource `/status?...` | demo `host.model.execute[_stream]` + `implicit_close` qua `host_callback_id` (README đó:116-120) |
| `examples/plugin/simple` (go/c/rust) | `resources:[{/status}]` + đủ capability | `simple/go/main.go:211-218` |
| `cliproxyapi-ollama-plugin` | `routes` only, `/plugins/cliproxyapi-ollama/{status,refresh}` | §5 |
| `opencode-go-cliproxyapi` | khai cap nhưng không implement | §5 |

Host callbacks khả dụng trong `management.handle` scope (nhờ `host_callback_id`): `host.log`, `host.http.do[_stream]`, `host.model.execute[_stream]` + stream read/close, `host.auth.list|get|get_runtime|save`, `host.affinity.lookup`, `host.routing.reset_cooldown` (`internal/pluginhost/host_callbacks.go:147-188`, method names `pluginabi/types.go:95-115`).

---

## 8. Giới hạn

| Mục | Kết luận | Bằng chứng |
|---|---|---|
| Timeout `management.handle` | **Không có timeout riêng.** FFI call đồng bộ; `guardedPluginClient.Call` chỉ return sớm khi `ctx.Done()` (client disconnect). `http.Server` không đặt Read/WriteTimeout (`server.go:264-267`). Plugin hang = request goroutine hang vô hạn. | `client_guard.go:46-74`, `loader_unix.go:184-219` |
| `management.register` | gọi với `context.Background()` → cũng không timeout; plugin hang chặn reload/start. | `server_management.go:234` |
| Streaming | **Không** — response là `[]byte` một khối. SSE/chunked không khả thi trực tiếp; phải polling. | `management.go:289-293, 334-336` |
| Request body cap | `server.max-request-body-bytes` (≤0 = unlimited, mặc định). 413 khi vượt. | `server_middleware.go:56-75`, `sdk_config.go:21-23` |
| Response body cap | Không cap. Nhưng toàn bộ body đi qua JSON-RPC dạng base64 trong envelope → ~1.33× kích thước + đệm JSON; RPC frame là buffer C một cục (không chunk) → UI blob vài MB ổn, chục MB nên tránh. | `loader_unix.go:203-210` |
| Binary | Được (`[]byte` raw). Content-Type tùy ý. | `management.go:280-293` |
| Method | Management routes: mọi method (uppercase). Resource routes: **GET only**. | `management.go:125-128, 301` |
| Panic | panic trong handler → plugin bị "fuse" (cách ly), 502. | `management.go:344-350`; test `management_test.go:264-290` |
| Escape HTML | schema<6: string trong JSON body bị `html.EscapeString` (chỉ management routes, không resource). schema=6: raw. | `management.go:276-278, 362-364` |
| Duplicate CORS header | Nếu plugin tự set `Access-Control-Allow-Origin` sẽ thành 2 header `*` → browser reject. Để host lo. | `server_middleware.go:172` + `management.go:282` |

---

## Kết luận khả thi UI MVP

**Khả thi hoàn toàn** với kiến trúc sau — không cần sửa host:

1. `plugin.register` trả `schema_version: 6`, `capabilities.management_api: true`, `metadata.config_fields` cho các config plugin-owned.
2. `management.register` trả:
   - `resources`: `{Path:"/hub", Menu:"Provider Hub"}` (+ tùy chọn các asset route nếu tách file) → CPAMC tự hiện menu + iframe tới `/v0/resource/plugins/provider-hub/hub`.
   - `routes`: `/plugins/provider-hub/api/*` (GET/POST exact paths) cho data API — dưới `/v0/management`, đã có sẵn auth + CORS.
3. `management.handle`: path đuôi `/v0/resource/...` → trả inline HTML+JS+CSS 1 file (hoặc vài file qua nhiều resource entries); path `/v0/management/...` → JSON API.
4. Trang HTML trong iframe `fetch('/v0/management/plugins/provider-hub/api/...', {headers:{'Authorization':'Bearer '+key}})`:
   - **Ưu tiên đọc key từ `localStorage` CPAMC** (key `cli-proxy-auth`, obfuscation reversible — parse `obfuscateData`/`deobfuscateData` từ `@/utils/encryption` hoặc legacy `managementKey`/`apiBase` keys) → UX mượt khi user đã đăng nhập CPAMC với "remember". Fallback: form nhập management key, lưu `sessionStorage` của chính page.
   - Hoặc an toàn hơn nhưng phức tạp: plugin tự cấp token ngắn hạn qua 1 authenticated route khởi tạo.
5. Mọi mutation/data nặng qua `routes` (authenticated). Resource routes chỉ serve static-ish content **không chứa secret**.

## Rủi ro bảo mật cần xử lý

- **Resource routes public**: ai reach được port CPA đều GET được — kể cả khi `secret-key` trống và `allow-remote=false`. Không được nhúng key/data nhạy cảm vào HTML; không implement action qua GET resource (CSRF dễ — chỉ GET nên mutation đã chặn, nhưng GET đọc data nhạy cảm vẫn lộ).
- **Iframe cùng origin + không sandbox**: page plugin có thể đọc `localStorage` CPAMC chứa management key (khi remember) → đó là cả "tính năng" (key handoff) lẫn "rủi ro" (bất kỳ plugin nào cũng đánh cắp được). Với provider-hub (self) thì cố ý dùng được; cần ghi chú trong threat model.
- Không set lại `Access-Control-Allow-Origin` trong response (duplicate `*` bị browser từ chối).
- `servePluginAuthURL` chiếm pattern `/v0/management/<provider>-auth-url` GET → tránh đặt route trùng suffix `-auth-url`.
- IP ban 5-fail/30m: page UI nên tránh auto-retry auth sai liên tục.
- CSP: không có CSP mặc định từ host; nên tự set `Content-Security-Policy` trong Headers response cho trang hub.
- Management API hoàn toàn tắt (404) khi `management.secret-key` trống (trừ `MANAGEMENT_PASSWORD`/TUI localPassword) → UI chỉ hoạt động có điều kiện.

## Cần POC thực tế

1. Build `.so` tối thiểu trả `management.register` (resources+routes) và `management.handle` echo request → xác nhận wire JSON thực tế (field casing, base64 body, `host_callback_id`) — đọc source nói đúng nhưng chưa chạy.
2. Kiểm chứng key handoff: đọc `cli-proxy-auth` từ iframe cùng-origin trong CPAMC thật (kể cả trường hợp user không tick "remember" → phải có form nhập).
3. `Menu` ordering → `menuIndex` trong CPAMC route `/plugin-pages/<id>/<i>` — index theo menus đã sort-by-path ở host (`snapshot.go:142-145`); kiểm chứng thứ tự ổn định.
4. Behavior khi `plugins.enabled=true` nhưng `plugins.configs.provider-hub` thiếu/absent (plugin có được active không — xác minh qua `activeRecords`/`ApplyConfig` flow, [unverified] chi tiết enable mặc định).
5. Reload vòng đời: đổi `plugins.configs.provider-hub.config.*` → `plugin.reconfigure` + `management.register` re-run → UI phải tự refresh sau save config từ CPAMC.
6. Giới hạn thực nghiệm: body HTML ~vài trăm KB qua RPC base64 có vấn đề latency/memory không; thử payload 5–10MB.
7. Home/cluster mode (`home.enabled`) → cả management routes và resource routes đều 404 → xác nhận provider-hub fallback hợp lý.

## Điểm [unverified] còn lại

- Có `plugin.register` trả `schema_version` thiếu (0→treated as 1, `rpc_client.go:80-84`) → **bắt buộc trả 6**.
- `pluginsApi.list` gọi endpoint nào trong CPAMC (`/v0/management/plugins` hay `/v8/management/plugins`) — cả hai trả cùng `ListPlugins` nên không ảnh hưởng kết luận.
- Plugin **không tự bật**: `defaultRuntimeItemConfig.Enabled=false` (`internal/pluginhost/config.go:72-79`), `enabledPluginIDs` yêu cầu `plugins.configs.<id>.enabled: true` (`host.go:764-780`, `host.go:252-262`). Cần cấu hình tối thiểu `plugins.enabled: true` + `plugins.configs.provider-hub.enabled: true` (có thể bật từ CPAMC `/plugins` page qua `PATCH /v0/management/plugins/<id>/enabled`).
- `plugin.reconfigure` được gọi khi plugin đã load và config đổi (`host.go:1116`); `plugin.register` cho lần load đầu — cả hai nhận `{"config_yaml": "<base64>", "schema_version": 6}` (`rpc_schema.go:10-13`).
