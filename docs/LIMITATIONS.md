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
