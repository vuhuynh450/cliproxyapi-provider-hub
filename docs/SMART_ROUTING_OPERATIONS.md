# Smart Routing — Tài liệu vận hành (runbook)

**Đối tượng:** operator quản trị host CLIProxyAPI chạy plugin provider-hub —
không phải developer plugin. Mọi số liệu dưới đây đo trên host thật
CLIProxyAPI **v8.1.40** (commit `d7cf8b619`) trong các phase P01–P04; nguồn
trích dẫn kèm theo từng bảng. Tài liệu concept/cấu hình chi tiết:
`docs/SMART_ROUTING.md`; giới hạn đã biết: `docs/LIMITATIONS.md` (mục
"Smart routing — experimental" và "Native metadata từ host.model.catalog").

Phạm vi tài liệu: cờ `routing.independent` (experimental, mặc định **OFF**),
tạo alias `smart/*` với **0 custom instance**, bootstrap/pending/failed,
cold start, thời gian khôi phục target, giới hạn client OMP, rollback và
ownership/ACL. Alias/config YAML chi tiết xem SMART_ROUTING.md §Cấu hình.

---

## 1. Bật / tắt `routing.independent`

### Vị trí và mặc định

Cờ nằm trong **config gốc của host** (`config.yaml`), section plugin — KHÔNG
phải section `routing:` top-level của host (section đó là `strategy`/
`session-affinity` của conductor):

```yaml
plugins:
  configs:
    provider-hub:
      routing:
        enabled: true
        independent: true        # ← cờ experimental, mặc định OFF (vắng = false)
        virtual-models: { ... }
```

- **Mặc định OFF**: thiếu key hoặc `independent: false` → hành vi v0.9.1
  nguyên vẹn: mỗi credential (custom instance) tự publish `smart/*`, zero
  routing record, zero I/O thêm (P02_RESULTS §1, §9.3).
- **Không bật/tắt được từ UI**: banner routing tab của Hub UI hiển thị
  `smart/* vẫn công bố theo từng instance` kèm hướng dẫn sửa config tay —
  test `usage_ui_test.go` khẳng định app.js không mutate `independent` từ UI.
- Cờ sống sót host reconfigure/restart và **mọi mutation UI/API**: nó là
  cờ mức deployment, chỉ base YAML là authority — overlay
  `provider-hub.overlay` không bao giờ chứa key `independent` (bị strip khi
  persist) và merge luôn khôi phục giá trị từ base (P05-FIX2). Alias tạo
  qua UI trước khi bật cờ không thể "ghim" cờ OFF, cũng không thể ghim ON.

### Cách bật

1. Sửa `config.yaml` như trên, **lưu file**. Host v8.1.40 watch config file
   (fsnotify, debounce) → reload → `plugin.reconfigure` với YAML mới —
   **không bắt buộc restart**; nếu watcher không chạy (hiếm), restart host.
   Lưu config qua Management Center/management API cũng đi cùng đường reload
   này. Đây là cùng cơ chế "hot reload" mà UPGRADE.md dùng cho `.so`.
2. Sync worker (chu kỳ nền, pass sau reconfigure) mint
   `provider-hub.routing.json` trong auth-dir (`oauth.auth-dir` của host;
   điều kiện tiên quyết chi tiết ở mục 3) — record chỉ mint khi auth-dir đã
   discover **và** secret ring đã bind file `.provider-hub-secret` persist.
3. Sau khi `record.state=synced` (xem `/status` → `routing.record` hoặc
   status strip trên tab Routing), `smart/*` do **record** publish.

**Chuyển chủ (single-owner handoff)** khi bật ON: theo nguyên tắc "chỉ một
cơ chế sở hữu alias trong trạng thái ổn định" (plan §5), custom credential
ngừng publish `smart/*` (vô điều kiện — kể cả khi record chưa verify, không
âm thầm fallback) và routing record tiếp nhận. Request tới `smart/*` qua
credential custom bị từ chối `403 routing_owned_by_record` trước alias
lookup (unit-covered; trên host v8.1.40 không có client surface nào ép
custom cred tới `smart/*` để quan sát 403 end-to-end — P02_RESULTS §5 mục
d BLOCKED host-limited, per-auth publish evidence 6/0 chứng minh chỉ record
publish `smart/*`). Không có giai đoạn hai chủ cùng publish trong trạng
thái ổn định; overlap chỉ tồn tại trong cửa sổ reconfigure vài giây.

### Cách tắt

1. Sửa `config.yaml`: `independent: false` **hoặc xóa hẳn key**.
2. **Overlay không liên quan**: `routing.independent` chỉ sống trong base
   YAML — file `provider-hub.overlay` không chứa key này (mutation UI/API
   strip nó khi ghi) và merge luôn lấy giá trị từ base. Nếu overlay do bản
   cũ/hand-edit còn sót `"independent": true`, key đó bị bỏ qua — base YAML
   thắng; mutation UI kế tiếp sẽ xóa hẳn key. Không cần sửa overlay, không
   xóa cả file (mất instance/alias do UI quản lý).
3. Lưu config → host reconfigure. Sync pass kế converge record về
   `disabled:true` (một lần ghi, P02-D2R F1 — đóng staleness phía host);
   custom credential republish `smart/*` ở for_auth tiếp theo.
   Đo trên host: round-trip OFF→ON→OFF, record `disabled:true` trên đĩa,
   custom republish, **10/10 chat 200 không gián đoạn** (P02_RESULTS §5
   bảng p02f-c). `smart/*` rút/republish trên `/v1/models` trong ~2 giây
   (quan sát browser P04 A.5 — cùng cơ chế catalog push ~2s của SMART_ROUTING
   §Management API).
4. **Không xóa tay `provider-hub.routing.json`** — worker quản lý file này;
   xóa tay chỉ tạo thêm một vòng re-mint/conflict. Khi OFF, record nằm yên
   inert (config gate chặn tại for_auth/execute), không publish gì.

### Trạng thái record khi OFF

`routing.record` trên `/status` báo `state:"disabled"`,
`reason:"independent_off"` — chỉ hiển thị khi từng có record (OFF từ đầu,
chưa từng mint → object không xuất hiện, zero noise). Khi ON nhưng **mọi
alias đều disabled**, record cũng `disabled` (reason rỗng) — banner
"bật independent" KHÔNG hiện trong trường hợp này (discriminator đúng là
`independent_off`, sửa ở P04-R L1).

---

## 2. Tạo 2 alias với 0 custom instance

### Điều kiện cần

| Điều kiện | Kiểm tra |
|---|---|
| `routing.independent: true` trong config gốc (mục 1) | `/status` → `routing.record.state` ≠ `independent_off` |
| `routing.enabled` true (mặc định true khi section tồn tại) | `PUT /routing {"enabled":true}` hoặc để mặc định |
| **Ít nhất 1 native credential đã đăng nhập trên host** (vd Devin OAuth) — auth-dir phải discover được | `catalog_native.<provider>.state=ok` sau khi populate; hoặc đơn giản là có file auth native trong `oauth.auth-dir` |
| Alias targets resolve tới model thật trên `/v1/models` của host | preview alias trước khi lưu |

**0 custom instance ≠ 0 credential**: alias cần target upstream, và target
native cần credential native của host. Record `smart/*` publish được kể cả
khi chưa có credential nào (F2-A) nhưng chat sẽ 503 cho tới khi target có
auth — record không chứng minh target sẵn sàng (P02_ARCHITECTURE §6.2).

### Quy trình qua Hub UI

Tab **Routing** (cạnh tab Providers) → **New alias** → điền form → Save.
Alias tạo xong persist vào overlay `provider-hub.overlay` (mục
SMART_ROUTING.md §Management API), publish `smart/<alias>` trên `/v1/models`
**không cần restart**.

Hai control chính trên form:

- **Context policy** (`rt.ctx.*`): `Legacy` (không gate — mặc định),
  `Safe` (mọi request giới hạn theo cửa sổ context **nhỏ nhất** của chuỗi
  target), `Adaptive` (mỗi request chọn target đầu tiên đủ context),
  `Custom` (tự khai `context_window` + `output_budget`, window ≥ budget).
- **Reasoning mode** (`rt.reason.*`): option đầu "theo cấu hình" (unset →
  derive: `legacy` khi có per-target override, `auto` khi không), `Auto`
  (client chọn mức trong **giao** các mức reasoning thật của mọi target),
  `Fixed` (khóa đúng một mức `fixed_effort`).

### Target native chọn từ đâu

- Ô **model** của mỗi target row là datalist search (`#rtModelList`) đổ từ
  `GET /routing/models` = **union mọi model id mọi credential trên host đăng
  ký** (native lẫn plugin-published), đã loại `smart/*` và id nội bộ.
  Đo trên host thật với **0 custom instance**: picker có **68 native
  models**, không có `smart/*` hay record nội bộ (P04_RESULTS §3, browser
  report A.2b). Cache server ~20s (`routingCandidatesTTL`), client TTL
  riêng — model vừa đăng nhập có thể cần chờ một nhịp refresh.
- Ô **provider** (pin) của mỗi row: mặc định `Auto` (không pin — host tự
  chọn credential). Chọn provider cụ thể = `forced_provider` trên
  `host.model.execute`. Danh sách gồm instance id + mọi provider key mà
  `/routing/models` trả về (kể cả native provider như `devin` — không cần
  instance trùng). Pin trùng đúng phân đoạn đầu của model id (vd `devin`
  trên `devin/swe-2-1`) là **no-op**; pin khác provider mới đổi upstream
  name khi tra metadata (SMART_ROUTING.md §Khái niệm).
- Mỗi row còn có: toggle enabled, reasoning override (chỉ còn tác dụng ở
  mode legacy — auto/fixed báo warning "inert"), context/max-output
  override thủ công.

### Ví dụ đã verify end-to-end (P04, browser thật)

Tạo qua UI đúng thứ tự, **Safe + Auto**, 0 custom instance
(P04_RESULTS §3; overlay evidence `/tmp/opencode/p04browser/rt/auth/
provider-hub.overlay`):

| Alias | Context policy | Reasoning | Targets (provider pin `devin`) | Levels quảng bá |
|---|---|---|---|---|
| `vhcoding` | safe | auto | `devin/swe-2-1`, `devin/swe-2`, `devin/deepseek-v4-1-flash-1214` | `high`, `max` |
| `vhcoding-flash` | safe | auto | `devin/swe-2-flash` | `medium`, `high`, `max` |

Metadata trên card khớp catalog thật: vhcoding `262K context · 65.5K out`,
input `text,image`; flash `262K context · 131K out`, input `text`
(text-only — sau fix spec P04). Client gọi `smart/<alias>` (canonical,
không prefix instance) — id lấy từ `/v1/models` hoặc Management Center
(Thông tin hệ thống → Model khả dụng, cùng client API key; P04_RESULTS §4).

---

## 3. Bootstrap: chưa có auth-dir / pending / failed

Routing record **chỉ mint khi đủ hai điều kiện**: auth-dir đã discover
(vào `authDirMemo` qua AuthList/AuthSave) **và** secret ring đã bind vào
file `.provider-hub-secret` persist trong auth-dir — không mint bằng secret
tạm (sig sẽ chết sau restart). Thiếu một trong hai → worker không ghi gì,
báo pending kèm lý do; tự chạy lại khi điều kiện đổi (auth signal → probe
→ full pass), không cần thao tác tay trong đa số trường hợp.

### Bảng trạng thái `routing.record` (`GET /status` hoặc status strip UI)

| `state` / `reason` | Nghĩa | UI hiển thị | Cách xử lý |
|---|---|---|---|
| `synced` | Record trên đĩa khớp desired-state | Strip 4 bước xanh | — |
| `pending` + `auth_dir_unknown` | Chưa credential nào được ghi → host chưa lộ auth-dir → overlay cũng chưa ghi được | Banner "Credential directory unknown": chưa có credential nào được ghi nên `smart/*` chưa publish; **kết nối một credential native** (đăng nhập provider trên host) — record tự theo sau | Thêm native credential (OAuth login trên host) hoặc YAML instance có key hợp lệ; sau đó chờ sync pass — đo trên host: record mint + chat 200 trong **~1.7s** sau native auth xuất hiện (P02_RESULTS §5 mục g). Probe backoff 2s→60s, retire sau 30 phút rồi chu kỳ ~30 phút/lần (LIMITATIONS) |
| `pending` + `secret_unbound` | Auth-dir đã biết nhưng `.provider-hub-secret` chưa ghi/đọc được | Banner "Secret not persisted yet" | Thường tự hết khi credential write đầu tiên land; nếu kéo dài: kiểm tra auth-dir ghi được, disk, quyền file |
| `pending` + `save_failed` | `host.auth.list`/read/save lỗi (host call hoặc I/O) | Banner "Routing record write failed"; worker retry tự động (3 attempts, backoff) | Kiểm tra auth-dir writable + host log; lỗi thật trả về API dưới dạng `persist_failed`/`save_failed` |
| `pending` + `not_synced` | Worker chưa report lần nào (pass đang chạy hoặc skipMint) | Banner "Waiting for the first sync" | Chờ vài giây; nếu kẹt → xem `sync.last_error` trên `/status` |
| `conflict` + `foreign_file` | File `provider-hub.routing.json` tại canonical path **tồn tại nhưng không verify được** là của plugin (JSON hỏng/rỗng, sig sai, sai schema, nội dung lạ) — plugin không nhận quản lý, **không ghi đè/xóa**, bất kể host còn list entry hay đã drop | Banner "Routing record conflict" | Xem quy trình khôi phục ở mục 8. Hai tiểu trạng thái (host behavior v8.1.40, đo thực P05.1): **boot-time corruption** (host chưa từng đăng ký record hợp lệ) → smart/* không serve, conflict bền tới khi operator xử lý; **mid-process corruption** (host đang giữ registration hợp lệ cũ) → smart/* vẫn serve từ cấu hình live, và host **có thể tự khôi phục** bytes record hợp lệ qua cơ chế persist co-ownership khi có traffic — self-heal, plugin converge `synced` lại (foreign bytes *parseable* không bao giờ bị host đè nhờ semantic-equality skip; chỉ garbage không-parse được mới bị thay bằng record hợp lệ của chính plugin). Nếu không tự hồi: kiểm tra nguồn file → sao lưu riêng nếu cần → **di chuyển file xung đột ra khỏi auth-dir** → kích hoạt sync pass → xác minh `record.state=synced` + chat 200 trước khi mở traffic. Copy/foreign file không bị plugin đụng — quyết định thuộc operator |
| `disabled` + `independent_off` | Cờ OFF — record (nếu có) inert | Banner "smart/* vẫn công bố theo từng instance" + hướng dẫn config tay | Bật theo mục 1 nếu muốn independent |
| `disabled` (reason rỗng) | ON nhưng `routing.enabled=false` hoặc mọi alias disabled | Strip báo disabled | Bật `routing.enabled` / enable alias |

Ngoài `routing.record`, hai surface liên quan:

- **`sync`** (`/status` → `sync`): `pending`, `last_error`, generation cuối
  — pass nền áp config lên host. `last_error` ≠ rỗng → banner "Last sync
  pass failed", worker tự retry.
- **`overlay`** (`/status` → `overlay`): trạng thái file overlay
  (`ok`/`no_file`/`missing`/`corrupt`/`read_error`/`no_auth_dir`) +
  `unconfirmed`/`pending_holds`/`last_persist_error`. `persist_unconfirmed`
  = rename đã land nhưng fsync chưa xác nhận — banner "Config save not yet
  confirmed on disk": giữ host chạy, kiểm tra disk; commit sạch kế tiếp tự
  dọn (P01.2). **Restart trước khi cleanup pass hoàn tất làm mất pending
  prune trong RAM** — thay đổi sau backup/commit chưa xác nhận có thể mất
  hoặc (hiếm) hồi sinh trạng thái cũ; xem thêm mục 7.2 rollback. `corrupt`
  → file được quarantine `.corrupt-<ts>` giữ evidence.

Lưu ý chung (P01.1 F2): **không tạo được instance đầu tiên qua UI khi
auth-dir chưa discover** — mọi mutation overlay trả `persist_failed`
("auth-dir undiscoverable") cho tới khi có credential native hoặc instance
YAML mint được file. Riêng alias `smart/*`: overlay ghi alias vẫn cần
auth-dir như mọi mutation khác, NHƯNG record mint chỉ cần auth-dir +
secret (mục trên) — trường hợp auth-dir đã biết qua file native có sẵn mà
chưa có instance nào thì tạo alias vẫn lưu được và record tự mint ở pass
kế (F2-A, P02_RESULTS §5 mục g).

---

## 4. Cold start (~4 phút sau boot/restart)

### Chuyện gì xảy ra

Sau boot, fetch `host.model.catalog` đầu tiên thường chạy **trước khi host
đăng ký xong native credential** → `catalog_native.<provider>` ở
`empty-no-credential` dù credential có sẵn. Cache native có
`NativeCatalogTTL = 5 phút`, refresh ở **80% TTL** → populate ở refresh kế
tức **~4 phút (240s) sau boot**. Đo thực: `catalog_ok` ở **241.7s**
(p04-cold-090600), 239.5–239.7s (P03 d/RV), "~4 phút" (P04 §6, browser
09:44:12→09:48:12).

### Trong cửa sổ ~4 phút — điều gì đúng, điều gì chưa

| Đường | Hành vi trong cửa sổ | Sau populate |
|---|---|---|
| Publish `smart/*` | Ngay từ ~1.4s sau boot (t=145ms trong đo P04 §6: 5 alias published, record synced) | giữ nguyên |
| Reasoning levels | **Đúng cho model có embedded spec** — spec fallback vẫn giao đúng intersection (vd `high,max` / `medium,high,max` đúng ngay từ đầu, `levels_source=spec`) | chuyển `levels_source=runtime`, giá trị thường trùng spec |
| Context/max output/modalities | Spec fallback cho model có spec; model **mới chưa có spec** → metadata unknown cho tới khi catalog populate; modalities model mới = **unknown** (không suy diễn) | resolve đầy đủ từ runtime (kể cả model không có spec — `swe-2-flash-lightning`, `claude-opus-5-6` proof P03 §4b) |
| Chat absent-effort | **Hoạt động ngay** — không cần catalog cho trường hợp này; đo `first_chat_200` ở **1.447s** sau boot (p04-cold timeline) | — |
| Chat kèm effort hợp lệ | Hoạt động (levels từ spec fallback vẫn đúng cho model có spec); effort ngoài giao → 400 trước upstream như thường | — |
| UI | Card alias có note "Native metadata is loading…" + chip `?` + strip "Target sẵn sàng" active; phân biệt chờ vs missing thật | note biến mất, levels/meta tự cập nhật **không cần lưu lại alias** (P04 §3, browser cold2) |

**Không cần thao tác gì** — hệ thống tự phục hồi khi catalog populate; đây
là TTL cadence cố ý (tránh RPC churn), không phải lỗi. Nếu sau ~5–6 phút mà
`catalog_native` vẫn `empty-no-credential`/`error-*`, đó mới là vấn đề: kiểm
tra credential native có thật không, auth-dir, host log (`sync.last_error`,
trạng thái `catalog_native.<provider>` trên `/status`).

---

## 5. Thời gian khôi phục target (disable/enable credential)

Đo trên host thật v8.1.40, credential native disable→enable
(P03_RESULTS §4d, §4-RV-b; P04 §6 auth-late):

| Sự kiện | Thời gian đo | Nguồn |
|---|---|---|
| Disable native credential → `catalog_native` về `empty-no-credential` | **~238s** (237.8s / 238.0s) — theo TTL cadence, chậm cố ý | P03 §4d, §4-RV-b |
| Enable lại → model native (`devin/*`) xuất hiện lại phía host | **15–22ms** | P03 §4d (22ms), §4-RV-b (15ms) |
| Enable → `catalog_native` ok trở lại (metadata đầy đủ) | **~239.5–239.7s** sau enable | P03 §4d, §4-RV-b |
| Chat phục vụ lại sau khi `devin/*` back | **17–37ms** sau catalog ok — nhanh hơn catalog rất nhiều vì chat absent-effort không cần catalog | P03 §4d (17ms), §4-RV-b (37ms); P04 §6 "chat recover" |
| Alias create → publish `smart/*` | **26ms** | P04 §6 |
| Update alias → reasoning levels đổi | **73ms**; intercept `supported_reasoning_levels` flip trên `/v1/models`: 219ms | P04 §6 |
| Auth native đến muộn hoàn toàn (record pending → mint + publish + chat 200) | **~1.7s** | P02_RESULTS §5 mục g |
| UI toggle alias → `smart/*` rút/republish trên `/v1/models` | **~2s** (catalog push cycle) | P04 browser A.5 |
| Native target mất → chat `smart/*` | 503 `all_targets_unavailable` (không còn lan 12h sau fix error-translation P02); recovery ~60s transient cooldown host khi restore | P02_RESULTS §5 p02f-a (60093ms đo thực) |

**Cách đọc**: hai đồng hồ khác nhau — *chat serving* hồi phục gần như tức thì
khi credential quay lại (giây trở xuống, thậm chí ms), còn *metadata native
đầy đủ* (reasoning levels runtime, context, modalities chính xác) đi theo
TTL cadence ~4 phút. Trong khoảng giữa, spec fallback vẫn phục vụ đúng cho
model có spec (mục 4). Không cần can thiệp để "đẩy nhanh" — tăng tốc chỉ
bằng restart host (catalog fetch lại từ đầu) nếu thực sự cần metadata ngay.

---

## 6. Giới hạn phía client OMP (Oh My Pi)

Mẫu cấu hình đã verify: **`examples/models-omp-provider-hub.yml`** (OMP
v19.9.0, host v8.1.40, P04 §5). Tóm tắt cho operator:

- **Vị trí file**: `models.yml` đặt trong `<agentDir>` (`PI_CODING_AGENT_DIR`
  hoặc `~/.omp/agent` mặc định). Riêng **`settings.json` phải nằm ở
  `$HOME/.omp/`** (configRoot) — đặt nhầm chỗ (vd trong agent dir) bị OMP
  **âm thầm bỏ qua**, fallback không bao giờ chạy. Đây là JSON, khác với
  YAML của `--config`.
- **Fallback OMP-level**: khai trong `settings.json` (hoặc `--config`
  YAML), KHÔNG phải trong `models.yml`:

  ```json
  // $HOME/.omp/settings.json — JSON
  { "retry": { "modelFallback": true, "fallbackOn": "any",
               "maxDelayMs": 1000,
               "fallbackChains": { "hub/smart/vhcoding": ["hub/smart/vhcoding-flash"] } } }
  ```

  ```yaml
  # --config <file.yml> — YAML, cùng nội dung
  retry:
    modelFallback: true
    fallbackOn: "any"
    maxDelayMs: 1000
    fallbackChains:
      "hub/smart/vhcoding": ["hub/smart/vhcoding-flash"]
  ```

  `maxDelayMs` (mili-giây; **mặc định 5 phút** theo P04_RESULTS §5.2):
  fallback với lỗi 503 non-quota chỉ kích hoạt khi delay vượt ngưỡng này —
  muốn fallback nhanh phải đặt giá trị nhỏ (fixture test dùng `1` ms trong
  `home-discovery/.omp/settings.json`; ví dụ trên dùng 1000 ms = 1 giây làm
  mức tham khảo). Không
  khuyến nghị retry/fallback không giới hạn. Đã verify OMP đổi sang fallback
  khi primary trả 5xx/503 (P04 §5); chuỗi fallback trong ví dụ trên là dạng
  đã chạy trong fixture (`retry-fallback.yml`, `home-discovery/.omp/
  settings.json` — maxDelayMs:1).
- **Clamp effort**: OMP tự clamp effort ngoài ladder của alias **trước khi
  gửi** (vd yêu cầu `medium`/`low`/`xhigh` trên alias chỉ có `high,max` →
  wire thấy `high`). Hệ quả: **không bao giờ tạo request invalid effort qua
  selector OMP** — enforcement 400 `invalid_reasoning_effort` chỉ quan sát
  được khi gọi API trực tiếp (curl). Muốn alias reject effort phải cấu hình
  `thinking.efforts` trong models.yml khớp `supported_reasoning_levels`
  của `/v1/models`; sai lệch → OMP clamp xuống effort cao nhất ≤ yêu cầu.
- **`contextWindow`/`maxTokens` khai thủ công**: `/v1/models` có trả
  `context_window`/`max_completion_tokens` (snake_case, do intercept
  inject) nhưng **OMP không đọc các trường đó** → bắt buộc khai trong
  `models.yml`; lấy giá trị từ `GET
  /v0/management/plugins/provider-hub/status` →
  `routing.models[].targets[].context_window/max_output` (per-target —
  alias quảng bá giá trị aggregate theo policy). Phương án B auto-discovery
  (`openai-models-list`) đọc được `supported_reasoning_levels` +
  `metadata.reasoning` do plugin inject nhưng contextWindow/maxTokens rơi
  về default 128K/32K — explicit models[] khuyến nghị cho production.
- **Credential**: `apiKey` trong models.yml là **TÊN biến môi trường**
  (vd `PROVIDER_HUB_API_KEY`), không phải giá trị key; `auth:"apiKey"` +
  `authHeader:true` → `Authorization: Bearer`. Đây là **client API key**
  (`access.api-keys` của host) — khác management key (chỉ cho
  `/v0/management`, `/v8/management`; client key bị 401 ở đó — P04 §4 B.cred).
- Selector: `hub/smart/<alias>:<level>` hoặc `--thinking <level>`;
  `max` truyền literal `max` (OMP không đổi thành `xhigh`).

---

## 7. Rollback

### 7.1 Phân biệt hai thao tác

| Thao tác | Phạm vi | Kết quả |
|---|---|---|
| **Tắt cờ** `independent` (mục 1) | Cùng binary | Về hành vi v0.9.1 per-instance publish; record file nằm lại inert (`disabled:true` sau một pass); custom credential republish `smart/*`; **không cần động vào file auth** |
| **Downgrade binary** về v0.9.1 (bản không biết routing record) | Đổi `.so` + reload/restart host | v0.9.1 `ParseAuth` reject record (thiếu `instance`/`upstream_key`) → record auth invalid/disabled → **không publish, không execute** — fail-closed tự nhiên, không cần xóa file (P02_ARCHITECTURE §9.2; cơ chế này đã phân tích trên source, xác nhận runtime trong drill P05 §2 — xem ghi chú cuối mục) |

**Giới hạn cứng trên v0.9.1**: với **0 custom instance**, downgrade làm
`smart/*` **mất hoàn toàn** — v0.9.1 chỉ publish alias qua credential
custom. Chỉ khi còn ≥1 enabled instance, alias sống lại theo đường
per-instance cũ. Nêu rõ cho user trước khi downgrade (plan §5, P02 §7.3).

### 7.2 Nguyên tắc rollback an toàn

1. **Backup đồng bộ trước nâng cấp** — chụp cùng một thời điểm:
   - `config.yaml` của host (hoặc tối thiểu section `plugins.configs.
     provider-hub`),
   - `<auth-dir>/provider-hub.overlay`,
   - toàn bộ auth files trong auth-dir (`provider-hub.routing.json`,
     `provider-hub-*.json` credentials, native auth files),
   - `<auth-dir>/.provider-hub-secret` (secret ring — mất nó = mọi signed
     credential/record thành bad-sig → plugin re-mint/prune, churn auth),
   - phiên bản + SHA256 file `.so` đang chạy.
   Không backup lẻ tẻ: config mới + auth cũ (hoặc ngược lại) là trạng thái
   lai không nhất quán.
2. **Thay đổi sau backup có thể mất — hoặc tệ hơn, làm sống lại quyền đã
   thu hồi.** Restore nguyên auth-dir từ backup sẽ phục hồi cả credential
   của instance/key đã bị xóa hoặc thu hồi sau thời điểm backup. Trước khi
   mở lại traffic sau restore:
   - Diff danh sách file auth backup-vs-hiện-tại; với mỗi file không chứng
     minh được ownership/quyền hiện tại → xóa hoặc disable (đặt
     `"disabled": true`) thay vì để nguyên.
   - Kiểm tra `provider-hub.overlay` bản restore có còn instance/key đã
     retire không — instance trong overlay sẽ được re-mint credential khi
     host chạy.
   - **Ca revoke**: thu hồi quyền (xóa instance/key/credential) sau backup
     → restore → quyền cũ sống lại âm thầm. Drill P05 §2 đang chứng minh
     kịch bản này trên fixture (revoke sau backup → khôi phục → phải chặn
     trước khi mở traffic). Nguyên tắc: restore chỉ vào môi trường cách ly
     hoặc host đã tắt traffic cho tới khi đối chiếu xong.
3. **Không tự xóa auth file không chứng minh ownership** — kể cả khi muốn
   "dọn" (mục 8).
4. Rollback flag-trước-downgrade vẫn là đường khuyến nghị: tắt
   `independent` (mục 1) → verify `smart/*` về per-instance → mới thay
   `.so`. Record file có thể để lại (inert với cả hai version); nếu muốn
   sạch tuyệt đối có thể xóa `provider-hub.routing.json` khi host đang dừng
   — nhưng không bắt buộc và không nên làm khi host đang chạy (worker có
   thể đang ghi).

### 7.3 Trạng thái chờ xác nhận drill P05

Phần lớn mục 7 viết theo phân tích đã có trong P01–P04
(P02_ARCHITECTURE §9, P02_RESULTS §7.3, P01.1/P01.2 restore semantics).
Diễn tập nâng cấp/rollback runtime trên fixture v0.9.1↔candidate là lane
P05 §2 — các điểm **chờ xác nhận trên runtime** (sẽ đối chiếu
`docs/INDEPENDENT_SMART_ROUTING_P05_RESULTS.md` khi có):

- Record inert byte-level trên v0.9.1 (phân tích source: ParseAuth reject —
  chưa có host-run downgrade trực tiếp trong P01–P04).
- Restore backup có credential revoked → hành vi cụ thể sau khi mở traffic
  (drill sẽ cho số liệu: file nào sống lại, request nào đi qua).
- Upgrade mặc định-OFF giữ parity v0.9.1 trên cùng fixture (đang đo).

---

## 8. Ownership & ACL vận hành

### File trong auth-dir — ai sở hữu, ai không đụng

| File / tình huống | Plugin làm gì |
|---|---|
| `provider-hub.routing.json` (canonical, tên exact) | Worker sở hữu: mint/rewrite/converge `disabled` theo desired-state; sig HMAC domain-separated, secret ring `.provider-hub-secret` (0600, rotation ≤8 entries). **Chỉ ghi khi path verify được ownership** (P05.1 F1): absent → mint; file hợp lệ của plugin (kể cả host đã drop khỏi AuthList) → re-sync idempotent, bounded; file không chứng minh được là của plugin → conflict, bytes bảo toàn — bảng phân loại đầy đủ bên dưới |
| **Canonical trên đĩa, host drop khỏi AuthList** | Plugin **phân loại trực tiếp canonical path** mỗi pass (không còn suy ra từ AuthList — P05.1 F1): file **hợp lệ của plugin** (sig verify được) → **re-sync idempotent đúng một lần** qua AuthSave để host re-learn (bounded: host drop dai dẳng không gây write loop); file **đọc được nhưng không xác minh được ownership** (corrupt/foreign JSON) → **conflict như khi host còn list** — không ghi đè, bytes bảo toàn, chờ operator xử lý (quy trình bên dưới); file **không đọc/xác minh được** (I/O error) → `pending`/`record_unverified` như hàng dưới. Không còn hành vi "mint ghi đè + warn" của bản pre-F1 |
| **Copy record tên khác** (`provider-hub.routing-copy.json`, `sub/provider-hub.routing.json`, …) | **Vô hiệu hoàn toàn**: parse `handled+disabled`, storage bị strip; mọi consumer (for_auth/execute/stream) reject khi `AuthID` ≠ canonical hoặc rỗng — fail-closed. **Không bao giờ bị ghi đè/xóa/quarantine** — bytes bất biến (chứng minh host v8.1.40, P02.1 106/106). Operator tự dọn nếu muốn; plugin để yên đúng hợp đồng |
| **Canonical corrupt/foreign — host list hay drop đều vậy** | `conflict`/`foreign_file`: file tồn tại nhưng không verify được ownership → plugin **không ghi/xóa/nhận quản lý**, bytes bảo toàn, log warn "failed verification — leaving file untouched", báo conflict trên `/status`. **Không còn khác biệt listed vs dropped**: post-F1 plugin đọc trực tiếp canonical path nên cùng bytes corrupt cho cùng verdict bất kể host còn list entry hay không |
| **Canonical không đọc/xác minh được** (symlink — kể cả dangling, directory, permission/I/O error, listed path không canonical) | `pending`/`record_unverified`: plugin **không ghi**, không suy ra "absent". I/O error thoáng qua tự hồi ở sync pass kế (config/push event — không có periodic retry); symlink/dir/permission dai dẳng cần operator xử lý, không tự khỏi |
| File auth **lạ** khác trong auth-dir (native credential, file drop) | Không bị đụng — plugin chỉ quản lý file nó mint (`provider-hub-*`) và canonical record |
| `provider-hub.overlay`, `.provider-hub-secret`, `provider-hub.usage.db` | Overlay/secret do plugin quản lý; usage.db là analytics local — xóa chỉ mất lịch sử (LIMITATIONS §Usage analytics) |
| **Xóa auth không chứng minh ownership** | Plugin **không bao giờ** tự xóa credential file nó không mint/không prove ownership: unsigned ad-hoc sót lại sau restart là *inert vĩnh viễn* (an toàn, chỉ chiếm chỗ — LIMITATIONS "Thu hồi credential…"); signed orphan do reconcile dọn. Xóa tay chỉ khi operator xác nhận file đó là của mình/đã retire |

#### Quy trình khôi phục `conflict`/`foreign_file` (operator)

**Plugin** không bao giờ ghi đè bytes xung đột — về phía plugin conflict
tồn tại tới khi operator xử lý. Tuy nhiên cần biết hành vi co-ownership
của host v8.1.40 (đo thực P05.1): nếu corruption xảy ra **giữa chừng
process** (host đang giữ registration hợp lệ cũ), một execution thành công
có thể khiến host persist lại bytes record hợp lệ đè lên garbage
không-parse được — hệ quả là **tự khôi phục** về `synced` (đây là self-heal
có lợi cho ca phổ biến nhất: file bị corrupt do crash giữa host-write).
Host **không bao giờ** đè foreign bytes parse được (semantic-equality
skip). Nếu conflict vẫn bền sau một thời gian có traffic — đặc biệt ca
boot-time corruption không tự hồi — làm theo thứ tự an toàn:

1. **Kiểm tra nguồn file**: đọc `provider-hub.routing.json` trong auth-dir —
   xác định đây là file lạ/corrupt do host hay bên thứ ba để lại, hay bản
   plugin cũ bị hỏng. Không suy đoán — mở file ra xem.
2. **Sao lưu riêng nếu cần**: copy file ra chỗ khác (vd
   `provider-hub.routing.json.conflict-<date>`) nếu muốn giữ evidence —
   KHÔNG để bản sao trong auth-dir dưới tên khác cũng không sao (copy tên
   khác vốn đã inert), nhưng giữ ngoài auth-dir gọn hơn.
3. **Di chuyển file xung đột ra khỏi auth-dir** (rename/move có chủ đích,
   không xóa vội): path canonical phải **vắng mặt** để plugin mint lại.
4. **Kích hoạt đồng bộ**: một config reload bất kỳ (hoặc mutation routing)
   chạy full pass — `recordAbsent` + đủ preconditions → mint record mới.
   Không cần restart host.
5. **Xác minh trước khi mở traffic**: `/status` → `routing.record.state`
   = `synced`; `smart/*` xuất hiện lại trên `/v1/models`; gọi thử một chat
   `smart/<alias>` nhận 200. Chỉ sau đó mới coi routing đã phục hồi.

### ACL phía client

- Hai loại key khác scope, đừng nhầm:
  - **Client API key** (`access.api-keys` trong config host): gọi
    `/v1/*` (kể cả `smart/*`), `/v1/models`. Management Center dùng key
    này cho phần fetch model list.
  - **Management secret key** (`management.secret-key`): chỉ
    `/v0/management`, `/v8/management` — client key bị **401** ở đây
    (P04 §4 B.cred).
- **Giới hạn đã biết**: trên host v8.1.40 chưa có evidence per-key
  model/alias ACL — mọi client key trong `access.api-keys` đều thấy và gọi
  được `smart/*` đã publish (P00 ghi "chưa chứng minh ACL theo key";
  P02 §d BLOCKED host-limited). Nếu cần giới hạn theo key, đó là tính
  năng phía host, không phải plugin — kiểm tra tài liệu host trước khi
  kỳ vọng. Plugin-side, các rào hiện có: custom credential không gọi
  được `smart/*` khi independent ON (403 `routing_owned_by_record`),
  `TrustKeyDropped`/`CheckBinding` chặn credential đã thu hồi key
  (P01.2-R), routing record cấm credential material trong doc
  (forbidden-fields).

---

## Phụ lục — Bảng số liệu vận hành (kèm nguồn)

| # | Số liệu | Giá trị đo | Nguồn |
|---|---|---|---|
| 1 | Cửa sổ cold start sau boot | ~240s (241.7s / 239.5s / ~4 phút) | P04 §6 + p04-cold-090600 timeline; P03 §4d/§4-RV-b; P04 §9.3 |
| 2 | `smart/*` publish sau boot | ~1.4s (record synced 1.395s) | p04-cold-090600 timeline.tsv |
| 3 | Chat absent-effort đầu tiên sau boot | 1.447s → 200 | p04-cold-090600 timeline.tsv |
| 4 | Disable credential → catalog `empty-no-credential` | ~238s (237.8/238.0s) | P03 §4d, §4-RV-b |
| 5 | Enable credential → native models back (host-side) | 15–22ms | P03 §4d (22ms), §4-RV-b (15ms) |
| 6 | Enable → `catalog_native` ok | ~239.5–239.7s | P03 §4d, §4-RV-b |
| 7 | Chat recover sau catalog ok | 17–37ms | P03 §4d (17ms), §4-RV-b (37ms); P04 §6 |
| 8 | Alias create → publish | 26ms | P04 §6 |
| 9 | Alias update → levels đổi / intercept flip | 73ms / 219ms | P04 §6 |
| 10 | Auth đến muộn → record mint + chat 200 | ~1.7s | P02_RESULTS §5 mục g |
| 11 | Toggle alias → `/v1/models` đổi | ~2s | P04 browser A.5 |
| 12 | Native target mất → chat | 503; recovery ~60s (transient cooldown) | P02_RESULTS §5 p02f-a (60093ms) |
| 13 | OMP `maxDelayMs` mặc định | 5 phút | P04_RESULTS §5.2 |
| 14 | Picker target khi 0 custom instance | 68 native models, 0 `smart/*`/record | P04_RESULTS §3 + browser A.2b |
| 15 | OFF→ON→OFF round-trip | record `disabled:true` trên đĩa, 10/10 chat 200 | P02_RESULTS §5 p02f-c |

*Tài liệu vận hành — lane P05-A4. Không sửa báo cáo lịch sử P01–P04; số
liệu trích nguyên từ các RESULTS docs và evidence logs đã dẫn.*
