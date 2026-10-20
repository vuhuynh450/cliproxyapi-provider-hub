# PHASE 2 — Milestone 2, Lane B2+B3: Security Hardening Report

SSRF / upstream-transport hardening (B2) + credential-lifecycle security (B3), kèm integration suite T15.

## Environment

- Go 1.27.3 (`~/.local/go`), CGO enabled, linux/amd64.
- CLIProxyAPI v8.0.35 (`/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`).
- Base: `9dede42` v0.1.0 + working-tree changes của lane này.

## Kết quả verify

| Check | Result |
|---|---|
| `go test -race -count=1 ./...` | ✅ 9 packages PASS (thêm `internal/core`, `config`, `upstream` tests) |
| `make build` | ✅ `provider-hub-v0.1.0.so` 11.7MB |
| `run_poc.sh -so` (files mode, clean) | ✅ **70 PASS / 0 FAIL / 2 SKIP** |
| `run_poc.sh -so -mode save` | ✅ **70 PASS / 0 FAIL / 2 SKIP** |

SKIP còn lại là giới hạn môi trường, không phải regression: T13c (host không expose `/v1/responses`/`/v1/messages`), T13d (host config reload không điều khiển được từ harness — đã cover unit).

> Lưu ý vận hành: trong quá trình verify có một lane song song (`heal_stack.sh`) định kỳ kill + restart host bằng POC plugin → hai run đầu bị nhiễu (`/instances` 404/000, T10a2 flake). Sau khi lane đó kết thúc, cả 3 run liên tiếp đều sạch. Không có bug nào của lane này đứng sau các lỗi nhiễu đó.

## B2 — SSRF / upstream hardening

### `ValidateUpstreamURL` (strict path, management API)

`internal/core/config/config.go`:

- **Userinfo** bị cấm (`https://u:p@host`) và **port** phải nằm trong 1–65535.
- **Trailing dot** được trim trước khi phân loại literal → `169.254.169.254.` vẫn là literal non-public, không trốn được `net.ParseIP`.
- `parseIPv4Loose`: nhận diện mọi dạng inet_aton — decimal (`2130706433`), hex (`0x7f000001`), octal (`0177.0.0.1`), short-form (`127.1`) — và áp cùng chính sách public-IP như literal chuẩn.
- `looksNumericHost`: các chuỗi numeric/hex rác (`999.1`, `0xzz`, `1.2.3.4.5`) bị từ chối hẳn thay vì rơi xuống DNS (resolver-dependent = không an toàn).
- `isPublicIP` bổ sung **192.0.0.0/24** (IETF assignments) và IPv6 **2001::/23** (Teredo trong đó), **2002::/16** (6to4) — các transition/benchmark range có thể bọc địa chỉ private.
- Hostname được resolve (timeout 3s) và **mọi** A/AAAA answer phải public; strict path: DNS fail hoặc private answer = 400.

### Redirect chasing (Direct transport)

`internal/core/upstream/`:

- `WithAllowPrivate(ctx, bool)` ctx key mang chính sách theo từng request (không đặt trên wire `Request` struct); executor (`executor.go`, `stream.go`) stamp `inst.AllowPrivateUpstream`, `providers.roundTrip` stamp cho discovery/aux calls.
- `NewDirect` cài `CheckRedirect` chỉ khi caller chưa tự set; mỗi hop chạy `ValidateUpstreamURL(url, allow, strict=true)`; cap 10 redirects.
- Đóng lỗ bypass "public base-url → 302 → link-local/private".

### DNS rebinding — phán quyết trung thực

- **Không** claim rebinding defense: DNS chỉ resolve ở validation-time và lại resolve ở connect-time bởi transport của host. `ValidateUpstreamURL` là **best-effort guard, không phải sandbox** (đã ghi trong comment và `docs/LIMITATIONS.md`).
- Đã kiểm chứng thực nghiệm: resolver pure-Go của Go **không** resolve các dạng decimal/hex/octal/short-form IPv4 (NXDOMAIN) nhưng `url.Parse` chấp nhận chúng làm hostname → vì vậy `parseIPv4Loose`/`looksNumericHost` là cần thiết ở tầng classify, dù kết quả NXDOMAIN.
- `host.http.*` path (production transport) redirect-policing nằm ngoài tầm plugin — ghi nhận là limitation đã biết, không claim.

## B3 — Credential lifecycle security

- `ModelsForAuth` (`internal/core/models.go`): instance **disabled hoặc deleted** trả về 0 model → credential orphan không publish gì (trướ đây chỉ nil-check).
- `reconcileAuths` (`internal/core/authflow.go`): file **corrupt** (unparseable hoặc non-provider-hub) nằm dưới **tên minted** (`provider-hub-*-<10hex>.json`) bị prune để re-mint credential hợp lệ; file foreign **non-minted** không bao giờ bị xoá.
- `validateInstanceID`: id phải chứa ≥1 alphanumeric → reject `..`, `._-` trước cả charset (chặn path-traversal-shaped ids).
- Host `saveAuthFile` ghi 0600 (đã kiểm chứng T15d); `.provider-hub-secret`, `provider-hub.overlay` cũng 0600.

### Credential lifecycle findings (đã verify)

- Xoá instance → signed orphan bị prune ở reconcile kế tiếp (kể cả sau restart), unsigned foreign orphan giữ nguyên trên đĩa nhưng `Classify` → `unknown-instance`: không `auth.parse`, không model, executor gate 503.
- Secret ring persist ở `.provider-hub-secret` → sig của boot trước vẫn verify được; file minted bằng ephemeral secret bị re-sign khi Ensure adopt persisted secret.

## T15 coverage (integration.sh)

- **T15a**: 42 hostile `base-url` qua `POST /instances` (scheme, loopback + non-canonical IPv4, RFC1918, link-local metadata `169.254.169.254` (+trailing dot, hex, octal, decimal), CGNAT, unspecified, benchmark, doc ranges, IPv6 `::1`/NAT64/ULA/link-local/doc/Teredo/6to4-embedded, userinfo, bad ports, `localhost`, `metadata.google.internal`, numeric junk) — tất cả → 400.
- **T15b**: control — `https://1.1.1.1` public literal → 201.
- **T15c**: id `a/b`, `a b`, `a@b`, `..`, `._-`, `a%2Fb` → 400.
- **T15d**: minted auth files + secret + overlay → 0600.
- **T15e/e2/e3/e4**: delete-instance-restart — signed orphan pruned, unsigned orphan còn trên đĩa nhưng không serve (503).

## File thay đổi (write-scope)

- `internal/core/config/config.go` + `config_test.go`, `ssrf_test.go` (mới)
- `internal/core/upstream/{upstream.go,direct.go,direct_test.go(mới)}`
- `internal/core/executor/{executor.go,stream.go}`
- `internal/core/models.go`, `internal/core/authflow.go`, `internal/core/credsec_test.go` (mới)
- `internal/providers/providers.go`
- `poc/tests/integration.sh` (block T15), `poc/host/start_host.sh` (`-ef` guard cho restart)

## Còn lại / khuyến nghị

- DNS rebinding vẫn là khoảng hở thực sự trên transport của host — nếu Phase sau cần, cần cơ chế pin-IP hoặc egress proxy phía host (ngoài write-scope lane này).
- `internal/management/**` hiện đang được lane khác chỉnh (validation bounds, id charset API-side) — các thay đổi đó nằm ngoài báo cáo này nhưng đã nằm trong binary đã verify.
