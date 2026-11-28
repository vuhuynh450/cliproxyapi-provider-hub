# UPGRADE — provider-hub

Quy trình nâng/hạ cấp plugin `.so` trên một host CLIProxyAPI đang chạy.
Các đường upgrade được hỗ trợ: **v0.1.0 → v0.1.1**, **v0.1.1 → v0.1.2**,
**v0.1.2 → v0.1.3**, **v0.1.3 → v0.1.4**, **v0.1.4 → v0.1.5**,
**v0.1.5 → v0.1.6**, **v0.1.6 → v0.1.7**, **v0.1.7 → v0.2.0**,
**v0.2.0 → v0.2.1**, **v0.2.1 → v0.2.2**, **v0.2.2 → v0.2.3** (và
rollback ngược lại — đã verify `staging.sh` S3/S4 và hot-swap live trên
production).

## v0.7.1 → v0.8.0 — Usage Analytics + Canonical-only Model IDs

- **BREAKING — Legacy Virtual Model IDs đã bị xóa.** Public model ID duy
  nhất của một alias là `smart/<alias>`; `<instance>/smart/<alias>`
  không còn resolve (coi như model thường → `400 model_not_found` khi
  upstream không có model đó). Trước khi deploy **phải** migrate mọi
  client: thay `<instance>/smart/<alias>` → `smart/<alias>` trong config
  (OpenCode: `cliproxy/<alias>` → `cliproxy/smart/<alias>`). Migration
  chi tiết: `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md`. Kiểm tra client nào
  còn gọi legacy qua tab `Sử dụng token` (filter `virtual_model`) hoặc
  `/v0/management/plugins/provider-hub/usage/requests` trước khi nâng.
- Usage Analytics: thêm tab `Sử dụng token`, section config
  `analytics:` (optional) và SQLite DB mới. Smart routing, adaptive
  context, quota/cooldown, fallback/failback, reasoning override và
  OpenCode export semantics **không đổi**. Usage query normalize legacy
  `virtual_model_id` → canonical khi đọc — dữ liệu cũ không mất,
  thống kê không double count.
- **Config**: không cần thêm gì — `analytics` mặc định
  `enabled: true`, retention 90 ngày, queue 8192, DB trong auth-dir.
  Muốn tắt: `analytics: {enabled: false}` (không ghi DB mới).
- **DB mới**: `<auth-dir>/provider-hub.usage.db` (+ `-wal`/`-shm`) tự
  tạo, perm 0600. Không migration từ bản trước (chưa có dữ liệu); xóa
  file DB bất cứ lúc nào không ảnh hưởng routing — chỉ mất lịch sử.
  Backup auth-dir là backup luôn analytics.
- **Dung lượng**: `.so` tăng ~10MB (SQLite pure-Go nhúng);
  DB tăng theo lưu lượng, bounded bởi retention (default 90 ngày).
- **WAL trên network FS**: đặt auth-dir trên NFS/SMB có thể làm SQLite
  WAL kém tin cậy — khuyến nghị local disk hoặc set `analytics.db-path`
  sang volume local.
- **Hot-swap giống các bản trước**: copy `provider-hub-v0.8.0.so` →
  touch config → verify `active_version=0.8.0` → xoá `.so` cũ.
- **Rollback**: `.so` v0.7.1 đọc auth/overlay y hệt; file
  `provider-hub.usage.db` bị bỏ qua hoàn toàn (không xóa, có thể dùng
  lại khi upgrade lần sau). **Lưu ý**: rollback đưa legacy
  `<instance>/smart/<alias>` trở lại; client đã migrate sang
  `smart/<alias>` cần kiểm tra lại nếu rollback kéo dài — canonical
  chỉ được publish từ 0.8.0 (các bản trước publish legacy).
- **Lưu ý vận hành**: nếu auth-dir read-only với plugin, analytics giữ
  `enabled:true` nhưng `healthy:false` + `error` trên `/usage/status`,
  retry mở DB định kỳ; inference không bị ảnh hưởng.

## v0.2.2 → v0.2.3

- **Không có breaking change**: fix `no_plan` + plan chain nội bộ;
  `account` view thêm `billing_status`/`plan_status`/`plan_error_detail` —
  additive, client cũ bỏ qua.
- **Endpoint mới**: `POST /instances/plan-refresh?id=` (commandcode only);
  nút "Kiểm tra kết nối" giờ refresh thật thay vì chỉ đọc trạng thái.
- **Plan cũ trong ccmeta sidecar** vẫn là fallback `plan_stale` — sau
  upgrade, plan đúng (`go`) sẽ ghi đè ở lần resolve đầu tiên; không cần
  nhập lại credential.
- **Hot-swap giống các bản trước**: copy `provider-hub-v0.2.3.so` → touch
  config → verify `active_version=0.2.3` → rồi mới xoá `.so` cũ.
- **Rollback**: `.so` v0.2.2 + trigger reload; dữ liệu tương thích ngược
  hoàn toàn (alias/taxonomy chỉ ảnh hưởng cách resolve, không đổi format
  lưu trữ).

## v0.1.7 → v0.2.0

- **Không có breaking change**: thêm adapter `commandcode` (credential,
  transports, catalog, billing, UI account tab) — additive; các adapter
  cũ (ollamacloud, openaicompat) không đổi behavior.
- **Quan trọng — instance mới**: connect flow yêu cầu browser chạy
  cùng host với plugin (loopback 127.0.0.1). Deploy remote → dùng manual
  API-key entry (create form).
- `upstream.Stream` có `Headers()` mới — additive trên interface nội bộ,
  không ảnh hưởng host ABI.
- **Hot-swap giống 0.1.7**: copy `provider-hub-v0.2.0.so` → touch config
  → verify `active_version=0.2.0` → rồi mới xoá `.so` cũ.
- **Rollback**: `.so` v0.1.7 + trigger reload; commandcode instances
  không được adapter registry v0.1.7 nhận diện — xoá instance
  commandcode trước khi rollback, hoặc để nó inert (không crash).

## v0.1.6 → v0.1.7

- **Không có breaking change**: instance view thêm `served_at`;
  `usage` thêm `weekly{}` + per-bucket `groups` — additive, client cũ
  bỏ qua.
- **Fix hiển thị**: countdown không còn làm tròn lên ("4d19h" thay
  "~5d") và countdown dùng `served_at` thay vì đồng hồ client.
- **Usage semantics**: mục "Models used this quota week" = dữ liệu suy ra
  từ `resets_at−7d` (flag `assumed_start`, `approximate` khi boundary
  không canh ngày) — không phải số liệu upstream trực tiếp; block
  "Last 7 days activity" giữ dữ liệu lịch sử như cũ.
- **Hot-swap giống 0.1.6**: copy `provider-hub-v0.1.7.so` → touch config
  → verify `active_version=0.1.7` → rồi mới xoá `.so` cũ.
- **Rollback**: `.so` v0.1.6 + trigger reload.

## v0.1.5 → v0.1.6

- **Không có breaking change**: ABI `schema_version: 6`, plugin id,
  config schema, auth file, overlay, secret ring, mọi endpoint hiện có
  không đổi. `quota.<masked>` trong instance view chỉ **thêm** trường
  `normalized`/`usage`/`usage_error` (`balance`/`error` giữ nguyên) —
  client cũ đọc `balance` vẫn đúng; UI mới có fallback flat-path cho
  backend ≤0.1.5.
- **Hot-swap giống 0.1.5**: copy `provider-hub-v0.1.6.so` vào
  `plugins.dir`, xoá `.so` cũ, trigger config reload; host log
  `plugin hot reloaded active_version=0.1.6`. Lưu ý: xoá `.so` đang
  active TRƯỚC khi host reload đã quan sát gây shutdown trên một host —
  luôn copy file mới (tên khác) trước, trigger reload, rồi mới xoá bản
  cũ (v0.1.4→0.1.5 trên prod: copy → rm cũ → touch config, hoạt động
  đúng; host POC có lần shutdown khi `.so` bị xoá khỏi dir giữa chừng —
  restart nhanh, không mất dữ liệu).
- Thay đổi chức năng: Quota tab hiển thị session/weekly/credits/purchased
  + usage theo model (upstream: `/api/balance` + `/api/usage`, verify
  live + docs.ollama.com). Không đổi request path/executor/discovery.
- Rollback: `.so` v0.1.5 + trigger reload — UI cũ đọc `balance` raw như
  trước (bug parse cũ sẽ hiện lại "Không có dữ liệu" trên quota tab; chỉ
  ảnh hưởng hiển thị).

## v0.1.4 → v0.1.5

- **Không có breaking change**: ABI `schema_version: 6`, plugin id,
  config schema, auth file, overlay, secret ring, mọi endpoint hiện có
  không đổi.
- **API additive**: `POST /instances/quota?id=` (force refresh balance;
  hoạt động cả trên instance disabled); `/status.issues[]` item có thể
  mang `level:"info"` — client cũ không đọc `level` vẫn hoạt động bình
  thường (warn mặc định, JSON warn không đổi byte nào).
- **UI changes** (v2.1): fix overlap với `header.main-header` cố định
  của CPAMC (đo chiều cao host chrome lúc runtime → `--chrome-top`; khi
  framed, nút lang/theme của plugin ẩn vì parent đã sync); issue
  expected-behavior (auto-discovery catalog, clamp interval) chuyển
  `info` → ra khỏi banner vàng; tab Khóa API có danger zone cho
  Replace-all; tab Hạn mức có nút làm mới + trạng thái rõ ràng; drawer
  sticky tabs + Overview nhóm lại.
- **Hot-swap giống 0.1.4**: copy `provider-hub-v0.1.5.so` vào
  `plugins.dir`, xoá `.so` cũ, trigger config reload; host log
  `plugin hot reloaded active_version=0.1.5`. Gap models ~8s, credential
  files giữ nguyên. Dùng file-name khác version (replace cùng tên =
  silent no-op trên một số host).
- **Rollback**: `.so` v0.1.4 + trigger reload. Không có schema/state
  migration; UI 0.1.4 trên backend 0.1.5 (hoặc ngược lại trong phút
  hot-swap) vẫn graceful — `level`/`/instances/quota` là additive, UI mới
  có fallback `GET /instances` khi endpoint 404.

## v0.1.3 → v0.1.4

- **Không có breaking change**: ABI `schema_version: 6`, plugin id, config
  schema, auth file, overlay, secret ring, mọi endpoint hiện có không đổi.
- **API additive**: `POST/DELETE /instances/keys?id=` mới; instance view
  thêm trường `refresh_interval` (luôn emit). Client cũ không bị ảnh hưởng.
- **Hot-swap giống 0.1.3**: copy `provider-hub-v0.1.4.so` vào `plugins.dir`,
  xoá `.so` cũ, trigger config reload; host log
  `plugin hot reloaded active_version=0.1.4`. Gap models ~8s (discovery),
  credential files giữ nguyên. Dùng file-name khác version (replace cùng
  tên = silent no-op trên một số host).
- Thay đổi chức năng: Provider Manager UI mới hoàn toàn (dashboard,
  drawers, tabs, vi/en, theme sync) — cùng cơ chế auth CPAMC (D31).
- Rollback: giống 0.1.3 — `.so` cũ + trigger reload. Overlay giữ nguyên,
  keys đã add qua endpoint mới vẫn là spec keys hợp lệ ở bản cũ.

## v0.1.2 → v0.1.3

- **Không có breaking change**: ABI `schema_version: 6`, plugin id, config
  schema, auth file, overlay, secret ring không đổi.
- **Hot-swap không cần restart** (đã verify live): copy
  `provider-hub-v0.1.3.so` vào `plugins.dir`, xoá `.so` cũ, rồi trigger
  config reload (Management API `PUT /v0/management/config.yaml` hoặc một
  WRITE vào `config.yaml` từ trong process-namespace của host). Host log
  `plugin hot reloaded active_version=0.1.3 retired_version=0.1.2`.
- **Hành vi mong đợi trong swap**: auths/models của plugin bị retract khi
  bản cũ unload, rồi tự phục hồi sau khi discovery đầu tiên của bản mới
  hoàn tất (~8s Ollama Cloud; mock gần-như-tức-thì). Credential files
  không mất. Nếu dùng bản build trước fix `catalog_rev` seed (bất kỳ
  v0.1.2-dev nào), models có thể không quay lại — tất cả artifact
  v0.1.3 release đều đã có fix.
- Thay đổi chức năng: Provider Manager UI tự đăng nhập bằng phiên CPAMC
  đã persist (xem README). Không đổi request path/executor/discovery.
- Rollback: đặt lại `.so` versioned cũ + xoá bản mới + trigger reload;
  hoặc `plugins.configs.provider-hub.enabled: false` rồi reload.

## v0.1.1 → v0.1.2

- **Không có breaking change**: ABI `schema_version: 6`, plugin id
  `provider-hub`, config schema, auth file, overlay, secret ring đều
  không đổi. Không có validation nào siết thêm so với v0.1.1.
- **Thay đổi hành vi duy nhất cần lưu ý**: adapter `ollamacloud` giờ
  lấy danh sách model từ `GET /v1/models` trước (fallback `/api/tags`).
  Trên Ollama Cloud thật hai nguồn trùng nhau (23 IDs) nên published set
  không đổi; trên upstream tự host mà hai endpoint trả khác nhau, set
  publish theo `/v1/models`. Instance `openai-compat` không đổi.
- Quy trình giống mục dưới: copy `.so` versioned mới vào `plugins.dir`,
  giữ nguyên `plugins.configs.provider-hub`, restart host, verify
  `GET /v1/models` + một chat request. Rollback: swap lại `.so` cũ →
  restart (auth/overlay/secret tương thích hai chiều — đã test S4).

## v0.1.0 → v0.1.1

### Trước khi bắt đầu

- **Không có breaking change**: ABI `schema_version: 6`, plugin id
  `provider-hub`, config schema, định dạng auth file (`provider-hub-<instance>-<sha>.json` + `sig`), `provider-hub.overlay` và secret ring `.provider-hub-secret` đều **không đổi**.
- **Validation mới chỉ là additive / reject-invalid-only** — plugin vẫn nhận
  mọi config hợp lệ của v0.1.0. Các trường hợp config cũ *có thể* bị reject
  sau upgrade (vì trước đây được chấp nhận nhầm) liệt kê ở mục
  [Config có thể fail sau upgrade](#config-có-thể-fail-sau-upgrade).
- Plugin `.so` **không bao giờ unload** khỏi process (host `dlopen`
  shadow-copy, không `dlclose` — xem `docs/LIMITATIONS.md`). Vì vậy upgrade
  = copy file mới (versioned name) + **restart host**; không overwrite file
  đang được host load.

### Quy trình

1. Lấy artifact `provider-hub-v0.1.1-linux-amd64.so` (release `dist/` hoặc
   `make release`) và verify checksum:

   ```bash
   sha256sum -c checksums.txt   # trong dist/
   nm -D provider-hub-v0.1.1-linux-amd64.so | grep cliproxy_plugin_init
   ```

2. Copy vào `plugins.dir` của host **dưới tên versioned**:

   ```bash
   cp dist/provider-hub-v0.1.1-linux-amd64.so \
      <plugins.dir>/provider-hub-v0.1.1.so
   ```

   Host strip hậu tố `-v<semver>` khi suy ra plugin id → vẫn đăng ký là
   `provider-hub`. **Không** overwrite `provider-hub-v0.1.0.so` đang được
   host load — để nguyên, hoặc xóa *sau khi* host đã chạy trên bản mới.

3. Giữ nguyên `plugins.configs.provider-hub` trong `config.yaml` — schema
   không đổi, không cần migrate.

4. Restart host (`.so` image chỉ được nạp lại qua process mới):

   ```bash
   systemctl restart cliproxyapi   # hoặc cách bạn chạy host
   ```

5. Kiểm chứng sau restart:

   ```bash
   # plugin v0.1.1 đăng ký + instances/config cũ giữ nguyên
   curl -H "Authorization: Bearer $KEY" http://<host>/v1/models
   curl -H "X-Management-Key: $MGMT" \
        http://<host>/v0/management/plugins/provider-hub/status
   # auth files/overlay/secret persist trong oauth.auth-dir
   ls -la <auth-dir>/provider-hub-*.json \
          <auth-dir>/.provider-hub-secret \
          <auth-dir>/provider-hub.overlay
   ```

   Signed credentials minted bởi v0.1.0 **vẫn verify được** — HMAC secret
   persist ở `.provider-hub-secret`, không cần re-mint.

### Rollback v0.1.1 → v0.1.0

1. Khôi phục file cũ vào `plugins.dir`:

   ```bash
   cp provider-hub-v0.1.0.so <plugins.dir>/provider-hub-v0.1.0.so
   # xóa/di chuyển provider-hub-v0.1.1.so nếu muốn host chỉ thấy bản cũ
   ```

2. Restart host.

Rollback **tương thích ngược hoàn toàn**: auth files (sig HMAC), overlay và
secret ring do v0.1.1 ghi vẫn là định dạng v0.1.0 đọc được — không có
migration nào cần undo. Lưu ý duy nhất: v0.1.1 đã prune các file corrupt
dưới minted-name (D26); nếu đã bị prune, v0.1.0 sẽ re-mint credential mới
ở lần reconcile đầu — không mất state thật.

### Config có thể fail sau upgrade

Các input sau **v0.1.0 chấp nhận nhầm**, **v0.1.1 reject** (400/`issue` trên
config path). Nếu config của bạn dùng chúng, sửa trước khi upgrade:

| Trường hợp | Bị reject ở | Remedy |
|---|---|---|
| `base-url` IPv4 non-canonical: decimal `https://2130706433`, hex `https://0x7f000001`, octal `https://0177.0.0.1`, short `https://127.1` | `ValidateUpstreamURL` (strict + config classify) | Viết dạng chuẩn `https://127.0.0.1` |
| `base-url` có userinfo `https://user:pass@host` | strict path | Bỏ userinfo (credential không thuộc URL) |
| `base-url` port ngoài 1–65535 | strict path | Sửa port hợp lệ |
| `base-url` numeric junk (`999.1`, `0xzz`, `1.2.3.4.5`) | `looksNumericHost` | Sửa thành hostname/IP hợp lệ |
| `base-url` resolve ra private/link-local/CGNAT qua management API | strict path | `allow-private-upstream: true` (opt-in) nếu thật sự cần |
| Instance `id` trống alnum: `..`, `._-`, `a/b`, `a b`, `a%2Fb` | `validateInstanceID` + `createIDRe`/`refIDRe` | Đổi id sang `[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}` (API) — config charset cho phép thêm `.` |
| `keys[]` chứa entry trống/whitespace | management create/update | Bỏ entry rỗng (trước đây bị im lặng drop → keyset áp dụng ≠ spec gửi) |
| PUT `/instances` patch không chứa field mutable nào (`{}`, `{"id":…}`) | `empty_patch` | Gửi field cần đổi; trước đây no-op patch có thể convert instance config-owned → UI-managed |
| JSON body có trailing data | `decodeBody` (`dec.More()`) | Gửi đúng một document |

### Breaking changes

**KHÔNG CÓ.** Mọi thay đổi là additive hoặc reject-invalid-only. Security
note: các validation siết hơn ở trên là thay đổi hành vi có chủ đích — một
config "từng được chấp nhận" nhưng sai-format giờ bị từ chối sớm; đây là
hardening, không phải regression.
