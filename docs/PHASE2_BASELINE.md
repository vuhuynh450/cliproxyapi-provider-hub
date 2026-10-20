# PHASE 2 — Baseline Verification (2026-10-20)

Independent re-verification của v0.1.0 trước khi hardening.

## Environment

- Go 1.27.3 (`~/.local/go`), CGO enabled, gcc 13.3, linux/amd64.
- CLIProxyAPI v8.0.35 binary (commit `ae3ee3be`), `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`.
- Repo clean tại `9dede42` (v0.1.0) + commit untrack header.

## Results

| Check | Command | Result |
|---|---|---|
| `go vet ./...` | | ✅ PASS |
| `go test -race -count=3 ./...` | | ✅ 8 packages PASS |
| `make build` | | ✅ `provider-hub-v0.1.0.so` 11.66MB, `cliproxy_plugin_init` exported |
| Integration — clean auth-dir | `rm -rf poc/runtime && run_poc.sh -so` | ✅ **62 PASS / 0 FAIL / 2 SKIP** |
| Integration — dirty auth-dir (run kế tiếp) | `run_poc.sh -so` | ✅ **62 PASS / 0 FAIL / 2 SKIP** |
| Integration — save mode | `run_poc.sh -so -mode save` | ✅ **62 PASS / 0 FAIL / 2 SKIP** |
| `make release` + `sha256sum -c` | dist/ | ✅ artifact 11.64MB + SBOM + checksums OK |

SKIP: T13c (alternate client path — host không expose `/v1/responses`,`/v1/messages`), T13d (host config reload qua file — thay bằng T14c/d qua management API).

## Phát hiện

- Không có regression. Không cần sửa trước Milestone 2.
- Live Ollama API key: **không có trong env** → Phase C sẽ ở trạng thái BLOCKED cho calls thật (harness vẫn được xây).
