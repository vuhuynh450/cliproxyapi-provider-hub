# LIMITATIONS — provider-hub v0.1.4

Giới hạn đã biết, nhóm theo chủ đề. Mục "Ghi nhận" = hành vi cố ý/by-design;
mục "Chưa hỗ trợ" = cần work item nếu bạn cần tính năng đó.

## Platform & packaging

- **darwin/amd64 không được hỗ trợ** — Go c-shared + TLS trên darwin
  (golang/go#38692). Build/ship: linux/amd64, linux/arm64, darwin/arm64,
  windows/amd64.
- **`.so` image không bao giờ unload** — host `dlopen` shadow-copy và không
  `dlclose`; `plugin.shutdown` chỉ gỡ capability. Mỗi lần update `.so` =
  +1 image map trong process cho tới khi restart host (ghi nhận, memory
  nhẹ). Dùng versioned filename + restart định kỳ.
- **`poc/plugin/` là POC artifact**, module riêng, chỉ chấp nhận
  `adapter: openai-chat`, không có discovery/management — KHÔNG phải
  production plugin. `.so` production là `provider-hub.so` ở root
  (`make build`). `hub-adapter:` trong config chỉ tồn tại để POC config
  chạy được trên cả hai build — config production chỉ cần `adapter:`.

## Secrets & credential store

- **Secret signing single-node** — `.provider-hub-secret` trong auth-dir,
  file local của node. Rotation hỗ trợ (ring ≤8 entries: active sign, tất
  cả verify), nhưng **multi-node/shared secret chưa có**: 2 replica với
  secret khác nhau sẽ reject sig của nhau (file minted node A = `bad-sig`
  trên node B → prune + re-mint — hoạt động nhưng file bị churn). Cần
  cơ chế shared secret (O3) cho cluster.
- **Key upstream lưu cleartext** trong auth file (0600) và overlay —
  không encrypt at rest. Bảo vệ `oauth.auth-dir` bằng FS permissions.
- **Unsigned credential files được chấp nhận** (by-design file-drop
  flow): key ∈ config của instance đó, hoặc không bound instance nào
  khác. File-drop = trust path — ai ghi được auth-dir đều thêm credential
  được. Key bound sang instance khác (`foreign-key`) / sig sai → reject
  ở parse lẫn executor.
- **`model.static` bị host skip** dưới `executor_model_scope: "oauth"` —
  `/v1/models` chỉ có model publish per-auth (`model.for_auth`). Đây là
  chống launder catalog by-design; hệ quả: tools đọc model list "global"
  phía host chỉ thấy union của per-auth registrations.
- **Thu hồi credential có độ trễ phía host trong cửa sổ commit chưa xác
  nhận (P01.2)**: khi overlay commit rơi vào `persist_unconfirmed`
  (rename đã land nhưng dirsync chưa fsync xong), plugin thu hồi NGAY
  trong RAM — `auth.parse`/`executor` reject credential của instance bị
  xóa / key bị drop (`TrustKeyDropped`) / instance bị disable — và GIỮ
  nguyên file credential trên đĩa cho tới khi durability được xác nhận
  lại (probe định kỳ + mỗi sync pass) hoặc một commit sạch supersede.
  Giới hạn cố hữu: host vẫn giữ registration cũ của auth file đó (file
  không đổi nên watcher không bắn), nên một request đi qua đường đã
  registered có thể vẫn được host chấp nhận tới khi file bị prune/flag
  rewrite — plugin-side `CheckBinding` vẫn chặn execute, nhưng không thể
  ép host unregister sớm hơn mà không ghi file. Sau khi commit được xác
  nhận, cleanup pass prune/rewrite đúng một lần. `/status` surface qua
  `overlay.pending_holds` + `overlay.unconfirmed`.
- **Restart trước khi cleanup pass hoàn tất** làm mất pending prune trong
  RAM: unsigned ad-hoc credential của instance đã xóa sót lại inert vĩnh
  viễn (không còn đường prune unsigned unknown-instance sau restart;
  signed thì reconcile dọn được). File inert không phục vụ — instance
  đã thu hồi trong config — nhưng chiếm chỗ auth-dir; xóa tay được nếu
  cần. Xác suất thấp vì cleanup pass thường hoàn tất trong giây.
- **`host.auth.delete` không tồn tại** — xóa credential = `os.Remove`
  file; và `rm` file đã registered mà không qua management API có thể bị
  host re-materialize (test harness đã gặp — dùng
  `DELETE /v0/management/auth-files?name=` trước `rm`).

## Request surface

- **`executor_input_formats`/`output_formats` chỉ `chat-completions`** —
  request protocol khác phụ thuộc translator phía host.
- **`/v1/responses` (OpenAI Responses) và `/v1/messages` (Claude) đi qua
  translator của host** — plugin vẫn chỉ nói chat-completions in/out; shape
  mỗi surface do host dựng. Đã verify end-to-end trên host v8.0.35 với mock
  upstream (T13c1–c4). Live-path có script riêng
  `poc/tests/live_protocol.sh` (fail-closed, 3 billable requests) — kết quả
  ghi trong OLLAMA_CLOUD_LIVE_TESTS.md.
- **Thinking field của Ollama Cloud là `reasoning`** — không phải
  `reasoning_content`: stream `delta.reasoning`, non-stream
  `message.reasoning`. Pass-through verbatim; client muốn parse thinking
  phải đọc field này (live-verified 2026-10-20).
- **Alias `:cloud`/tag-suffixed không publishable qua discovery** —
  `/v1/models` và `/api/tags` chỉ liệt kê canonical names; upstream chấp
  nhận request alias (`beam:cloud`) nhưng alias không nằm trong catalog nên
  không bao giờ được publish, và include-list `models:` chỉ là filter nên
  không cứu được. Dùng canonical name (ghi nhận từ live run).
- **Discovery ollamacloud: `/v1/models` là catalog authoritative (D30)** —
  khi endpoint trả IDs, đúng set đó được publish verbatim (ID chỉ có trên
  /v1/models vẫn publish, metadata tags best-effort). Chỉ khi `/v1/models`
  lỗi/trống mới fallback `/api/tags` (giữ filter `completion`). Hệ quả cố
  ý: model chỉ tồn tại trong tags sẽ KHÔNG publish khi upstream có
  `/v1/models`.
- **`count_tokens` là ước lượng** `len(payload)/4` — generic upstream
  không có endpoint đếm token; trả `{input_tokens, total_tokens}` cùng
  giá trị. Không phải tokenizer thật.
- **`executor.http_request` → 501 `not_supported`** — không raw HTTP
  passthrough.
- **`tool_choice` bị strip trên `ollamacloud`** (cùng `n`, `logit_bias`,
  `user`, `logprobs`, `top_logprobs` — upstream reject/ignore [docs]);
  warning qua `host.log`. `tools` vẫn pass-through.
- **Image URL remote không hỗ trợ trên ollamacloud** — chỉ base64 data
  URI; request mang `http(s)://` image URL được forward kèm warning
  (upstream sẽ lỗi) [docs].
- **Mid-stream NDJSON (native `/api/chat`) chưa support** — plugin chỉ
  proxy OpenAI-compat `/v1/chat/completions` SSE; upstream NDJSON không
  parse.
- **`Retry-After` không forward structural** — RPC envelope không có
  trường; plugin append `(retry-after: Ns)` vào message. Cooldown native
  per-(auth,model) vẫn áp theo status 429/5xx. Stream-open failure mất
  response headers hoàn toàn (host stream bridge không trả).
- **Instance/model naming**: upstream model name chứa `/` bị reject lúc
  validate (`models`/`exclude`) — public id `<instance>/<model>` một
  level; discovered name có `/` sẽ không khớp include-list (lọc hết).

## Management surface

- **Route exact-path + `?id=`** — host không hỗ trợ path params;
  `/instances/{id}` không tồn tại, dùng `?id=` hoặc `"id"` trong body.
- **DELETE chỉ cho UI-managed** — instance config-owned → 409
  `config_owned` (disable hoặc sửa YAML thay thế).
- **Resource route `/ui` public** — host mount `/v0/resource/plugins/<id>/`
  không auth (GET-only). UI chỉ là HTML shell không chứa data/secret;
  mọi dữ liệu đi qua `/v0/management` authed. Không embed key vào HTML
  (ghi nhận; xem RESEARCH-MGMT-UI §2.2).
- **CORS `Access-Control-Allow-Origin: *` của host** — global middleware
  của CLIProxyAPI, áp cả management routes (không credentials mode →
  browser vẫn đọc được response từ mọi origin nếu có key). Ghi nhận,
  nằm ngoài phạm vi plugin; hạn chế exposure bằng
  `management.allow-remote: false` + bind `127.0.0.1`.
- **UI key lưu sessionStorage** (per-tab). Auto-connect (v0.1.3+) đọc
  `cli-proxy-auth`/`isLoggedIn` của CPAMC — internals không version (R18);
  chỉ hoạt động với phiên login có "Remember password" (dạng duy nhất
  CPAMC persist key phía client). Login không-remember giữ key trong
  memory → không thể reuse mà không sửa CPAMC (Option B bridge — cố ý
  không implement); rơi về form nhập tay. Decoder hỗ trợ cả format hiện
  tại `enc::v2::` (salt `|host`) và legacy `enc::v1::` (salt `|host|UA`);
  nếu CPAMC đổi format lần nữa, decode fail-closed → form nhập tay.
- **Hot-swap `.so` versioned**: sau khi host unload plugin cũ, auth/
  models của plugin bị retract; plugin mới phục hồi sau khi discovery
  đầu tiên hoàn tất (~8s trên Ollama Cloud). Khoảng trống này là độ trễ
  discovery vốn có, không phải mất dữ liệu — credential files giữ nguyên.
- **Instance đầu tiên không tạo được qua UI khi auth-dir chưa được
  discover (F2, quyết định Leader — phương án A)**: overlay
  (`provider-hub.overlay`) sống trong auth-dir, nên mọi mutation qua
  management API bị từ chối `persist_failed` ("auth-dir undiscoverable")
  cho tới khi plugin quan sát được auth-dir — tức là phải đã có ít nhất
  một credential file do provider khác (native login của host) hoặc một
  sync pass thành công tạo ra file. Cách thoát: (a) đăng nhập một
  provider native trên host để auth-dir xuất hiện rồi gửi lại thao tác
  UI; (b) khai báo instance trong `config_yaml` với key hợp lệ — reconcile
  sẽ mint credential, auth-dir được discover, sau đó UI-managed CRUD hoạt
  động bình thường; (c) chờ plugin tự nhận diện thư mục (probe định kỳ
  + mỗi auth signal) rồi retry request đã bị từ chối — request không được
  replay tự động, phải gửi lại. Không cần instance Devin trùng khi đã có
  credential native và thư mục hợp lệ. Giới hạn này cũng áp cho credential
  vừa connect qua browser flow nếu auth-dir chưa từng được biết. Host
  được đề xuất cung cấp `AuthDir` ở lifecycle hook để plugin biết sớm —
  theo dõi ở lane sau, không chặn P02. Alias `smart/*` độc lập hoàn toàn
  (không cần instance nào) là phạm vi P02 — hiện chưa hỗ trợ.

## Smart routing — experimental (`routing.independent`, P02)

Cờ `routing.independent` là experimental: record `provider-hub.routing.json`
là auth-anchor duy nhất sở hữu `smart/*` khi ON. Các giới hạn đã biết (oracle
review P02, ghi nhận trung lập — leader xác nhận deviation cuối):

- **Record copy khác tên bị vô hiệu bởi canonical ownership (F3, đã sửa
  P02.1)**: host truyền `FileName` (auth.parse) và `AuthID`
  (model.for_auth/executor.*) là rel-path trong auth-dir; chỉ
  `provider-hub.routing.json` exact-match mới là record. Bản copy
  byte-identical (sig hợp lệ) ở tên khác — kể cả `sub/provider-hub.routing.json`
  do host scan đệ quy — parse `handled+disabled` với storage bị strip,
  `ModelsForAuth`/`Execute`/`ExecuteStream` reject khi AuthID khác
  canonical hoặc rỗng (fail-closed). Worker không đụng file copy;
  file lạ không bị ghi/xóa/quarantine. Giới hạn còn lại: danh tính phụ
  thuộc host điền AuthID đúng rel-path — nếu một host version tương lai
  đổi quy ước này, record canonical cũng sẽ bị coi là untrusted (fail
  closed, không phải leo thang).
- **Lớp parse-time của canonical ownership degrade trong một case cực hẹp
  (oracle P02.1 LOW)**: host truyền `FileName` ở auth.parse là rel-path
  qua đường filestore (đệ quy), nhưng là **basename** qua đường
  synthesize single-file/management. Một file copy đặt tại
  `sub/provider-hub.routing.json` nếu bị re-parse qua đường management
  sẽ có `FileName` = basename = canonical → parse enabled, storage không
  strip. **Không bypass được**: lớp consumer (AuthID) vẫn chặn vì
  `auth.ID` host gán vẫn là rel-path đúng — publish nothing, execute
  reject. Hệ quả chỉ là entry enabled cosmetic trên host auth list.
  Lưu ý management upload flatten basename nên không upload được vào
  subdir; watcher snapshot không scan subdir.
- **Storage-strip không parity cho invalid routing doc** (cosmetic):
  copy sig-valid bị strip storage khi reject, nhưng doc sig-sai/schema-sai
  vẫn trả storage nguyên — không exploit được vì mọi consumer re-verify
  sig (fail-closed) và forbidden-fields cấm credential material.
- **Disable record thủ công qua host API không bền (F5-oracle)**: nếu operator
  set `disabled` trên record qua host auth-files API, plugin rewrite theo
  desired-state ở sync pass kế tiếp (record converge về config, không về ý
  định tay). Cách đúng để tắt: tắt alias / `routing.enabled` /
  `routing.independent`.
- **Probe retire sau 30 phút (F6-oracle, thừa kế P01b)**: late-auth probe
  dừng sau `probeLifetime` — một native auth xuất hiện sau đó VÀ không có
  mutation/sync pass nào khác sẽ không đánh thức probe; record ở trạng thái
  pending tới khi restart hoặc mutation kế tiếp. Mutations, sync passes và
  AuthSave signals vẫn probe bình thường.
- **Auth-dir read-only lâu → bounded retry amplification ×3 (F4-oracle)**:
  khi auth-dir không ghi được, mỗi full pass retry tối đa 3 lần và mỗi lần
  reconcile có thể re-stamp `catalog_rev` trên credential files — churn có
  giới hạn, chỉ ảnh hưởng môi trường experimental/read-only.
- **Canonical record không verify được ownership → không bao giờ bị ghi
  đè/xóa/nhận quản lý (P05.1 F1, fail-closed)**: mỗi sync pass plugin phân
  loại trực tiếp `<auth-dir>/provider-hub.routing.json` — absent → mint;
  file hợp lệ của plugin (sig verify được, **kể cả khi host đã drop khỏi
  AuthList**) → re-sync idempotent đúng một lần (bounded: host drop dai
  dẳng không gây write loop); file tồn tại nhưng không chứng minh được là
  của plugin (JSON hỏng/rỗng, sig sai, sai schema, foreign doc — bất kể
  host còn list hay đã drop) → `conflict`/`foreign_file`, bytes bảo toàn,
  chờ operator xử lý (xem SMART_ROUTING_OPERATIONS §8 — recovery:
  backup → move file xung đột ra khỏi auth-dir → sync mint lại → verify
  chat 200 → mở traffic). Trạng thái `pending`/`record_unverified`
  (symlink kể cả dangling, directory, permission/I/O error, listed path
  không canonical) cũng không bao giờ bị ghi — chỉ hồi khi có sync event
  tiếp theo (config reload/mutation/push), **không có periodic retry**;
  dạng persistent (symlink/dir/permission) cần operator xử lý, không tự
  khỏi. Residual TOCTOU: check-write probe (Lstat identity + byte
  compare) giảm cửa sổ ghi-đè-giữa-chừng nhưng SDK không có conditional
  write — một thay đổi land sau probe và trong chính write path của host
  chỉ bị bắt ở post-save landed-verification (pass báo retryable error,
  pass kế re-classify).
- **Touch-stamp không tiêu thụ drop episode (M2)**: `touchRoutingRecord`
  (push-job refresh stamp) và mọi record write không mang republish
  intent đều không latch `RepublishDone` — chỉ write trong pass
  `hostDropped` tại recordOwn branch mới tính là re-publish của episode.
  Trước fix này, một stamp land khi `RepublishOwed` còn armed (host
  re-list giữa hai full pass sau write-fail) sẽ đốt episode budget →
  host drop kế không re-publish → `smart/*` chết tới config change kế.
- **Host co-ownership persist có thể thay thế garbage corrupt bằng record
  hợp lệ (host v8.1.40, accept-by-design)**: routing record là auth
  `plugin_owned` nhưng không `plugin_virtual` nên host persist writebacks
  theo cơ chế co-ownership (usage/model states/last_refreshed — plugin
  kiến trúc đã chấp nhận writeback tolerated). Hệ quả đo thực P05.1: nếu
  canonical bị corrupt **giữa chừng process** (host đang giữ registration
  hợp lệ cũ trong memory), một execution thành công kích host persist ghi
  lại bytes record hợp lệ đè lên garbage không-parse được — self-heal về
  `synced`. Host **không bao giờ** đè foreign bytes parse được
  (`pluginTokenStorageFileCurrent` semantic-DeepEqual skip). Liên quan:
  host cũng **retain registration cũ khi parse fail** trên incremental
  update (watcher early-return) nên `smart/*` có thể vẫn listed/chat 200
  trong process đã thấy valid record — execution correct-by-config nên
  đây là registration lag, không phải security leak; boot-time corruption
  thì không register (chat 400). Cả hai là host behavior — observation
  cho host maintainer (parse-fail nên disable thay vì retain), không
  phải plugin defect; operator cần biết conflict mid-process có thể tự
  hồi trước khi ai quan sát thấy (xem /status + log trong window).

## Native metadata từ host.model.catalog (P03)

- **`Thinking` absent vs `levels:[]` không phân biệt được** qua wire của host
  (omitempty gộp hai hình thái) — plugin treat là unknown (an toàn, không
  suy diễn unsupported); residual: nếu host dùng `{"thinking":{}}` nghĩa
  "không hỗ trợ effort", spec dương có thể fill → overclaim tạm thời.
- **Chỉ `MaxCompletionTokens` dùng cho max output**; `MaxContextLength`/
  `OutputTokenLimit`/`InputTokenLimit` bỏ qua; model budget-based
  (Thinking Min/Max không Levels) → permanent missing_data về reasoning
  intersection (fixture models devin đều dùng Levels).
- **Initial fetch race**: fetch catalog đầu tiên sau boot thường chạy trước
  khi host đăng ký xong native credential → `empty-no-credential`; catalog
  populate ở refresh kế (~4 phút theo TTL cadence 5min/80%). Trong cửa sổ
  này spec nhúng fallback phục vụ — levels vẫn đúng cho models có spec.
  Divergence modalities đã sửa tại nguồn (P04): spec nhúng giờ khai đúng
  `vision: false` cho `swe-2-flash`/`deepseek-v4-flash`/`deepseek-v4-pro`
  theo evidence host catalog v8.1.40 (text-only), nên spec fallback không
  còn quảng cáo image sai cho 3 models này; nếu host thêm model mới mà
  spec chưa có entry, modalities trong cửa sổ này là unknown (không suy
  diễn) cho tới khi runtime catalog populate.
- **Metadata recovery sau credential disable/enable theo TTL cadence**
  (~4 phút) — chậm cố ý để tránh RPC churn; chấp nhận được vì metadata
  hiếm đổi. Chat path không cần catalog cho absent-effort nên phục hồi
  phục vụ nhanh hơn nhiều.
- **Tombstone (negative đã xác minh) chết cùng slot sau 2×TTL** kể từ
  last non-empty success — nếu outage kéo dài quá cửa sổ này, negative
  data degrade uniform về spec cùng positive data. Đúng contract
  "hết hạn chuyển về nguồn còn hợp lệ": negative data cũng là dữ liệu
  đo, không bất biến vĩnh viễn qua outage không kiểm chứng.
- **Modalities advertise-only** — không có enforcement gate ở plugin:
  image payload tới alias text-only vẫn forward upstream.
- **Per-auth management surface id-only** — `/v0/management/auth-files/models`
  không mang thinking/context fields (host limitation).
- **Unsupported-callback detection** dựa vào error envelope
  `host_call_failed` + message `unsupported host callback` — host đổi
  message format sẽ misclassify thành error-rpc (re-probe có backoff,
  không sai metadata).
- **`meta_salt` trên routing record** là field volatile unsigned (cùng
  nhóm `catalog_rev`/`spec_fp`); host v8.1.40 ghi verbatim nên survive
  round-trip (đã verify). Host tương lai nếu strip unknown fields sẽ gây
  restamp mỗi pass — cần kiểm tra khi nâng host.

## SSRF guard — best-effort

- DNS resolve **một lần lúc validate** (literal IP hoặc hostname); hostname
  đổi answers sau đó (DNS rebinding) không được re-check — request path
  resolve lại qua host transport. Guard này ngăn cấu hình sai/lộ rõ ràng,
  không phải sandbox chống attacker kiểm soát DNS.
- Config-YAML path chấp nhận unresolved/private-resolve như `issue`
  (hostname nội bộ hợp lệ); management path reject — đúng chủ đích nhưng
  nghĩa là hostname chỉ-resolve-trong-mạng-host cần `allow-private-upstream`
  hoặc literal IP.
- **Redirect guard chỉ phủ `Direct` transport** — `CheckRedirect` + policy
  theo-ctx (D25) áp cho `hub-smoke`/out-of-host tooling; trên production
  `host.http.*` path, redirect-policing thuộc host và nằm ngoài tầm plugin.
- **Strict base-url validator siết hơn ở v0.1.1** — IPv4 non-canonical
  (decimal/hex/octal/short-form), userinfo, port ngoài 1–65535, numeric-junk
  host đều bị reject; một upstream hợp lệ thật hiếm khi cần các dạng này —
  viết lại dạng chuẩn (`https://1.2.3.4`) hoặc hostname.

## Usage analytics (v0.8.0)

- **Missing usage không được ước lượng** — upstream không trả object
  `usage` thì attempt ghi `usage_completeness = missing` và token = NULL.
  Tổng token trên dashboard là **lower bound**; coverage card cho biết tỷ
  lệ attempt có dữ liệu.
- **Không trộn host native usage** — `observability.usage` của
  CLIProxyAPI là host-level/in-memory và **không emit record** cho smart
  routing (nested plugin executor bị suppress trên SDK 8.1.4). Analytics
  của Provider Hub là nguồn duy nhất cho tab `Sử dụng token`; số liệu sẽ
  khác `/observability/usage` (by design).
- **Retention xóa detail, chưa có daily aggregate (MVP)** — mặc định
  90 ngày (`retention-days`); dữ liệu cũ hơn bị xóa khỏi DB, không được
  cộng dồn vào bảng tổng. Preset "Tất cả thời gian còn được lưu" bị chặn
  bởi `oldest_retained_at` (UI hiển thị mốc này).
- **Timezone bucket theo offset tại `from`** — timestamps lưu UTC; cửa
  sổ spanning DST có thể lệch ranh giới bucket 1 giờ ở các vùng có DST.
  API trả `timezone` + `granularity` đã resolve để UI hiển thị đúng.
- **Streaming usage phụ thuộc upstream** — normalizer merge last-wins
  field-wise trên mọi event có `usage`; upstream chỉ trả usage khi
  `stream_options.include_usage` (host executor đã inject cho
  openai-compat) hoặc theo contract riêng. Event không có usage giữa
  stream không reset accumulator.
- **Đổi tên alias tách lịch sử** — `virtual_model_id` là model ID client
  gọi (`smart/<alias>`); rename tạo ID mới. Xóa rồi tạo lại cùng alias →
  cùng ID → lịch sử nhập lại (by design). Row lịch sử legacy
  `<inst>/smart/<alias>` được normalize về canonical khi đọc (v0.8.0) nếu
  alias còn trong config; alias đã xóa khỏi config thì history giữ raw
  ID.
- **`db_size_bytes` chỉ tính file DB chính** (không cộng `-wal`/`-shm`);
  dung lượng thực trên đĩa lớn hơn một chút trong lúc WAL chưa
  checkpoint.
- **Target đã xóa vẫn hiện** — snapshot target/reasoning tại attempt
  start; muốn "dọn" lịch sử cũ phải chờ retention.
- **Queue đầy → drop có đếm** (`dropped_records`), UI banner cảnh báo;
  DB lỗi → `write_errors` + retry, dữ liệu có thể thiếu cho tới khi DB
  ghi được. Analytics không bao giờ làm fail inference.
- **Crash/restart** — request còn `in_progress` được đánh `interrupted`
  lúc startup; batch chưa flush (≤1s) có thể mất. Drop/flush counters
  hiển thị trong `/usage/status`.
- **DB nằm trong auth-dir** (`provider-hub.usage.db`) — backup/restore
  auth-dir là backup luôn analytics; xóa file DB không ảnh hưởng routing
  (chỉ mất lịch sử). SQLite pure-Go làm `.so` tăng ~10MB.
- **CSV cap 50k dòng/export** và range export ≤ 90 ngày — vượt → 400
  `export_too_large`/`bad_range`; dùng filter hẹp hơn hoặc chia khoảng.
- **Request history chỉ lưu metadata** — không có prompt/completion/
  tool args/results/credentials; không thể xem lại nội dung request từ
  analytics.

## Misc

- **`quota.reset` → 501**; `quota.fetch` chỉ trả flattened numeric metrics
  (không subscription/groups windows).
- **Non-stream upstream timeout 120s** — request dài hơn bị cancel phía
  plugin.
- **`refresh-interval` clamp 30s–1h** — không poll nhanh hơn 30s được.
- **`/api/show` enrich cap**: 12 calls/discovery pass, 256 lifetime per
  adapter instance — catalog rất lớn sẽ thiếu context_length cho phần đuôi.
- **Overlay `provider-hub.overlay`** chứa spec + keys cleartext của
  UI-managed instances (0600) — cùng trust domain với auth-dir.

[docs]: `research/RESEARCH-OLLAMA.md`.
