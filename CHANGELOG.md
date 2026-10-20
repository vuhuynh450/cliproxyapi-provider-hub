# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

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
