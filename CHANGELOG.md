# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.10.0] - Unreleased

> Trạng thái: ứng viên phát hành, chưa công bố.

### Added

- **Independent Smart Routing — experimental, mặc định OFF.** Chế độ
  routing mới qua cờ `routing.independent` trong config gốc của host
  (section plugin `plugins.configs.provider-hub.routing`, KHÔNG phải
  section `routing:` top-level của conductor). Khi OFF (mặc định),
  alias tiếp tục publish qua credential custom instance như các bản
  trước. Khi ON:
  - Alias `smart/*` publish qua canonical routing record
    `provider-hub.routing.json` trong auth-dir — một auth-anchor duy
    nhất do plugin sở hữu, ký HMAC domain-separated với secret ring
    `.provider-hub-secret` (0600, rotation ≤8 entries) thay vì phụ
    thuộc credential custom instance.
  - **Hỗ trợ 0 custom instance**: alias hoạt động với auth native hợp
    lệ (OAuth/API key của host) và nơi lưu credential tin cậy — không
    cần thêm instance Devin trùng lặp.
  - Bootstrap: khi chưa xác định được auth-dir (chưa có credential nào
    được ghi), record ở trạng thái chờ và tự hoàn thiện ở sync pass kế
    sau khi có credential — không cần restart.
  - Trạng thái đồng bộ hiển thị trên Hub UI (strip + banner): synced /
    syncing / conflict / pending kèm hướng dẫn xử lý.
  - **Fail-closed canonical file protection**: file tại canonical path
    không xác minh được là của plugin (JSON hỏng, sig sai, nội dung lạ)
    **không bao giờ bị plugin ghi đè/xóa/nhận quản lý** — báo
    `conflict`/`foreign_file` và chờ operator xử lý. File hợp lệ thuộc
    plugin bị host mất entry → re-sync idempotent bounded đúng một lần.
    Symlink/thư mục/không đọc được → `pending`/`record_unverified`
    (trạng thái khác với conflict), không bao giờ ghi. Cam kết trên là
    về hành vi plugin — host v8.1.x vẫn có thể giữ đăng ký cũ và ghi
    lại record theo cơ chế co-ownership của host (xem Changed); không
    có cam kết tuyệt đối ở cấp filesystem. Quy trình khôi phục: backup
    → di chuyển file xung đột ra khỏi auth-dir → sync pass mint lại →
    verify trước khi mở traffic
    ([docs/SMART_ROUTING_OPERATIONS.md](docs/SMART_ROUTING_OPERATIONS.md) §8).
  - Symlink/copy record đổi tên hoặc đặt subdir trong auth-dir inert —
    không serve model, không bị đụng.
  - Cold start: metadata catalog native có thể mất **khoảng 4 phút**
    sau boot/restart trước khi đầy đủ — con số này là quan sát trên
    fixture test (TTL cadence, không phải độ trễ cố định). Trong
    khoảng đó: model có embedded spec phù hợp vẫn resolve qua spec
    fallback; model chưa có metadata runtime/spec rơi vào
    `missing_data` tạm thời. Với alias Auto thiếu dữ liệu: request
    **bỏ effort** vẫn có thể chạy nếu target và auth sẵn sàng (theo
    mặc định upstream), còn request **gửi effort** bị từ chối 400 vì
    giao mức chưa xác minh được. Alias Fixed với mức ghim không xác
    minh được trả 409 cho tới khi metadata verify lại. Không phải mọi
    model đều có đủ metadata ngay sau TTL — model chưa từng có trong
    catalog/spec chờ tới khi runtime discovery cung cấp.
  - Cờ `independent` chỉ lấy giá trị từ YAML gốc: overlay cũ trên đĩa
    có thể còn key này (do chỉnh tay hoặc phiên bản cũ) — giá trị đó
    **bị bỏ qua**, bị loại khỏi overlay khi plugin lưu lại (strip khi
    persist, merge khôi phục giá trị base); UI không mutate cờ này.
- **Native model catalog**: khám phá metadata model native (context
  window, max output, reasoning levels, modalities) với TTL cache,
  spec fallback và writeback stamps `catalog_rev` có kiểm soát
  (idempotent, không write-loop).
- **Discovery fields cho OMP (Oh My Pi)**: `/v1/models` cho smart
  aliases emit thêm `supported_reasoning_levels` và `metadata.reasoning`
  — đã kiểm chứng trên OMP v19.9.0, client resolve đúng effort selector.
  Lưu ý: `contextWindow`, `maxTokens` và `input` cần khai explicit trong
  `models.yml` của client theo mẫu — OMP không tự nhận đủ các trường này
  qua discovery. Các field trên thuộc response chuẩn OpenAI-compatible
  nên client khác cũng đọc được, nhưng chỉ có OMP được kiểm chứng
  end-to-end trong release này.
- **`GET /routing/status` endpoint** (slim): trạng thái đồng bộ record
  nhẹ cho polling UI — không gây upstream RPC khi idle.
- **Unconfirmed credential holds** (`persist_unconfirmed`): khi overlay
  commit chưa xác nhận được độ bền (rename đã land nhưng dirsync chưa
  fsync xong), việc thu hồi quyền có hiệu lực **ngay** trong RAM —
  credential liên quan bị reject ở mọi đường dùng — còn xóa vật lý file
  credential được **hoãn** tới khi độ bền overlay được xác nhận, tránh
  mất credential trong kịch bản overlay cũ phục hồi sau mất điện.
- Mẫu cấu hình OMP đã kiểm chứng end-to-end:
  [examples/models-omp-provider-hub.yml](examples/models-omp-provider-hub.yml)
  (effort selector, fallback chains, context/maxTokens per alias,
  discovery-mode notes).

### Changed

- **Upgrade/rollback phải đối soát và áp lại thu hồi trước khi mở
  traffic**: khi nâng lên 0.10.0 hoặc hạ về ≤0.9.1, quyền của credential
  cũ thuộc chế độ kia có thể đã bị thu hồi theo ownership model mới.
  Khôi phục backup cũ **có thể làm sống lại quyền đã bị thu hồi sau
  backup** — bắt buộc đối soát và áp lại các thu hồi trước khi mở
  traffic. Lưu ý riêng khi hạ về v0.9.1: mất khả năng publish alias
  trong cấu hình **0 custom instance** (0.9.1 không có independent
  mode). Quy trình drill đầy đủ:
  [docs/SMART_ROUTING_OPERATIONS.md](docs/SMART_ROUTING_OPERATIONS.md).
- **Phân biệt rõ trách nhiệm host/plugin về file record**: host v8.1.x
  có thể giữ registration cũ sau parse fail và persist writeback
  (usage/model states) vào file plugin-owned theo cơ chế co-ownership —
  đây là hành vi host, không phải plugin ghi đè. Cam kết của plugin:
  không bao giờ tự ghi đè file không xác minh được ownership
  ([docs/LIMITATIONS.md](docs/LIMITATIONS.md) §Smart routing).

## [0.9.1] - 2026-12-29

### Fixed

- **Provider pin trùng phân đoạn đầu của model id làm mất reasoning
  metadata.** Khi target pin provider trùng đúng instance prefix của
  model id (vd provider `devin` trên `devin/swe-2-1` — UI tự điền pin
  này khi model chỉ có một provider), v0.9.0 tra embedded spec bằng
  toàn bộ model id (`devin/swe-2-1` thay vì `swe-2-1`) nên miss hoàn
  toàn: reasoning levels không resolve được, alias rơi vào
  `missing_data` (client gửi `reasoning_effort` bị 400) dù upstream
  quảng bá đầy đủ. Từ bản này pin trùng prefix là no-op đúng nghĩa —
  metadata resolve y hệt target không pin; pin foreign (provider khác
  phân đoạn đầu) giữ nguyên hành vi cũ.

### Changed

- **Spec catalog re-verify theo upstream 2026-12-29.** maxOutput hiệu
  chỉnh theo catalog live `models.router-for.me`: `swe-2-1`/
  `swe-2-1-lightning` 64000→65536, `swe-2` →128000, `swe-2-flash`
  →131072, `deepseek-v4-1-flash-1017`/`deepseek-v4-flash`/
  `deepseek-v4-pro` →384000. Context window và levels không đổi.

### Added

- Spec entry `devin/deepseek-v4-1-flash-1214` (levels `[none low high
  max]`, context 1048576, max output 384000) — model mới xuất hiện sau
  đợt verify 2026-11-27, trước đây báo `missing_data` trên mọi target
  dùng nó.

## [0.9.0] - 2026-12-29

### Added

- **Smart Routing Reasoning — giao mức reasoning của chain.** Trong chế
  độ Auto, alias `smart/<alias>` chỉ công bố các mức reasoning đã xác
  minh là được mọi target đang bật hỗ trợ (giao — intersection — các
  mức thật do provider công bố qua discovery hoặc spec phù hợp). Hệ
  thống tính lại khi danh sách target hoặc metadata thay đổi. Ba mode:
  - **`auto`** (mặc định alias mới): client gửi `reasoning_effort`
    (hoặc `reasoning.effort`) thuộc giao → forward cùng mức sau chuẩn hóa
    (trim/lowercase theo canonical form) qua mọi lần thử/fallback, kể cả
    khi chain fallback sang target khác. Mức ngoài giao → 400
    `invalid_reasoning_effort` kèm danh sách hợp lệ, trước upstream
    (0 upstream call). `reasoning_effort` vs `reasoning.effort` mâu
    thuẫn → 400 `reasoning_effort_conflict`. Auto công bố **giao đã xác
    minh** — nguồn mức là metadata runtime đã verify hoặc spec catalog
    phù hợp, không phải mọi model đều quảng bá mức (thiếu nguồn →
    `missing_data`, xem Changed).
  - **`fixed`**: alias áp một mức cố định — client bỏ trống → stamp
    mức đó; client gửi mức khác → 400. Catalog chỉ công bố đúng mức hợp
    lệ duy nhất đó. Save/create/enable alias đang bật khi state khác
    `ok` hoặc mức ngoài giao → 400 `invalid_fixed_effort` (runtime/config
    không đổi); bản nháp `enabled: false` được phép lưu để soạn trước —
    khi enable lại mà chưa hợp lệ vẫn bị chặn như trên. Runtime: state
    khác `ok` HOẶC mức đã rơi khỏi giao dù state vẫn `ok` (cấu hình lỗi
    thời sau khi metadata refresh) → 409 `fixed_effort_invalid` trước
    upstream kể cả khi client bỏ trống; tự phục hồi khi intersection
    verify lại mức đó (config đã lưu không bị xóa — admin tự sửa). Lưu
    ý vận hành: mã lỗi nội bộ có thể không xuất hiện nguyên dạng qua
    error translation của host — client thấy message/type.
  - **legacy** (suy ra, không nhập được): mode để trống + có target
    `reasoning` override → hành vi cũ nguyên vẹn (override stamp
    per-target, client effort không validate, không có giao mức cho
    client chọn — alias không quảng bá `reasoning_levels`). Edit-save
    alias legacy trong UI giữ nguyên override, không chuyển sang auto.
  - Target disabled bị **loại khỏi** giao (bật lại → giao tính lại);
    target đang cooldown vẫn **giữ trong** giao (nó sẽ hết cooldown) —
    capability không nhấp nháy theo tình trạng tạm thời. Target chưa
    đủ metadata (`missing_data`) làm giao thành chưa xác minh được:
    auto + client gửi effort → 400 (hướng dẫn bỏ trường effort); client
    bỏ trống vẫn chạy theo mặc định upstream. Target xác nhận không hỗ
    trợ reasoning không nhận shim 7 mức; target unknown nhận shim tương
    thích host. Bối cảnh: mã nguồn host (`ae3ee3be`) chứa logic strip
    `reasoning_effort` khi model không khai Thinking — shim tồn tại để
    tránh điều đó; bằng chứng runtime (H8a) chứng minh upstream nhận
    đúng effort khi shim đang bật, không có thí nghiệm đối chứng tắt shim.
  - Ví dụ (fixture đã kiểm): chain A=`deepseek-v4.1-flash` [low high
    max] + B=`minimax-m3.1-flash` [low medium high xhigh max] → giao
    **[low high max]**; thêm C=`MiniMax-M3` [low medium high] → giao
    **[low high]**; tắt C → khôi phục [low high max].
  - Chi tiết đầy đủ (compat changes, migration, rollback, giới hạn):
    `docs/SMART_ROUTING.md`; evidence nghiệm thu dev:
    `docs/SMART_ROUTING_REASONING_CLOSEOUT_RESULTS.md`. Ứng viên release
    0.9.0 được kiểm lại riêng trên artifact build từ `git archive`:
    go test 12/12 packages PASS, race 12/12 PASS 0 data race, host
    integration 20/20 assertion trên harness cách ly
    `poc/tests/reasoning_closeout_host.sh` với `.so` lấy từ đúng ZIP
    ứng viên (plugin registered `version=0.9.0` trong host log), browser
    UI 33/33 trên mock Node mirror logic — không phải backend Go thật.
    Kết quả CI 4 nền tảng không suy ra từ các chạy local này.
- **Context metadata trên `/v1/models`** (`response.intercept_after`):
  client discovery qua `/v1/models` (omp models.yml, OpenCode dynamic
  providers) giờ thấy `context_length`/`context_window` và
  `max_completion_tokens`/`max_output_tokens` thật của virtual models
  (vd 1M/64K) thay vì fallback window mặc định. Foreign entries giữ
  byte-identical. Verified trên production v8.1.4.
- **Export OpenCode: tùy chọn inline API key.** Drawer export có field
  API key optional: khi điền, config export ghi `settings.apiKey` thay
  `env` reference — không cần wire thêm env var trên host OpenCode.
  Key chỉ xử lý client-side, không gửi management API, không lưu
  (field clear khi mở lại). ⚠️ **File export chứa key phải được bảo
  vệ như secret** — không commit, không share, xóa sau khi nạp vào
  nơi an toàn. Field trống giữ hành vi env-var cũ nguyên vẹn.

### Fixed

- **`/routing` status hiển thị context policy + metadata đã resolve**:
  trước đây save alias Adaptive persist đúng nhưng management read path
  đánh rơi `context_policy` → UI render "Legacy" sai. Status giờ emit
  `context_policy`, `context_window`, `max_output` và nguồn của chúng
  per alias/target. Aggregate phụ thuộc policy: `adaptive` lấy context
  window lớn nhất và max output nhỏ nhất của chain; `safe` lấy cả hai
  theo mức nhỏ nhất (không vượt target yếu nhất); `custom` công bố đúng
  window/budget người dùng khai; alias legacy không quảng bá. Giá trị
  không xác định được report unknown/zero, không đoán. (Admission gate
  cho context policies vẫn WIP — chỉ là read path được sửa.)

### Changed — compatibility notes (so với 0.8.0)

- **Alias hiện có được suy ra là auto hoặc legacy khi nâng cấp.** Trong
  0.8.0 không có reasoning modes: client gửi `reasoning_effort` đi
  nguyên vẹn không validate. Từ 0.9.0:
  - Alias không có `reasoning` override nào → auto: effort client giờ
    bị validate theo giao; effort ngoài giao → 400 (hành vi mới so với
    passthrough của 0.8.0). Khi metadata chưa xác minh (`missing_data`)
    effort cũng bị 400 — client bỏ trống vẫn chạy mặc định upstream như
    cũ. Client nào đang gửi effort tùy ý sẽ thấy lỗi mới: retry sau khi
    discovery hoàn tất, gửi mức trong giao, hoặc bỏ trường effort.
  - Alias có `reasoning` override → legacy: hành vi 0.8.0 nguyên vẹn.
- Fixed là mode mới của 0.9.0 — chưa tồn tại trong 0.8.0: không có hành
  vi cũ để tương thích ngược ngoài việc alias fixed do người dùng tự
  tạo sau nâng cấp.

### Migration / rollback

- **Nâng cấp**: cài bản mới từ Store hoặc copy `.so` — config và auth
  files giữ nguyên, host hot-reload. Alias cũ không khai
  `reasoning-mode` và không có override nào được suy ra là **auto** —
  client của alias đó giờ bị validate effort theo giao (xem Changed).
  Alias có sẵn `reasoning` override ở target → legacy, hành vi không
  đổi.
- **Rollback về 0.8.0**: khôi phục bản cấu hình tương thích **đã sao
  lưu trước khi nâng cấp** (config.yaml + `<auth-dir>/provider-hub.overlay`
  nếu có) rồi cài lại artifact 0.8.0 qua Store `?version=0.8.0` hoặc thủ
  công. Nếu không có backup: xóa `reasoning-mode`/`fixed-effort` khỏi
  config/overlay trước khi downgrade — parser của 0.8.0 có thể bỏ qua
  field lạ nhưng hành vi đó chưa được chứng minh trên mọi đường nạp
  cấu hình, nên không dựa vào nó. Chi tiết: `docs/SMART_ROUTING.md` mục
  Migration/Rollback.

### Notes

- Verification release candidate: unit Go 536 PASS / 0 FAIL / 1 SKIP
  pre-existing (`TestVirtualMetaModalities` — capability lane chưa nối,
  không liên quan release này), race 12 packages 0 data race, host
  integration 20/20 assertion trên harness cách ly với mock upstreams
  (artifact `.so` lấy từ đúng ZIP ứng viên), browser UI 33/33 trên mock
  Node mirror logic (không phải backend Go thật). Kết quả CI 4 nền tảng
  không suy ra từ chạy local.
- Toolchain note (từ 0.8.0): CI build pin Go 1.27.x do bug quoting
  `export_file.def` của Go ≤1.26 trên Windows; go.mod floor vẫn 1.26.

## [0.8.0] - 2026-11-28

### Added

- **Smart Routing Usage Analytics — tab `Sử dụng token`.** Per-attempt
  token accounting cho mọi virtual model: input/output/cached/reasoning
  (OpenAI semantics, canonical total = input + output), request/attempt
  counts, fallback ratio, missing-usage coverage, duration. Kể cả stream
  (sniff `usage` cuối từ `host.model.stream_read` trong pump, không đổi
  bytes gửi client). Observer thuần: lỗi analytics không làm inference
  fail; `Options.Usage` nil = zero overhead; không double count
  virtual/actual.
- **Persistence**: SQLite pure-Go (`modernc.org/sqlite`) tại
  `<auth-dir>/provider-hub.usage.db` (WAL, busy_timeout, 0600) — sống
  sót restart, idempotent write (`attempt_id = request_id:index`),
  crash → `interrupted`, retention mặc định 90 ngày (async bounded
  writer + dropped-record counter + banner cảnh báo).
- **Management API** (GET-only, auth management key):
  `/usage/{status,summary,timeseries,virtual-models,models,requests,
  export}` — filter `from/to/timezone/virtual_model/target_model/
  provider/status`, cursor pagination, parameterized SQL, CSV export
  UTF-8 BOM + formula-injection guard + cap 50k rows.
- **UI**: tab `Sử dụng token` với stat cards (token/request/input/
  output + cached/reasoning/success/fallback/missing/coverage),
  stacked time-series per target model (inline SVG, no CDN), virtual ↔
  actual breakdown, request history + attempt expansion, preset date
  filters (browser timezone), auto-refresh 30s khi tab active, empty/
  partial/error states, i18n en+vi, light/dark, responsive.
- **Config** `analytics:` (optional): `enabled` (default true),
  `retention-days` (1–3650, default 90), `queue-size` (1024–65536,
  default 8192), `db-path` (default `<auth-dir>/provider-hub.usage.db`).

### Removed — breaking change

- **Legacy Virtual Model IDs.** `<instance>/smart/<alias>` không còn là
  ID virtual model; chỉ canonical `smart/<alias>` được publish và
  resolve. Request tới legacy ID coi như model thường (404 nếu upstream
  không có). Migrate client trước khi deploy — xem
  `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md`.
  - Bỏ `config.VirtualModelID`, publish legacy trên `model.for_auth`,
    nhánh resolve instance-prefixed + `model_instance_mismatch`,
    `legacy_ids`/`public_ids` legacy trong `/routing`, và section
    `ID tương thích cũ` trong Routing Card (chỉ còn canonical + Copy).
  - OpenCode export giờ sinh `smart/<alias>` /
    `cliproxy/smart/<alias>` ở mọi mode.
  - Usage Analytics normalize `<inst>/smart/<alias>` → `smart/<alias>`
    ở lớp truy vấn khi alias còn trong config (kể cả disabled): dữ liệu
    gốc không đổi, không double count, filter match cả hai dạng.
  - Actual upstream IDs `<inst>/<model>` (kể cả `<inst>/smart/x` là tên
    upstream thật) giữ nguyên.
  - 3 catalog canonical tests trước đây `t.Skip` đã bật và pass;
    `dedupeVirtualModels` trên `catalog.All` đảm bảo canonical không
    lặp per-instance trong `model.static`.
  - Fix kèm: `pushSweep` không ghi đè `disabled:true` lên file vừa
    được enable (race Sync→OnChange) và skip file của instance disabled.

### Fixed

- **Embedded layout inside CPAMC** — the plugin header no longer
  overlays charts/content and content can no longer paint above it: the
  document is locked (`html/body overflow:hidden`), `.top` is normal
  flow, and `.page` is the single scroll owner; the host-chrome offset
  is measured from the real covered band (`frameElement` geometry) with
  ResizeObserver + parent scroll/resize, so a responsive CPAMC header
  (55–80px) stays correct. The dashboard lost its `max-width:1280px`
  wrapper and now fills the whole content area on every tab; `.tswitch`
  no longer inflates the root scroll height. See
  `docs/UI_EMBED_LAYOUT.md`.

### Fixed (test harness)

- `poc/mocks`: stream trả `finish_reason:stop` trước usage chunk (host
  8.1.4 bắt finish_reason trước `[DONE]` — trước đó mọi stream mock kết
  thúc bằng error-doc giả của host).

### Notes

- **Không đăng ký `usage_plugin`/không dùng `usage.handle`**: host 8.1.4
  suppress record cho nested plugin-executor calls (smart routing) và
  record ở host-level không đủ metadata per-attempt — nguồn authoritative
  là usage trong response từng attempt (xem `docs/USAGE_ANALYTICS_RESEARCH.md`).
- WIP test files cho 2 feature chưa hoàn thành (adaptive-context router
  tests, cliproxy response-interceptor tests) được gate bằng build tag
  `wip`; `TestVirtualMetaModalities` (capability suppression) vẫn
  `t.Skip` vì capability lane chưa nối — bảo toàn code, không liên quan
  release này (chi tiết `docs/USAGE_ANALYTICS_TEST_REPORT.md`).

## [0.7.1] - 2026-11-27

### Fixed

- **OpenCode export drawer Base URL is now prefilled from the CPAMC
  session.** CPAMC persists `apiBase` in the same obfuscated
  `localStorage["cli-proxy-auth"]` blob the UI already decodes for the
  management key (`apiBase` is stored even without "Remember password").
  The drawer now uses `ph_oc_pref.base || cpamcApiBase() || ""`, so the
  URL shown in CPAMC's "Trạng thái kết nối" card (e.g.
  `https://cliproxyapi.vuhuynh.top`) is filled automatically; the field
  remains editable, and the backend still normalizes `/v1` once.
- Restored the OpenCode export drawer and the `GET /routing/opencode`
  endpoint (`internal/core/opencode.go`) that were lost from the working
  tree after the 0.7.0 build. Output is byte-for-byte parity with the
  0.7.0 binary for the same alias/base URL (verified on the PoC host).

## [0.4.1] - 2026-11-27

### Fixed

- **"Import from CPAMC session" / auto-connect fails on current CPAMC**
  (`enc::v2::`). CPAMC changed its `localStorage["cli-proxy-auth"]`
  obfuscation from `enc::v1::` (XOR salt `…|host|UA`) to `enc::v2::`
  (XOR salt `…|host`) on 2026-11-24. The decoder only recognized v1, so
  the persisted login was reported as "no persisted CPAMC session" even
  though CPAMC was logged in with "Remember password".
  `cpamcDecode()` now handles both prefixes (v2 current, v1 legacy);
  same-origin only, no other storage keys read, key still scoped to the
  tab's `sessionStorage`.
- Regression coverage: `poc/tests/ui_cpamc_decode.mjs` extracts the
  real decoder from `app.js` and checks v2/v1/negative cases;
  `TestUIAutoConnectDiscipline` requires both prefixes. E2E Playwright
  on the PoC host: v2 and v1 persisted sessions both auto-connect.

## [0.4.0] - 2026-11-27

### Changed — Management UI redesign (CPAMC visual language)

- **Design system**: warm-neutral palette, 3 theme (`light`, `white`,
  `dark`) đồng bộ parent `data-theme` qua `MutationObserver`; token
  spacing/typography/radius/elevation/z-index; WCAG AA cho toàn bộ text
  và control (light theme sửa 4 cặp contrast fail của baseline).
- **Shell**: header gọn với conn pill thật từ API, segmented tabs
  providers/routing (persist `sessionStorage`), page header theo ngữ
  cảnh, toast top-center dưới chrome đang hiển thị.
- **Providers dashboard**: toolbar search/filter chips, grid auto-fill
  co giãn 300–320px, card/list view (persist), menu trong layer stack,
  empty/skeleton/`aria-busy`, status Active/Stale/Error/Disabled/
  Unknown đúng semantics; card/list hiển thị identity dạng wrap (không
  cắt dữ liệu).
- **Provider drawer**: sheet 2 cột desktop / full-width mobile, sticky
  header/footer, chỉ body scroll; tab segmented (6 tab CC, 5 tab
  non-CC); Overview def-list + account card; Models search/count/copy;
  Keys masked/copy/add; Quota `.qbar`; Settings dirty guard; Account
  connect lifecycle giữ nguyên contract.
- **Routing dashboard**: alias card = **priority chain** (priority dot +
  connector + per-target status dot/pill: Available/Cooldown/Quota/
  Recovering/Unknown/Disabled), status pill + toggle optimistic rollback,
  copy public ID, overflow menu, master switch với note/pill Tạm dừng,
  public IDs `<details>` persist per alias; events responsive, reason
  humanized (JSON → message, raw giữ ở title), event/status label không
  trùng lặp.
- **Virtual model drawer**: General/Targets/Advanced, model datalist +
  clear, provider select + autofill, reasoning chỉ bật khi model
  definition khai báo, move/remove/add target, validation đầy đủ +
  first-invalid focus, dirty guard, edit prefill + alias immutable.
- **States/a11y**: `aria-busy` grid/summary/routing/quota, focus
  restore qua poll rebuild (`data-fid`), menu `aria-controls` + pause
  poll khi menu mở, touch targets ≥40px, tablist 3×2 sticky ≤639,
  announce save/refresh/connect/routing toggle, 0 overflow
  360–1920.
- **i18n**: EN + VI parity **401/401** key, 0 placeholder mismatch;
  thuật ngữ kỹ thuật/brand giữ nguyên.
- **Hardening (oracle P2)**: public-ID disclosure state persist theo
  alias, prune cache khi xóa alias, focus restore trên mọi nhánh
  render, bỏ announce trùng ở conn pill, observer `html lang` re-render
  drawer đang mở.

### Verification (host CLIProxyAPI **v8.1.4**, staging PoC)

- `go test ./...` PASS; `go test -race ./...` PASS; `go vet ./...` PASS;
  `node --check app.js` PASS; CSP guards sạch (`</script`, `</style`,
  `localStorage.setItem` = 0 trong assets).
- Visual QA: **108 PNG** final matrix (providers/routing/drawers/states
  × light/white/dark × 1440/768/390 + 1024/360), **41/41 Playwright
  checks**, 0 overflowX, 0 pageerror/console-error; before/after trong
  `artifacts/ui-redesign/` (gitignored).
- Routing suites: `routing_poc.sh` **15/15**, `routing_phase2.sh`
  **11/11**, `routing_mgmt.sh` **14/14**; `integration.sh` **104 pass /
  1 fail / 1 skip** — T6 streaming flake + T17m1 `cc-pause` fixture
  stateful, cả hai không đổi bởi redesign (không có thay đổi Go/API).
- Không đổi endpoint/payload/persistence format/public model IDs/auth
  contract.

### Known limits

- Banner "Attention needed" là text backend `/status issues` — không
  dịch client-side.
- Public IDs khi routing paused dùng last-known cache client-side
  (`sessionStorage["provider-hub-pubids"]`, không ghi `localStorage`).
- T6/T17m1 trong `integration.sh` là flake/fixture pre-existing của
  PoC harness, không phải regression UI.
- RC chỉ deploy staging; production deploy ngoài scope task này.

## [0.3.0] - 2026-11-26

### Added — Smart Model Routing (phương án B: 1 plugin, `model.for_auth`)

- **Virtual model aliases** `<instance>/smart/<alias>` publish trên
  `/v1/models` dưới mọi credential provider-hub; request tới alias đi theo
  target list theo **thứ tự ưu tiên** qua `host.model.execute{,_stream}`
  (conductor native: credential selection, per-auth cooldown, quota — không
  tự gọi upstream, không round-robin, không giới hạn targets).
- **Fallback an toàn**: chỉ trước khi output commit ra client — kể cả khi
  upstream trả 200 rồi chunk đầu là `{"error":…}` hoặc stream rỗng; sau
  commit stream đóng sạch, không replay.
- **Cooldown `(provider|model)` shared** giữa aliases + exponential backoff
  `max(retry_after, min(30s<<failures, 300s))` + **half-open probe
  single-flight** (CAS — concurrent requests chỉ tạo 1 probe) +
  **quota gate** `host.auth.list.next_retry_after` tại expiry (fail-open).
- **`targets[].reasoning`** → `reasoning_effort`; catalog khai `Thinking`
  cho alias (bắt buộc — host strip effort cho model không khai Thinking).
  `targets[].provider` → `forced_provider`.
- **Typed `HostError`** từ bridge (`code/http_status/retryable/
  retry_after_seconds`) thay `fmt.Errorf` — nền của error classification.
- **Config** `routing.virtual-models` + validation (charset, collision,
  no nested alias) + **overlay `routing:` persist** — mgmt writes sống qua
  restart/reconfigure.
- **Management API**: `GET|PUT /routing`, `POST|PUT|DELETE /routing/aliases`
  (+ live state, history ring 256, `stream_reads` counter).
- **Management UI**: tab hub-level **Routing** — toggle, alias cards với
  live cooldown/probing/failures, targets editor, recent events, i18n en+vi.
- Router history ring 256 in-memory; `Prune()` khi reconfigure; in-flight
  giữ snapshot config (hot-reload không gián đoạn).

### Verification (host CLIProxyAPI **v8.1.4** — khớp production)

- PoC suites: `routing_poc.sh` **15/15**, `routing_phase2.sh` **11/11**,
  `routing_mgmt.sh` **14/14**; `go test -race ./...` PASS; regression
  `integration.sh` 104/106 (2 fail = fixture stateful pre-existing).
- Gates: **không double-count usage** trên nested exec; `stream_read`
  ~6 reads/stream (blocking, không busy-poll).

### Known limits

- `Retry-After` không qua error envelope → cooldown floor 30s (dùng
  `host.auth.list.next_retry_after` khi có).
- `reasoning_effort` trên target native (non-openai-compat) chưa verify.
- Deferred: `auth_id` pinning, per-target `exit_protocol`, `reset_cooldown`
  admin endpoint, persistent history.

## [0.2.4] - 2026-10-21

### Fixed

- Drawer chi tiết: hàng tabs không còn scrollbar ngang thừa khi tabs vừa
  khung — `.tab` giờ co + ellipsis; scrollbar dọc `.drawer-body` mảnh theo
  theme (`--border-primary`, track transparent) thay bản mặc định.

## [0.2.3] - 2026-10-21

### Fixed

- **`no_plan` trên tài khoản Command Code Go** — root cause live-verified:
  subscription thật trả `planId: "individual-go-v1"` (SKU mới, cùng pattern
  pro→pro-v1 của reference issue #162) không có trong alias table. Thêm
  `individual-go-v1`→`go` vào cả hai bảng `ccPlanAliases` kèm provenance.
- **Plan không còn bị chặn bởi billing chain đầy đủ**: interface
  `PlanReporter` mới — plan chain riêng `whoami → subscriptions → credits`
  (fallback), `usage/summary` không bao giờ chặn resolve plan; per-leg
  timeouts trong budget 30s thay cho cap 10s có thể cắt một subscriptions
  leg ~7s. `whoami`-ok cache org scope per credential, `whoami`-fail retry
  (reference #245).
- **Error taxonomy thay `no_plan` chung chung**: `account` view có
  `billing_status` (`ok|timeout|unauthorized|forbidden|rate_limited|
  unavailable|error`), `plan_status` (`verified|stale|missing|unknown`),
  `plan_error` + `plan_error_detail` — phân biệt subscription thiếu /
  không active / planId lạ / lỗi mạng / credential bị từ chối.
- **Cache plan trung thực hơn**: success TTL 60s / failure TTL 15s (lỗi
  không đậu 1 phút), single-flight giữ nguyên; cache per-credential evict
  qua `CredentialInvalidator` trên mọi removal path + lazy bound 30 phút
  (không leak khi rotate/xoá credential). Fetch plan chạy detached để
  client-cancel không poison cache cho waiter khác.

### Added

- `POST /instances/plan-refresh?id=` — force-refresh plan của một instance
  commandcode (invalidate plan cache + balance cache adapter rồi resolve
  lại), adapter-gated, idempotent, trả account view mới nhất.
- UI: nút **Kiểm tra kết nối** gọi plan-refresh thật (không chỉ đọc
  connect-status); lỗi plan hiển thị tiếng Việt theo nguyên nhân thay vì
  mã kỹ thuật; plan stale gắn nhãn "(lần xác minh trước)"; pin
  `plan:` trong config hiển thị "Gói cấu hình … (chưa xác minh)".

### Verification

- POC fixtures nay là shape THẬT của billing API (subscriptions
  `data.planId:"individual-go-v1"`, credits không `planId`, whoami
  `org:null`) — T17 assert `plan=="go"` trên planId thật; đây là
  regression test bắt được đúng bug này.

## [0.2.2] - 2026-10-21

### Added

- `POST /instances/connect-cancel?id=` — server-side abort của browser
  connect session: listener loopback đóng ngay (port free, TTL timer
  stop), idempotent, không đụng credential.

### Fixed

- Nút **Hủy** trong connect flow giờ huỷ cả session backend — trước đây
  chỉ dừng poll client, `connect_state:"waiting"` treo hết 5 phút và
  account card hiển thị "Đang chờ đăng nhập…" sau khi đã hủy.
- Cancel guard thắng cả race POST-connect in-flight (UI).

## [0.2.1] - 2026-10-21

Hotfix — Command Code account view trên production host.

### Fixed

- **Host canonicalizes credential docs**: `host.auth.save` trên CLIProxyAPI
  thật drop mọi field ngoài canonical schema → `cc_plan`/`cc_user_name`/
  `cc_connected_at` trong auth file bị xoá ngay lúc save (unit/POC không
  thấy vì fake host ghi raw JSON). Connect metadata giờ nằm trong sidecar
  `provider-hub.ccmeta-<fp>` (non-.json, invisible to watcher + sweeps).
- **`account.connected` cho minted credentials**: view chỉ đếm file
  unsigned ad-hoc → instance có key trong config (signed credential) bị
  báo "chưa kết nối" dù calls chạy được. Giờ `connected` = mọi accepted
  credential + `credential_source` (`"connect"`/`"config"`).
- **Plan live-fetch**: `cc_plan` không còn là chữa cháy lúc connect —
  `ccPlanFor` fetch qua Balancer với single-flight 60s, meta sidecar làm
  fallback (`plan_stale`); configured-key instances cũng lấy được plan.
- **Plan flicker + GC races**: mọi path (cache-fail, waiters, fetch-fail)
  qua một resolve point; ccmeta sweep fail-closed — lỗi `AuthList`/read
  transient không xoá meta.
- `disconnect` trên instance chỉ có configured key → `404
  no_adhoc_credential` nói rõ lý do thay 404 trần.

## [0.2.0] - 2026-10-21

New adapter: **Command Code** (`commandcode`) — `api.commandcode.ai`,
API-key credential (`user_...`), ported from the verified
`opencode-cmd-provider` reference (MIT, community plugin).
**No breaking changes** — existing adapters unchanged.

### Added

- **Adapter `commandcode`**: dual upstream transport — Provider API
  (`/provider/v1/messages` Anthropic dialect for `claude-*`,
  `/provider/v1/chat/completions` for others) and legacy gateway
  `POST /alpha/generate` (required for Go plan). Sticky transport flip on
  403 `upgrade_required`; `plan:"go"` instance pin selects legacy
  upfront; legacy 403 = fatal version-gate (never flips back).
- **96-model embedded catalog** generated from `command-code@1.86.3`
  (npm dist-tags.latest; self-contained `scripts/cccatalog/` pipeline —
  `refresh.sh` re-fetches registry→unpkg when upstream bumps).
  `ccCompatVersion` is a single pinned const tracking the CLI the wire
  format targets.
- **Three SSE codecs** (legacy CC `text-*`/`finish`/`abort`, OpenAI
  deltas incl. non-terminal usage-only chunks, Anthropic
  `content_block_*`/`message_stop`); `pause_turn` continuation ≤5
  (legacy byte-identical re-POST; provider appended turn with
  reasoning/thinking metadata preserved); retry classification per
  reference (`Retry-After` honored, window-limit 429s fatal);
  tool JSON-schema normalization; image data-URL inputs gated on
  catalog modalities; `zdr` opt-in header.
- **Browser connect flow**: `POST instances/connect?id=` spins a
  one-shot loopback listener (127.0.0.1:5959+10, state-checked, 5min
  cap); studio callback persists an ad-hoc credential via `TrustAdHoc`,
  publishes `model.for_auth`, bumps `catalog_rev`. `POST .../disconnect`
  deletes only provably-ad-hoc cc credentials (IsOurs + cross-instance
  KeySet guards); `GET .../connect-status` drives the UI poll.
  Manual `user_...` key entry still works via normal instance keys.
- **`inst.account`** view block: connected/plan/identity(masked)/
  key_masked/connect_state — plan resolved through the billing chain.
- **Balancer + Normalizer + UsageReporter + Invalidator**:
  `whoami?limits=1` → `billing/subscriptions` + `billing/credits` +
  `usage/summary` (orgId-scoped, per-leg degrade, 1min cache,
  Retry-After-aware) → existing `NormalizedBalance`/`UsageStats` →
  quota tab works unchanged.
- **Provider Manager UI**: Command Code adapter card + create form
  (optional `user_...` key), "Tài khoản" tab with connect flow
  (authorize_url → new tab, poll connect-status honoring expires_at),
  connected card (plan/identity/key_masked), disconnect confirm,
  disabled-state handling. i18n en+vi parity.

### Fixed

- `upstream.Stream` now exposes `Headers()` — host ABI v8.0.35 already
  sent headers on `do_stream`; `Retry-After` on failed stream opens is
  finally honored (previously dead code path).
- `Service.Stop` finishes pending connect sessions — no loopback
  listener leak.
- `poc/run_poc.sh`: `flock` serialization + clean `runtime/` wipe —
  stale auth/plugins from parallel runs caused false failures.

### Security

- Connect listener binds 127.0.0.1 only; state required; 64KB body cap;
  `user_*` key-shape check; no tokens in logs/responses/URLs.
- Disconnect can never remove config-keyed or foreign-claimed files
  (adapter-gated to `commandcode`).

## [0.1.7] - 2026-10-21

Reset-countdown precision + honest "models used this quota week" section.
**No breaking changes** — additive fields only.

### Fixed

- **Reset countdown rounding**: `resets_at` deltas were `Math.round`-ed —
  "4 ngày 19 giờ" rendered as "~5 ngày" while Ollama's dashboard said ~4
  days. Countdown is now floored, computed against server `served_at`
  (client clock skew no longer distorts it), and renders compound units:
  "4 ngày 19 giờ" / "2 giờ 59 phút" / "45 phút".

### Added

- **`served_at`** on every instance view (RFC3339 UTC) — reference clock
  for countdowns.
- **`usage.weekly`** (derived): per-bucket `groups` are now parsed, and
  when `normalized.weekly.resets_at` is present the backend sums
  in-window buckets (`resets_at − 7d` start — inferred, flagged
  `assumed_start`; `approximate` when the boundary isn't day-aligned).
  UI shows it first as "Models used this quota week" with the derived-
  window caveat, then the trailing-7d block relabeled "Last 7 days
  activity" — historical totals are never presented as the quota week.
  Verified live: window Oct 19–26 → 21 requests (beam 18 +
  deepseek-v4.1-flash:1017 3) vs trailing-7d 115 — the dashboard's "3"
  counts the in-window portion only for that model; `beam` is a real
  model (Reflection Beam) so its 18 in-window requests are kept, not
  forced to match.

## [0.1.6] - 2026-10-21

Ollama Cloud quota & usage dashboard — fixes the "Không có dữ liệu hạn
mức" root cause (verified: fetch succeeded, but the nested real
`/api/balance` document never matched the UI's flat-key parser) and adds
per-model usage stats. **No breaking changes** — ABI `schema_version: 6`,
plugin id, config schema, auth/overlay/secret formats, every existing
endpoint unchanged; `quota.<key>` entries only gain fields.

### Added

- **Normalized quota DTO** (`BalanceNormalizer` optional adapter
  interface): `quota.<masked>.normalized` carries
  `session{remaining_percent,used_percent,resets_at?}` /
  `weekly{…}` (legacy plans) and `credits{allowance_usd,balance_usd,
  used_usd,period_from,period_until}` (credits plans) plus
  `purchased{balance_usd}` — absent fields omitted, real zeros kept.
- **Usage stats** (`UsageReporter` optional interface):
  `quota.<masked>.usage` from `GET /api/usage?range=7d&group_by=model`
  (verified official API): `request_count`, `groups[]` per-model counts,
  `buckets[]` daily trend; token/USD fields appear only when the plan
  reports them. Account-scoped — rendered per credential, never summed.
  `usage_error` isolates usage failures from balance state.
- **UI Quota tab** becomes a real dashboard: used-percentage progress
  bars (the old bar painted *remaining* — fixed), reset countdowns from
  `resets_at`, credits window with period, purchased `$0.00` renders
  verbatim, "Models used this week" list + daily request strip; distinct
  skeleton/error/stale/unsupported/empty states; pre-0.1.6 backends still
  render via the legacy flat path.

### Changed

- 429 `Retry-After` honored: balance/usage error-cache TTL extends to the
  advertised delay (cap 5m) instead of the default 1m.
- Mock upstream emits the real nested balance shape + `/api/usage`
  (tests updated — the old flat fixture was reproducing our own bug).

## [0.1.5] - 2026-10-20

UI v2.1: polish & UX hardening — fixes the toolbar overlap when embedded
in CPAMC, classifies diagnostic severity so expected behaviors stop
warning, and hardens API-keys/quota UX. **No breaking changes** — ABI
`schema_version: 6`, plugin id, config schema, auth/overlay/secret
formats, and every existing Management API endpoint unchanged.

### Added

- **Issue severity**: `/status.issues[]` items may carry
  `level: "info"`. Expected behaviors are info — `no models configured;
  instance publishes the adapter's discovered catalog` and the
  refresh-interval clamp note. Absent `level` = warn (JSON shape of all
  existing issues byte-identical). UI renders warn/error in the banner
  and info as quiet per-instance notes in the drawer's Advanced group.
- **API**: `POST /instances/quota?id=` — force-refreshes the instance's
  balance data: invalidates the adapter's per-credential balance cache
  (`BalanceInvalidator` optional adapter interface) and returns the fresh
  instance view. Works on disabled instances (the credential still has a
  balance worth reading); the plain `/instances` view stays
  adapter-TTL-cached (1 min) so it never spams upstream.

### Changed

- **Toolbar overlap fix (P0)**: CPAMC renders the plugin iframe at
  `y:0` full-viewport behind its own `header.main-header`
  (`position:fixed`, 80px, z-1001) — the UI now measures the host chrome
  at runtime (same-origin `parent.document`, `header.main-header` →
  `header` fallback, `0` standalone/cross-origin) and offsets every
  top-anchored layer by `--chrome-top`; when framed, the duplicated
  lang/theme buttons hide (parent syncs both live) while Disconnect,
  Refresh and Add Provider stay.
- **Drawer**: header simplified (icon + name + id + status + one clear
  close button), tabs bar sticky inside the single body scroll,
  Overview regrouped into Overview/Connection/Advanced groups.
- **API Keys tab**: per-key ops are primary (masked identity, delete +
  confirm, add-key input with busy state and draft-preserving re-render);
  Replace-all-keys moved into a collapsed danger zone with explicit
  warning + confirmation; `auth_file` demoted to secondary text.
- **Quota tab**: distinct unsupported/loading/error/empty states,
  "Refresh quota" button wired to the new endpoint (404 → `GET
  /instances` fallback), per-key error boxes with retry, client-side
  fetched-at label (no fake timestamps, no summing across keys).
- **Models tab**: clearer search, consistent copy feedback, long-name
  wrapping, no invented capabilities (context length only when the API
  reports it).
- vi/en copy pass (parity 196/196), 4/8/12/16/24/32 spacing scale,
  dashboard grid cap, mobile fixes.

### Security

- Unchanged invariants: same localStorage read whitelist, no storage
  writes, no postMessage, no external URLs, all server strings escaped;
  parent-DOM access is read-only measurement inside try/catch.

## [0.1.4] - 2026-10-20

UI V2: full redesign of the embedded Provider Manager + per-key
management endpoints. **No breaking changes** — ABI `schema_version: 6`,
plugin id, config schema, auth/overlay/secret formats, and every existing
Management API endpoint unchanged.

### Added

- **UI V2** (`internal/management/assets/{index.html,app.css,app.js}`,
  go:embed, composed into the same single self-contained page; CSP
  unchanged): dashboard summary cards (providers/active/models/keys),
  provider cards with search + status filter chips and `⋯` menus,
  side-drawer Add Provider with per-adapter smart forms and masked
  multi-key inputs, Provider Detail drawer with five tabs
  (Overview/Models/API Keys/Quota/Settings), toasts + confirm modals.
- **i18n + theme sync**: vi/en dictionary (auto-detects CPAMC
  `cli-proxy-language`, parent `<html lang>`, navigator; manual toggle),
  dark/light follows CPAMC `data-theme` live via MutationObserver with
  `prefers-color-scheme` fallback and per-session manual override.
- **API**: `POST /instances/keys?id=` `{keys:[…]}` appends + dedupes
  keys (per-key add — the client never sees raw keys so it cannot rebuild
  the list safely for PUT); `DELETE /instances/keys?id=&index=N` removes
  one key (`bad_index` → 400, `last_key` → 409). Instance view now always
  emits `refresh_interval`.
- **A11y/responsive**: WCAG AA contrast, focus trap + restore for
  drawers/modals/menus, roving-tabindex tabs, aria-live toasts, Esc
  handling, reduced-motion honored, mobile ≤640px full-screen drawer.

### Changed

- UI source split from inline `uiHTML` template in `ui.go` to embedded
  assets composed at init (marker swap); contract tests assert on the
  composed output.
- Disabled instances no longer offer Refresh in the UI (server returns
  409); key removal re-resolves index by `auth_file` before DELETE to
  avoid stale-index deletes.

### Security

- Unchanged invariants verified by contract tests: only
  `cli-proxy-auth`/`isLoggedIn`/`cli-proxy-language` localStorage reads,
  no localStorage writes, no postMessage, no keys in URLs/logs; all
  server strings escaped; `</script>`/`</style>` injection guards on
  embedded assets.

## [0.1.3] - 2026-10-20

Seamless CPAMC authentication for the Provider Manager UI (Option C —
same-origin session reuse) + a real hot-reload credential-registration
fix found on production. **No breaking changes** — ABI `schema_version: 6`,
plugin id, config schema, auth/overlay/secret formats unchanged.

### Added

- **Auto-connect (CPAMC session reuse)**: when the UI runs inside CPAMC's
  plugin-resource iframe (same origin) it decodes CPAMC's own persisted
  `localStorage["cli-proxy-auth"]` blob (`enc::v1::` — base64 + XOR keyed
  by salt `cli-proxy-api-webui::secure-storage|host|UA`) and reuses the
  remembered management key. Provider Manager opens directly — no key
  entry, no Connect click. Only the two named keys are ever read; no
  storage enumeration; the key stays in this tab's sessionStorage and
  never enters URLs/logs/fetch payloads.
- **Session lifecycle**: `CPAMC session` badge; a 3s watcher detects
  logout/session end (CPAMC clears its keys) and disconnects cleanly —
  no retry loop; manual keys are unaffected. 401s behave as before.
- **UI states**: Connecting (spinner, no flicker) → authenticated app →
  clear auth-failed message + Retry + manual fallback. The explicit
  "Import from CPAMC session" button and manual entry remain.

### Fixed

- **Hot-reload credential gap**: `catalog_rev` push counter restarted at
  0 on every plugin reload, so the first post-reload catalog push could
  re-stamp a file with the SAME `catalog_rev` — an unchanged hash the
  host watcher dedupes, silently skipping the re-registration event that
  restores auth/model registrations after a versioned `.so` swap.
  `catalogRev` is now seeded with the process clock. Verified live:
  `0.1.3→0.1.4-test→0.1.3` hot swaps retract then self-restore all 23
  models (~8s — the residual window is upstream-discovery latency, not
  a regression).

### Notes

- Auto-connect needs CPAMC login **with "Remember password"** — the only
  form in which CPAMC persists the key client-side. Non-remembered
  sessions (key kept in memory only) fall back to the manual form;
  seamless reuse there would require a CPAMC-side change (Option B
  bridge), deliberately not implemented.
- CPAMC internals (`cli-proxy-auth`/`isLoggedIn`, `enc::v1::`) are
  unversioned; if CPAMC changes them the decode fails closed to the
  manual form. Verified against CPAMC shipped with CLIProxyAPI v8.0.35.

## [0.1.2] - 2026-10-20

Model discovery primary source, protocol-compat regression coverage and
staging verification. **No breaking changes** — ABI `schema_version: 6`,
plugin id, config schema, auth/overlay/secret formats unchanged.

### Changed

- **`ollamacloud` discovery** (D30): primary source is now
  `GET {base}/v1/models` — live-verified to return the same 23 canonical
  IDs as `/api/tags` names. IDs are used **verbatim** (no `:cloud`/`-cloud`
  suffix synthesis). `/api/tags` remains the capability/digest metadata
  source and the automatic fallback when `/v1/models` errors or returns
  an empty list; `/api/show` enrichment unchanged.

### Added

- Integration T13c1–c4: real checks for `/v1/messages` (Anthropic, stream
  + non-stream) and `/v1/responses` (OpenAI Responses, stream + non-stream)
  — previously skipped; host v8.0.35 serves both via translators.
- Integration T16a–d: `/v1/models` primary + tags fallback, verbatim IDs,
  model removal retraction, catalog_rev push.
- `poc/tests/live_protocol.sh`: fail-closed 3-request live probe of
  `/v1/messages` + `/v1/responses` against real Ollama Cloud
  (**live-verified 6/6 PASS**: Anthropic SSE events, reasoning
  content_blocks, `object=response`, `output_text.delta`).
- `poc/tests/staging.sh`: 12 staging checks — fresh install, persisted
  credentials across restart, upgrade/rollback between .so versions,
  credential deletion, SSRF/UI/401, disabled-across-restart
  (**12/12 PASS**); report `docs/PHASE3_STAGING.md`.

## [0.1.1] - 2026-10-20 (re-spun after live Ollama validation)

Phase 2 hardening release: security audit fixes (lanes B1/B2/B3) and
stability fixes (lanes E/F) from the Phase 2 program. **No breaking
changes** — config schema, plugin ABI (`schema_version: 6`), auth-file
format, overlay and secret ring are unchanged; all new validations are
additive and only reject input that was previously malformed or unsafe.
Configs that relied on the previously-accepted invalid shapes will now be
rejected — see `docs/UPGRADE.md` for the exact cases and remedies.

### Fixed (post-live-validation)

- **Shared upstream key across instances silently never minted**
  (`internal/core/authflow.go`): `reconcileAuths` indexed its keeper set by
  raw key only, so a second instance reusing the same upstream key
  material was skipped at mint time — the instance published models
  plugin-side but had no host auth (requests → `unknown provider`).
  Found by live Ollama Cloud validation; keeper now keys on
  `(instance, key)`. Regression: `TestSharedKeyAcrossInstancesMintsEach`.

### Verified on live Ollama Cloud (2026-10-20)

Direct harness 11/11 PASS + through-plugin checks on real
`https://ollama.com`: discovery (22 models), chat/stream (usage chunk,
`delta.reasoning`), tool calling (`arguments` string, `call_*` ids),
vision base64, `quota.fetch` → `/api/balance` (`remaining_percent` shape),
management delete retract. See `docs/OLLAMA_CLOUD_LIVE_TESTS.md`.

### Security

Phase 2 hardening release: security audit fixes (lanes B1/B2/B3) and
stability fixes (lanes E/F) from the Phase 2 program. **No breaking
changes** — config schema, plugin ABI (`schema_version: 6`), auth-file
format, overlay and secret ring are unchanged; all new validations are
additive and only reject input that was previously malformed or unsafe.
Configs that relied on the previously-accepted invalid shapes will now be
rejected — see `docs/UPGRADE.md` for the exact cases and remedies.

### Security

- **SSRF matrix** (`internal/core/config`): `ValidateUpstreamURL` now
  rejects userinfo (`u:p@`), out-of-range ports, and every non-canonical
  IPv4 spelling — decimal (`2130706433`), hex (`0x7f000001`), octal
  (`0177.0.0.1`), short-form (`127.1`) — via `parseIPv4Loose`;
  numeric-looking junk (`999.1`, `0xzz`, `1.2.3.4.5`) is refused instead of
  falling through to DNS; trailing dots are trimmed before classification;
  `isPublicIP` additionally covers `192.0.0.0/24`, Teredo `2001::/23` and
  6to4 `2002::/16`; hostnames resolve with a 3s timeout and **every**
  A/AAAA answer must be public on the strict (management) path. 42 hostile
  base-URL integration cases all return 400 (T15a).
- **Redirect guard** — the `Direct` transport (`hub-smoke` / out-of-host
  tooling) now runs `CheckRedirect` on every hop (unless the caller set its
  own): each target must pass `ValidateUpstreamURL` with the per-request
  `allow-private-upstream` policy carried via `WithAllowPrivate(ctx)` —
  closes "public base-url → 302 → link-local/private". Redirects capped at
  10. The production `host.http.*` transport's redirect policy belongs to
  the host and is out of plugin scope (documented).
- **Credential lifecycle** — `ModelsForAuth` returns zero models for
  disabled or deleted instances (orphan credentials publish nothing);
  `reconcileAuths` prunes corrupt files that sit under plugin-minted names
  (`provider-hub-*-<10hex>.json`) so a valid credential is re-minted, while
  foreign non-minted files are never deleted; `validateInstanceID` requires
  ≥1 alphanumeric (rejects `..`, `._-`, `a%2Fb` path-traversal shapes)
  before charset checks.
- **Management API hardening** — create-instance id policy tightened to
  `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` (stricter than the config charset);
  reference ids (`?id=`/body) use `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`;
  `keys[]` entries must be non-empty after trim, ≤512 chars, ≤64 entries
  (previously empty keys were silently dropped → applied keyset differed
  from the submitted spec); `models`/`exclude` capped at 512×256 chars;
  JSON bodies now reject trailing data; a non-empty but malformed body on
  id-taking routes returns `invalid_body` instead of being ignored; a PUT
  patch with no mutable field returns `empty_patch` (previously could
  silently convert a config-owned instance to UI-managed — the overlay
  contamination bug); generic (non-structured) errors are sanitized to
  "internal error" instead of echoing internals.
- **Provider Manager UI** — `X-Content-Type-Options: nosniff`,
  `Referrer-Policy: no-referrer`, `Cache-Control: no-store` on `/ui` (and
  `nosniff`+`no-store` on every JSON response); `Content-Security-Policy`
  including `frame-ancestors 'self'` plus `X-Frame-Options: SAMEORIGIN`
  (clickjacking); `esc()` now also escapes `'`; the management key is no
  longer auto-probed from CPAMC `localStorage` at boot — importing it is an
  opt-in click ("Import from CPAMC session"), keys stay in per-tab
  `sessionStorage`.
- **Auth surface** — file permissions verified: minted auth files,
  `.provider-hub-secret`, `provider-hub.overlay` all 0600 (T15d); error
  envelopes carry the `provider-hub:` prefix and never leak raw keys or
  upstream bodies.

### Fixed

- **2xx + empty upstream body** forwarded as a fake success → now a
  `502 upstream_error` (non-retryable) naming the base-url and model
  (BUG-E1).
- **Malformed/truncated SSE silently closed as success** — unparseable or
  unterminated frames and clean-EOF leftover fragments are now forwarded
  verbatim (observability) followed by an error document and
  `finish(error)`; never silent-success on corrupt data (BUG-E2).
- **Scalar `/api/balance` documents accepted as balance** — `fetchBalance`
  now requires the probe to be a JSON object/array; scalars
  (`"error"`, `42`), malformed, empty and 4xx/5xx bodies become per-entry
  errors, never fabricated balances (BUG-E3).
- **Test harness bugs** (not production): `stability.sh` payload quoting,
  grep counter arithmetic, curl vs timeout exit codes, failover certainty,
  per-key auth seeding, PUT-rotate poll; mock `m-status-N` fixture extended
  to the stream-open path; `TestInstanceQuotaPerKeyNoDoubling` cache-key
  suffix per run.

### Tests

- Integration `poc/run_poc.sh`: **70 PASS / 0 FAIL / 2 SKIP** (was 62) —
  new T15a–T15e4 security block (SSRF matrix, id policy, file perms,
  deleted-instance orphan lifecycle).
- `poc/tests/security_mgmt.sh`: **70 PASS / 0 FAIL** — management-surface
  security sweep (auth, headers, XSS, redaction, input validation).
- `poc/tests/stability.sh`: **32 PASS / 0 FAIL / 1 SKIP** — new suite
  covering concurrency bursts, stream aborts/leaks, hung upstreams,
  failover/cooldown, malformed upstreams, mid-stream deletes, key rotation,
  config reloads, restart persistence, panic sweep.
- `poc/tests/protocol_compat.sh`: **28 PASS / 0 FAIL** — client-protocol
  matrix (chat/completions, `/v1/messages`, `/v1/responses`, `/v1beta/*`,
  `/v1/completions`) — see `docs/PROTOCOL_COMPATIBILITY.md`.
- `go test -race`: 9 packages PASS; `govulncheck`: no vulnerabilities
  found (deps: `gopkg.in/yaml.v3` + test-only `check.v1`).

### Docs

- New: `docs/UPGRADE.md` (v0.1.0→v0.1.1 + rollback),
  `docs/PHASE2_SECURITY_B1.md`, `docs/PHASE2_SECURITY_B23.md`,
  `docs/PHASE2_STABILITY.md`, `docs/PROTOCOL_COMPATIBILITY.md`,
  `docs/OLLAMA_CLOUD_LIVE_TESTS.md` (live-ollama harness; run is BLOCKED
  pending `OLLAMA_API_KEY`), `docs/PHASE2_REPORT.md`.
- `docs/DECISIONS.md`: D25–D28 (redirect guard, corrupt-minted prune,
  hard-error SSE policy, dual id policy).
- `docs/LIMITATIONS.md`: version header bump; behavioral notes unchanged
  (no new limitations).

## [0.1.0] - 2026-10-20

First release: a single `provider-hub.so` CLIProxyAPI native plugin (Go
`-buildmode=c-shared`) providing multi-provider upstream routing with
credential minting, dynamic model discovery and a Provider Manager UI.
Verified against CLIProxyAPI v8.0.35 (62/62 integration checks, 2 skips).

### Added

- **Plugin core** — capabilities `auth_provider`, `model_provider` (oauth
  scope), `executor`, `quota_provider`, `management`; `cliproxy_plugin_init`
  ABI v1 boundary with panic fencing on every RPC (`cmd/provider-hub`,
  `internal/cliproxy`, `internal/core`).
- **Host-mediated transport** — all upstream HTTP goes through
  `host.http.do` / `host.http.do_stream` / `host.http.operation_open` /
  `host.http.cancel` so proxy, WireProfile and logging policy stay with the
  host; `withOperation` propagates client cancellation upstream.
- **Credential isolation** — one signed auth file per (instance, key):
  `provider-hub-<instance>-<sha256(key)[:10]>.json` with
  `sig = HMAC(secret, instance‖key)`; secret persisted in
  `<auth-dir>/.provider-hub-secret` (0600) as a multi-line ring supporting
  `Rotate()`; files of instances dropped from config are pruned on
  reconfigure.
- **Dynamic model discovery** — per-instance `catalog.Dynamic` service:
  `GET /api/tags` (ollamacloud) or `GET /v1/models` (generic), atomic
  snapshot, refresh interval clamped 30s–1h (default 5m), last-known-good on
  failure, published set = discovery ∩ include − exclude with config
  fallback; updates pushed to the host via `catalog_rev` auth re-save.
- **Ollama Cloud adapter** — base URL `https://ollama.com`, `/api/tags`
  discovery plus `/api/show` enrichment (context length, thinking values;
  per-digest cache capped at 12 calls per pass, fail-soft), chat via
  `/v1/chat/completions`, `stream_options.include_usage` injection, tools
  pass-through, unsupported-field stripping (`tool_choice`, `n`,
  `logit_bias`, `user`, `logprobs`) with warnings, `quota_provider` backed
  by `GET /api/balance` (TTL 60s) exposed in `/status`.
- **Generic OpenAI-compatible adapter** — `openai-compat` adapter in
  `internal/providers` for config- or UI-declared custom providers.
- **Provider Manager UI MVP** — single-file `/ui` resource plus authed API
  routes: `/status`, `/instances` (GET/POST), `PUT/DELETE /instances?id=`,
  `/instances/disable|enable|refresh?id=`, `/instances/models?id=`;
  64 KB payload limit with `DisallowUnknownFields`.
- **Overlay persistence** — UI-managed instances and disable tombstones
  stored in `<auth-dir>/provider-hub.overlay` (0600), merged on every
  Configure so runtime changes survive restarts and host reconfigures.
- **SSRF guard** — `ValidateUpstreamURL` requires https + public host by
  default (literal IP and all DNS answers checked), rejects
  file/gopher/userinfo schemes, opt-in `allow-private-upstream` per
  instance.
- **Disable semantics** — re-saves auth files with `disabled: true` so
  models retract while credentials are kept; enable restores them.
- **Streaming polish** — chunk `model` rewritten to the public
  `<instance>/<upstream>` ID; mid-stream upstream errors forwarded verbatim
  then `host.stream.close(err)` (no fake `[DONE]`); SSE framing table by
  request path (`*/chat/completions`, `*/completions` → bare JSON;
  `*/responses`, `*/messages`, others → `data:` prefix).
- **Hot reconfigure** — `ConfigFields` (`enabled`, `priority`, `instances`)
  for CPAMC forms; invalid config rejected fail-closed; live config reload
  verified via `PATCH /v0/management/plugins/:id/config`.
- **`count_tokens`** — estimate `len/4` via the host's token counter path.
- **Out-of-host tooling** — `cmd/hub-smoke` with `PROVIDER_HUB_TRANSPORT=
  direct` for smoke tests without a running host (`make smoke`,
  `scripts/smoke_direct.sh`).

### Build & release

- `make build` → `provider-hub-v<VERSION>.so` (versioned filename; the host
  strips `-v<semver>` so the plugin ID stays `provider-hub`).
- `make release` → `dist/provider-hub-v<VERSION>-linux-amd64.so` +
  `checksums.txt` + `go version -m` SBOM; linux/amd64 builds inside
  manylinux2014 when docker is available (glibc 2.17 baseline matching the
  CLIProxyAPI release binary).
- `make build-all` — cross matrix linux/amd64, linux/arm64, darwin/arm64,
  windows/amd64; targets without a cross C toolchain are skipped with a
  warning; every artifact verified with `file` + symbol check.
- GitHub Actions: `ci.yml` (gofmt, `go vet`, `go test -race`, `make build`,
  export check) and `release.yml` (tag `v*` → `make release` → artifact
  upload).

### Notes

- Supported targets: linux/amd64, linux/arm64, darwin/arm64, windows/amd64.
  **darwin/amd64 is not supported** — Go c-shared shares TLS slot `%gs:0x30`
  with a Go host and crashes on first call (golang/go#38692).
- Tested with Go 1.27 (go.mod requires ≥ 1.26) and CLIProxyAPI v8.0.35.
