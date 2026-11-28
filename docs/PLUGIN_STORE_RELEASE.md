# Plugin Store Distribution (Public GitHub)

Tài liệu này mô tả mô hình phân phối public của Provider Hub qua
CLIProxyAPI Third-party Plugin Store, pipeline release tự động và kế
hoạch chuyển đổi từ local registry `http://192.168.3.200:18099`.

## 1. Public registry

Nguồn:

```
https://raw.githubusercontent.com/vuhuynh450/cliproxyapi-provider-hub/main/registry.json
```

Đăng ký (`registry.json` ở repo root) dùng `schema_version: 1`,
`install.type: github-release`, không hardcode version — release tag là
source of truth. Không local IP, không credential, không URL private.

Registry được kiểm chứng bằng `scripts/validate_registry.sh` và bằng
`internal/pluginstore.ValidatePlugin` của CLIProxyAPI v8.1.4.

## 2. Release artifacts

Đặt tên theo quy chuẩn của store:

```
provider-hub_<version>_<goos>_<goarch>.zip
checksums.txt
```

ZIP chứa đúng một file ở root:

| Platform   | Entry              |
|------------|--------------------|
| linux/*    | `provider-hub.so`  |
| darwin/*   | `provider-hub.dylib` |
| windows/*  | `provider-hub.dll` |

Supported platforms (build được với CGO, Go 1.27.x):

- `linux/amd64` (manylinux2014, glibc 2.17 baseline — khớp release binary
  của CLIProxyAPI)
- `linux/arm64` (`aarch64-linux-gnu-gcc` + `libc6-dev-arm64-cross`)
- `windows/amd64` (native `windows-latest` + MSYS2 MinGW64)
- `darwin/arm64` (runner `macos-15` native)

**Lưu ý toolchain:** Go ≤ 1.26 ghi `LIBRARY <name>` không quote trong
`export_file.def` khi build `-buildmode=c-shared` cho Windows; GNU ld
reject tên file chứa nhiều dấu chấm (`provider-hub-v0.8.0-…dll`). Go
1.27+ viết `LIBRARY %q`. CI pin `go-version: '1.27.x'`; khi build tay
cho Windows phải dùng Go ≥ 1.27.

`darwin/amd64` không hỗ trợ (golang/go#38692 — TLS slot collision).

## 3. Release workflow

`.github/workflows/release.yml`:

- `tag-check` — chỉ trên `vX.Y.Z`; bắt buộc `Makefile VERSION` khớp tag.
- `test` — `gofmt`, `go vet`, `go test -race`, `make build`, kiểm
  `cliproxy_plugin_init`.
- `build` — matrix linux/amd64, linux/arm64, windows/amd64 (native MSYS2),
  darwin/arm64 (`macos-15`); build `.so/.dll/.dylib` + verify export;
  upload per-platform library artifacts. Go pin: `1.27.x`.
- `publish` — chỉ khi `refs/tags/v*`; `contents: write`; gom artifacts,
  package ZIP + `checksums.txt` (một nơi, Ubuntu), verify ZIP layout và
  sha256, `gh release create`.

`workflow_dispatch` chạy toàn bộ gate build/test nhưng không publish.

**Không** build/publish stable release khi bất kỳ job nào fail
(`needs` mặc định dừng downstream).

## 4. Installation & update

- **Cài:** Management Center → Third-party Plugin Sources → thêm registry
  URL → Store → Install. Hoặc `plugins.store-sources` trong `config.yaml`.
- **Update:** Store liệt kê `update_available` khi release mới hơn bản đã
  cài; bấm Install trên version mới. File
  `plugins/<goos>/<goarch>/provider-hub-v<ver>.<ext>` được ghi cạnh bản cũ
  (bản cũ không tự xóa), host hot-reload sang bản mới và manifest
  `plugins.configs.provider-hub.store.version` ghi nhận desired version →
  restart-safe.
- **Đã verify trên staging (v8.0.35):** update 0.8.0→0.9.0 và rollback
  0.9.0→0.8.0 qua `POST /v0/management/plugin-store/provider-hub/install`
  — hot reload (`restart_required: false`), model list/auth files/config
  `instances` giữ nguyên.
- **Rollback qua Store:** install kèm `?version=<bản cũ>` — với
  `github-release` host tự fetch release theo tag (`v<ver>`/`<ver>`); với
  `direct` cần entry trong `versions[]` của registry.
- **Rollback thủ công:** tải release ZIP cũ từ GitHub Releases, giải nén
  lên `plugins/<goos>/<goarch>/`, sửa
  `plugins.configs.provider-hub.store.version` về bản cũ (host chọn file
  có version cao nhất nếu không có desired version), rồi restart.

### Manual install (không qua store)

```bash
# linux/amd64
curl -L -o provider-hub_0.8.0_linux_amd64.zip \
  https://github.com/vuhuynh450/cliproxyapi-provider-hub/releases/download/v0.8.0/provider-hub_0.8.0_linux_amd64.zip
unzip provider-hub_0.8.0_linux_amd64.zip -d /path/to/CLIProxyAPI/plugins/linux/amd64/
# restart host, hoặc đợi plugin watcher nếu host hỗ trợ hot reload
```

## 5. Troubleshooting

| Lỗi | Nguyên nhân | Cách xử lý |
|-----|-------------|-----------|
| `source_errors: insecure plugin store url requires matching allow-insecure auth rule` | Nguồn là HTTP (local) | Thêm `plugins.store-auth` rule `type: none` + `allow-insecure: true`, hoặc dùng HTTPS |
| `plugin_install_failed: artifact checksum mismatch` | `sha256` trong registry/checksums.txt không khớp file | Publish artifact đúng, hoặc `gh release create` cùng `checksums.txt` đã sinh |
| `release asset provider-hub_<ver>_<os>_<arch>.zip not found` | Thiếu artifact cho nền tảng | Build lại nền tảng đó hoặc bỏ khỏi matrix trong registry note |
| Plugin không load sau install | Thiếu `plugins.enabled` hoặc `plugins.configs.provider-hub.enabled` | Bật cả hai |
| `plugin_store_source_conflict` | Plugin đã cài từ source khác (local → public) | Xóa block `store:` trong `plugins.configs.provider-hub` khi host đã stop, rồi install với `?source=<id>` — xem §7 |
| `plugin_store_installed_source_unknown` | Manifest `store:` trỏ source đã gỡ khỏi `store-sources` | Thêm lại source hoặc xóa manifest `store:` |

## 6. Security audit (pre-public)

Quét 75 commit + toàn bộ tracked files + untracked WIP:

- API keys / OAuth tokens / private keys: **không tìm thấy** (pattern
  `sk-`, `sk-ant-`, `ghp_*`, `AIza`, `xox*`, `AKIA`, JWT, PEM blocks).
- `.env` / credential files tracked: chỉ `examples/.env.example`
  (placeholders `OLLAMA_API_KEY=""`, `change-me-*`) và
  `internal/core/auth/secrets.go` (code sinh secret, không chứa giá trị).
- Auth/test fixtures: `poc/host/config.yaml` dùng `poc-mgmt-key` +
  `poc-client-key` — **dev fixture**, không phải production secret;
  `poc/runtime/` (auth JSON thật) đã gitignored. Khuyến nghị giữ rõ đây
  là key test trong docs nếu repo public.
- Private infra info: registry chứa chỉ `raw.githubusercontent.com` và
  `github.com`; không IP nội bộ.
- Build artifacts không nên public: `*.so`, `dist/`, `poc/runtime/` đã
  trong `.gitignore`.
- License: `LICENSE` Apache-2.0 — khớp field `license` trong registry.

**Kết luận:** không phát hiện secret; không cần rotation hay rewrite
history. Điều kiện còn lại trước khi public chỉ là người dùng xác nhận
và tạo repository `vuhuynh450/cliproxyapi-provider-hub`.

## 7. Local registry migration

Trạng thái hiện tại: production/staging vẫn dùng local registry
`http://192.168.3.200:18099`. Migration là **hướng dẫn**, không tự chạy
trên production; local registry phải tiếp tục chạy đến khi mọi host đã
chuyển xong.

### Vì sao không thể install đè trực tiếp

Host chặn đổi store source khi plugin đã có manifest từ source khác:

```
409 plugin_store_source_conflict
installed plugin belongs to a different store source;
uninstall it before switching sources
```

Không cần uninstall plugin (và không nên, để giữ binary dự phòng). Chỉ
cần bỏ **manifest `store:`** trong config để plugin trở thành
*unmanaged*, cài lại từ public registry — instance config, auth files,
routing, virtual models và quota data giữ nguyên.

### Runbook (đã verify trên staging, v8.0.35 và v8.1.4)

```bash
# 1. Backup config + binary hiện tại
cp /path/to/CLIProxyAPI/config.yaml /path/to/CLIProxyAPI/config.yaml.bak-$(date +%F)
cp -r /path/to/CLIProxyAPI/plugins /path/to/CLIProxyAPI/plugins.bak-$(date +%F)

# 2. Stop host (bắt buộc: host ghi lại config khi thoát)
systemctl stop cliproxyapi   # hoặc kill đúng PID đang giữ port

# 3. Sửa config.yaml
#    a. plugins.store-sources: giữ local nếu muốn rollback, thêm:
#       - "https://raw.githubusercontent.com/vuhuynh450/cliproxyapi-provider-hub/main/registry.json"
#    b. XÓA block plugins.configs.provider-hub.store (toàn bộ subtree)
#       — giữ enabled/priority/instances và mọi key khác.
```

```text
plugins:
  store-sources:
    - "http://192.168.3.200:18099/registry.json"   # optional, giữ để rollback
    - "https://raw.githubusercontent.com/vuhuynh450/cliproxyapi-provider-hub/main/registry.json"
  configs:
    provider-hub:
      enabled: true
      instances: { ... }        # KHÔNG đổi
      # store: { ... }          # ĐÃ XÓA
```

```bash
# 4. Start host — plugin cũ vẫn load ở trạng thái unmanaged
systemctl start cliproxyapi

# 5. Cài từ public source (source id ổn định theo URL)
curl -X POST -H "Authorization: Bearer $MGMT_KEY" \
  "http://127.0.0.1:8317/v0/management/plugin-store/provider-hub/install?source=source-27c7e0c5d2fd"
# → version 0.8.0, install_type github-release, restart_required: false
```

6. Verify: `plugin-store` listing hiển thị `installed_version: 0.8.0`,
   `source_id: source-27c7e0c5d2fd`; UI
   `/v0/resource/plugins/provider-hub/ui`; models, auth files, routing và
   usage data không đổi. Restart host một lần nữa để chắc persistence.

7. Khi tất cả host đã chuyển: gỡ local URL khỏi `store-sources`/`store-auth`
   (tùy chọn), sau đó mới dừng HTTP server 18099.

### Đã verify end-to-end (2026-11-28)

| Bước | Kết quả |
|------|---------|
| Cài từ public registry, không dùng artifact local | PASS (v8.0.35 + v8.1.4) |
| Tải ZIP từ GitHub Release, SHA256 khớp `checksums.txt` | PASS (4/4 platform) |
| Hot reload sau install (`restart_required: false`) | PASS |
| Models/chat qua plugin sau install | PASS |
| Restart persistence | PASS |
| Source switch local → public bằng runbook trên | PASS |
| `?version=0.8.0` (github-release tag lookup) | PASS |
| Version không tồn tại → lỗi, không đổi cài đặt | PASS (502) |
