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

Supported platforms (build được với CGO):

- `linux/amd64` (manylinux2014, glibc 2.17 baseline — khớp release binary
  của CLIProxyAPI)
- `linux/arm64` (`aarch64-linux-gnu-gcc`)
- `windows/amd64` (`x86_64-w64-mingw32-gcc`)
- `darwin/arm64` (runner macOS native)

`darwin/amd64` không hỗ trợ (golang/go#38692 — TLS slot collision).

## 3. Release workflow

`.github/workflows/release.yml`:

- `tag-check` — chỉ trên `vX.Y.Z`; bắt buộc `Makefile VERSION` khớp tag.
- `test` — `gofmt`, `go vet`, `go test -race`, `make build`, kiểm
  `cliproxy_plugin_init`.
- `build` — matrix linux/amd64, linux/arm64, windows/amd64, darwin/arm64;
  build → `scripts/package_plugin_store.sh` → upload per-platform ZIP.
- `publish` — chỉ khi `refs/tags/v*`; `contents: write`; gom artifacts,
  verify zip layout + sha256, tạo `checksums.txt`, `gh release create`.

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

- Local registry `http://192.168.3.200:18099` giữ nguyên trong quá trình
  development. `store-auth` rule `allow-insecure` trên staging 8317 vẫn
  áp cho HTTP source.
- Sau khi public install + update verified trên staging: gỡ local
  `store-sources`/`store-auth` khỏi staging config, dừng HTTP server,
  thay bằng public URL. **Không** tự ý gỡ khỏi production.
