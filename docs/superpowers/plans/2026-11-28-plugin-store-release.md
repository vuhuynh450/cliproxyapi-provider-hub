# Public Plugin Store Distribution — Implementation Plan

> **For agentic workers:** Validate each task's artifact locally before moving on. Steps use checkbox syntax.

**Goal:** Distribute Provider Hub through a public GitHub-hosted CLIProxyAPI plugin registry and automated tag-driven release pipeline, without a private web server.

**Architecture:** `registry.json` at repo root (schema v1, `github-release` install) points at the repository; GitHub Releases carry per-platform ZIPs + `checksums.txt`. A matrix release workflow builds/tests/packages/publishes. Existing `scripts/release.sh`, `scripts/build_all.sh`, `Makefile`, and `.github/workflows/ci.yml` are reused.

**Tech Stack:** Go 1.26 (c-shared/cgo), bash, GitHub Actions (`actions/checkout`, `setup-go`, `upload-artifact`, `gh release`), CLIProxyAPI plugin store schema v1/v2.

**Spec:** User task in session (Public GitHub Plugin Registry & Automated Release Pipeline).

## Global Constraints

- Plugin ID stays `provider-hub`.
- Supported platforms: linux/amd64 (required), linux/arm64, darwin/arm64, windows/amd64; darwin/amd64 excluded.
- ZIP root contains `provider-hub.so|.dll|.dylib`.
- No secrets/credentials/local IPs in registry or repo.
- No business-logic/UI changes.
- No push, repo visibility change, or stable release publish without user approval.

## Review Focus

- Registry must parse on the host version actually used (schema v1 + github-release).
- Release assets must match `<id>_<version>_<goos>_<goarch>.zip` exactly or install fails.
- Cross-compiled c-shared artifacts can be invalid even when `go build` exits 0 (toolchain/glibc).
- Workflow must never publish when tests or packaging fail.
- Installation/update must preserve plugin config, auths, and model IDs.

---

### Task 1: Registry + local validator

**Files:**
- Create: `registry.json`
- Create: `scripts/validate_registry.sh`
- Test: run validator against CLIProxyAPI v8.1.4 source semantics.

Steps:
- [x] Write `registry.json` with schema_version 1, id `provider-hub`, name/description/author/repository/homepage/tags/license (Apache-2.0, LICENSE exists), no version, no logo.
- [x] Write `scripts/validate_registry.sh` using `jq`/python to assert required fields, HTTPS-only URLs, no localhost/private IPs, id/plugin mapping.
- [x] Run validator; expect PASS.

### Task 2: Release packaging

**Files:**
- Modify: `scripts/release.sh` (support `CC`, keep raw artifact)
- Create: `scripts/package_plugin_store.sh` (zip + checksums)
- Modify: `Makefile` (`plugin-package` target)
- Test: local linux/amd64 package.

Steps:
- [x] `package_plugin_store.sh <version> <goos> <goarch> <so-path> <out-dir>` copies library as `provider-hub.<ext>`, zips as `provider-hub_<version>_<goos>_<goarch>.zip`, verifies root entry, writes/updates `checksums.txt` (sha256sum format).
- [x] Run it for the local linux/amd64 build; assert zip listing + `sha256sum -c`.

### Task 3: Release workflow refactor

**Files:**
- Modify: `.github/workflows/release.yml`

Steps:
- [x] Add tag validation (`vX.Y.Z` + version consistency with Makefile/VERSION and plugin ldflags).
- [x] Test/vet/race job on ubuntu; build matrix: linux/amd64, linux/arm64, windows/amd64 on ubuntu with cross compilers, darwin/arm64 on macos-14; package each; upload artifacts.
- [x] Publish job: only on tag push, `contents: write`, download artifacts, verify checksums, `gh release create` with generated notes. Fail closed if any build/test failed.
- [x] `workflow_dispatch` validates/builds but never creates a release.
- [x] YAML lint via `python -c yaml.safe_load` or `actionlint` if available.

### Task 4: Security audit

**Files:**
- Create: `docs/PLUGIN_STORE_RELEASE.md` (distribution, security audit, rollback, migration plan)

Steps:
- [x] Scan tracked files + all 75 commits for key/token/private-key patterns; inspect `.env.example`, configs, fixtures.
- [x] Record findings (redacted) and confirm no secrets; check license/dependency posture.
- [x] Document public-readiness checklist and rotation/history-cleanup recommendation if needed.

### Task 5: Documentation

**Files:**
- Modify: `README.md`
- Create/modify: `docs/PLUGIN_STORE_RELEASE.md`

Steps:
- [x] Add install/update/rollback/manual/troubleshooting sections with registry URL and YAML snippet.
- [x] List supported platforms + minimum CLIProxyAPI version (v8.0.35 verified; plugin-store path used by v8.1.4).
- [x] Document release process and local registry migration (keep 18099 until public install verified).

### Task 6: Verification + checkpoints

Steps:
- [x] `go test ./...` (or scoped without legacy WIP), `go vet`, `make build`, package, checksum verify.
- [x] Local staging: serve `registry.json`+ZIP over HTTP and install on PoC 18317 (already proven pattern), confirm hot reload/config retention.
- [x] Update + rollback staging test (0.8.0→0.9.0→0.8.0), models/auths/config preserved.
- [x] Create checkpoint commits only for release-infra files; keep 0.8.0 WIP decisions explicit.
- [x] Stop before add-remote/push/create-repo/public/release.
