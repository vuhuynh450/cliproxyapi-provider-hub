# PHASE 2 — Final Report & Release Readiness (v0.1.1)

Ngày: 2026-10-20 · Base: `9dede42` (v0.1.0) → HEAD `7dc74c5` + release prep
Host: CLIProxyAPI v8.0.35 (`ae3ee3be`) · Go 1.27.3 · linux/amd64 · CGO on
Report: Milestone 5 — tổng hợp các lane Phase 2 + quyết định release.

## 1. Tổng quan

Phase 2 = hardening pass trên v0.1.0 (không feature mới cho user):

- **M1 Baseline** (`PHASE2_BASELINE.md`) — re-verify v0.1.0 sạch: 62/0/2
  integration, vet/test clean. Không regression trước khi harden.
- **M2 Security** (lane **B1** `PHASE2_SECURITY_B1.md`, lanes **B2+B3**
  `PHASE2_SECURITY_B23.md`) — audit management surface, SSRF matrix,
  redirect guard, credential lifecycle; thêm T15 integration block.
- **M3 Protocol compat** (`PROTOCOL_COMPATIBILITY.md`) — ma trận
  client-protocol × plugin (28 checks).
- **M4 Stability** (`PHASE2_STABILITY.md`) — lanes E (reliability/
  concurrency E1–E17) + F (quota/count-tokens semantics); 3 production
  bugs tìm & fix.
- **Phase C** (`OLLAMA_CLOUD_LIVE_TESTS.md`) — live-Ollama harness:
  **BLOCKED** (không có `OLLAMA_API_KEY`; harness sẵn sàng).
- **M5 (report này)** — release readiness v0.1.1.

Verification level chú thích: **verified-host** = chạy trên CLIProxyAPI
thật + plugin .so; **verified-mock** = upstream giả; **verified-live-
ollama** = upstream `ollama.com` thật; **not-tested** = chưa chạy được.

## 2. Files thay đổi (`git diff --stat 9dede42..HEAD`)

Production code (logic):

| File | Thay đổi | Lane |
|---|---|---|
| `internal/core/config/config.go` (+144) | SSRF matrix: `parseIPv4Loose`, `looksNumericHost`, userinfo/port/trailing-dot, 192.0.0.0/24+Teredo+6to4, `validateInstanceID` | B2/B3 |
| `internal/core/upstream/direct.go` (+49), `upstream.go` (+24) | `CheckRedirect` guard + `WithAllowPrivate` ctx key | B2 |
| `internal/core/executor/executor.go` (+10), `stream.go` (+43) | BUG-E1 empty-body 502; BUG-E2 malformed-SSE hard error; stamp `WithAllowPrivate` | B2/E |
| `internal/core/authflow.go` (+24), `models.go` (+10) | corrupt-minted prune; disabled/deleted → 0 models | B3 |
| `internal/management/management.go` (+165), `ui.go` (+42) | createIDRe/refIDRe, keys/models bounds, trailing-data/empty-patch/invalid_body, error sanitize, security headers, CSP/XFO, esc(`'`), opt-in CPAMC key import | B1 |
| `internal/providers/ollamacloud.go` (+8), `providers.go` (+6) | BUG-E3 balance doc shape; stamp `WithAllowPrivate` cho aux calls | B2/F |

Tests / harness / docs:

- `internal/**` test files: `config_test`, `ssrf_test`(mới), `credsec_test`(mới),
  `direct_test`(mới), `executor_test`, `manage_test`, `management_test`,
  `service_test`, `balance_test`(mới), `dynamic_test` — tổng ~1300 dòng.
- `poc/tests/`: `integration.sh` +168 (T15a–T15e4), `security_mgmt.sh`(mới 467),
  `stability.sh`(mới 768), `protocol_compat.sh`(mới 411), `live_ollama.sh`(mới 299);
  `poc/mocks/main.go` +237 (failure fixtures, throttle, balance per-key);
  `poc/host/start_host.sh` +6 (`-ef` restart guard).
- `docs/`: PHASE2_*.md, PROTOCOL_COMPATIBILITY.md, OLLAMA_CLOUD_LIVE_TESTS.md,
  UPGRADE.md, report này; DECISIONS D25–D28; LIMITATIONS append.

Tổng: **34 files, +4682/−70** trước release prep.

## 3. Security findings & fixes (B1 + B2/B3)

| # | Finding | Severity | Fix | Verify |
|---|---|---|---|---|
| S-1 | SSRF: IPv4 non-canonical (decimal/hex/octet/short) bypass literal check | High | `parseIPv4Loose` + `looksNumericHost` | unit ssrf_test + T15a 42-case, verified-mock |
| S-2 | Redirect "public → 302 → private/link-local" trên Direct transport | Medium | `CheckRedirect` per-hop ValidateUpstreamURL + cap 10 (D25) | `direct_test`, verified-mock |
| S-3 | Orphan credential của instance disabled/deleted vẫn publish models | Medium | `ModelsForAuth` → 0 models (B3) | credsec_test + T15e*, verified-host |
| S-4 | File corrupt dưới minted-name: dead credential, chặn re-mint | Medium | prune + re-mint (D26) | credsec_test, verified-host |
| S-5 | Path-traversal-shaped instance id (`..`, `._-`, `a%2Fb`) | High | `validateInstanceID` ≥1 alnum + charset gates | T15c, verified-host |
| S-6 | Management create quá permissive: empty keys silently dropped; `keys[]`/`models` không bounds; trailing data; empty PATCH convert config-owned→UI-managed | High | createIDRe/refIDRe (D28), bounds, `dec.More()`, `empty_patch` | B1 units + security_mgmt.sh 70/70, verified-host |
| S-7 | `errResp` echo internals (path/stack leak) | Low-Med | generic "internal error" cho non-structured error | `TestHandleGenericErrorSanitized` |
| S-8 | UI: thiếu nosniff/no-store/referrer; clickjacking (no frame-ancestors/XFO); `esc()` thiếu `'`; CPAMC localStorage auto-probe không consent | Med | headers + CSP/XFO + esc(`'`) + opt-in import | S2*/S3*/S4* PoC, verified-host |
| S-9 | Redaction: nguy cơ key leak qua views | (audit) | `MaskKey`+filename-hash only; sweep test `TestMgmtRedactionSweep` | S7/S8 PoC, verified-host |

DNS-rebinding trên host transport: **không claim** — validation-time check
là best-effort (LIMITATIONS, khuyến nghị pin-IP/egress proxy phía host).

## 4. Stability fixes (BUG-E1/E2/E3) — D27

| Bug | Symptom | Fix | Verify |
|---|---|---|---|
| E1 | 2xx + body rỗng forwarded như success giả | `502 upstream_error` non-retryable | `TestExecuteEmptyBodyIsBadGateway`, E11/E11b, verified-mock+host |
| E2 | SSE malformed/truncated đóng như success | fragment verbatim + error doc + `finish(error)` | executor_test (3 cases), E8/E9/E10, verified-mock+host |
| E3 | `/api/balance` scalar chấp nhận làm balance | chỉ object/array doc; scalar→per-entry error | `TestBalanceFailureModes`, `TestFetchQuotaFailureModes` |

## 5. Baseline trước/sau

| Metric | v0.1.0 (M1 baseline) | v0.1.1 (M5) |
|---|---|---|
| `go vet ./...` | PASS | PASS |
| `go test -race ./...` | 8→9 pkg PASS | 9 pkg PASS |
| `gofmt -l` | clean | clean* |
| Integration (files) | 62/0/2 | **70/0/2** (+T15 block) |
| Integration (save) | 62/0/2 | 70/0/2 |
| security_mgmt.sh | — | 70/0/0 |
| stability.sh | — | 32/0/1 |
| protocol_compat.sh | — | 28/0/0 |
| `govulncheck` | — | **No vulnerabilities found** |
| SKIP | T13c, T13d | T13c, T13d (env-limited, unit covered) |

*`internal/providers/balance_test.go` có whitespace violation (alignment +
trailing newline) — `gofmt -w` formatting-only, không đổi semantics.

## 6. Ollama live tests — **BLOCKED**

`OLLAMA_API_KEY` không có trong env → Phase C không thể chạy calls thật.
Harness `poc/tests/live_ollama.sh` hoàn chỉnh (fail-closed, budget ≤15,
auto-pick model, key mask) và **mock-verified 3×**: 11–12 PASS / 0 FAIL.
Checklist khi unblock: `OLLAMA_CLOUD_LIVE_TESTS.md` — C1–C5 all PENDING,
đặc biệt C3c (finish_reason trước [DONE]) và C4a (arguments type) là hai
open question thật của RESEARCH-OLLAMA §8–13.

## 7. Protocol compat matrix (tóm tắt — `PROTOCOL_COMPATIBILITY.md`)

**28 PASS / 0 FAIL**, verified-host + verified-mock:

- `/v1/chat/completions`, `/v1/completions` — native path, full.
- `/v1/messages`, `/v1/responses`, `/v1beta/*` — host-translated path,
  non-stream + stream + tools đều 200; SSE prefix table đúng.
- `/v1/embeddings` — route không tồn tại trong host v8.0.35 (N/A).
- `/v1/images`, `/v1/audio/speech` — 400 model-gated (đúng).
- NOTE-1: mock không emit `finish_reason` → host CloseError append error
  frame sau `[DONE]` — **mock artifact**, upstream thật có finish_reason.
  C3c sẽ xác nhận trên live.

## 8. Concurrency / regression (lane E)

`stability.sh` **32/0/1** trên production `.so`: 50-req mixed burst 0×5xx
(p50 16ms); 10 SSE + client-abort + hung upstream → conn released; 429/503
failover + cooldown đúng; RST mid-stream → error frame không [DONE];
DELETE instance + PUT rotate + PATCH config mid-burst không panic, không
key-leak; restart persist managed+disabled; panic sweep 0. SKIP E17c —
covered bởi T15e family.

## 9. Release artifact v0.1.1

```
make build   → provider-hub-v0.1.1.so                 (11,690,864 B)
make release → dist/provider-hub-v0.1.1-linux-amd64.so (11,672,520 B)
               + provider-hub-v0.1.1-linux-amd64.sbom.txt
               + checksums.txt
```

- Build: **manylinux2014** container (gcc 10.2.1) → glibc ≤ 2.17 baseline
  (max observed: `GLIBC_2.3.2` symbol req) — khớp CLIProxyAPI release.
- `nm -D` → `cliproxy_plugin_init` **exported** ✅
- `sha256sum -c checksums.txt` → **OK** ✅
- SHA256 `.so`:
  `46e431368f02eb29f52b93335b3795c1f6f8d6cbe717402798b2e4d2302601ca`
- SBOM: `go version -m` — mod `…7dc74c5+dirty` (dirty = Makefile/docs
  release edits sau commit), dep duy nhất `gopkg.in/yaml.v3 v3.0.1`.
- Secrets sweep `dist/`: clean — chỉ placeholder `sk-...` trong UI HTML và
  code string `"Bearer "`; không key thật.
- Version embed: `PluginVersion=0.1.1`, `main.pluginVersion=0.1.1`;
  `schema_version` = **6** (unchanged, `internal/cliproxy/wire.go:16`).
- ABI: plugin id `provider-hub` (host strip `-v0.1.1`).

### Integration trên release artifact

`bash poc/run_poc.sh -so "$PWD/dist/provider-hub-v0.1.1-linux-amd64.so"`
(files mode) → **70 PASS / 0 FAIL / 2 SKIP** ✅ (2026-10-20, host v8.0.35;
SKIP = T13c/T13d env-limited, unit-covered — giống baseline). Host+mocks
đã stop sạch sau run.

## 10. CI workflows

`.github/workflows/ci.yml`: gofmt-gate, `go vet`, `go test -race`,
`make build`, export check `nm -D provider-hub-v*.so | grep
cliproxy_plugin_init` — glob versioned, **đúng với mọi VERSION**, không
hardcode. `.github/workflows/release.yml`: tag `v*` → `make release
VERSION=${GITHUB_REF_NAME#v}` → verify + `sha256sum -c` + upload artifact
`provider-hub-<tag>` — **đúng**, không fix. Scripts `release.sh`/
`build_all.sh`: không lỗi rõ ràng.

## 11. P0/P1/P2 còn lại

| P | Item | Trạng thái |
|---|---|---|
| P0 | Ollama live-ollama real calls (Phase C) | **BLOCKED** — chờ `OLLAMA_API_KEY`; harness ready, mock-verified |
| P0 | Multi-node shared secret (O3) | OPEN — documented LIMITATIONS; `sig` fail cross-replica, cần shared-secret mechanism |
| P1 | DNS-rebinding trên `host.http.*` | OPEN — host-side pin-IP/egress proxy; plugin-side là best-effort |
| P1 | `internal/core/manage.go` persist_error leak absolute path | LOW — admin-only surface; gợi ý mask path (lane sở hữu manage.go) |
| P1 | `CreateInstance` direct-call bypasses `validateSpec` | LOW — `BuildInstance` vẫn bắt lỗi nặng; nhân validate vào backend khi merge |
| P2 | `script-src 'unsafe-inline'` trên `/ui` | OPEN — bắt buộc bởi single-file UI; nới khi tách asset |
| P2 | `Retry-After` không forward structural | OPEN — envelope không có trường (LIMITATIONS) |
| P2 | `count_tokens` là estimate len/4 | BY-DESIGN — documented |
| P2 | Stream-open failure mất response headers | OPEN — host stream bridge không trả (LIMITATIONS) |
| P2 | `/v1/responses` GET websocket, `/v1beta/interactions` sâu | NOT-TESTED — ngoài scope probe |
| P2 | darwin/amd64 | EXCLUDED by design (golang/go#38692) |

## 12. Release-readiness verdict

| Gate | Kết quả |
|---|---|
| Build + release artifact | ✅ manylinux, exports OK, checksums OK |
| Version bump nhất quán | ✅ Makefile 0.1.1, ldflags embed, filename versioned |
| ABI/schema compat | ✅ `cliproxy_plugin_init` + `schema_version 6` + id `provider-hub` |
| Unit/vet/fmt | ✅ 9 pkg race PASS, vet clean, gofmt clean |
| Integration trên release `.so` | ✅ **70 PASS / 0 FAIL / 2 SKIP** (files mode) |
| Dependency vulns | ✅ govulncheck: none (yaml.v3 + check.v1 test-only) |
| Secrets in package | ✅ clean |
| CI workflows | ✅ đúng, không cần sửa |
| Docs | ✅ CHANGELOG, UPGRADE, DECISIONS D25–D28, LIMITATIONS |
| Backward compat | ✅ không breaking; additive/reject-invalid validation (UPGRADE.md liệt kê) |
| Known gaps | Live-ollama BLOCKED (env), DNS-rebinding P1 (host-scope) — không chặn release |

**VERDICT: GO — v0.1.1 ready for release** trên linux/amd64, với hai caveat
đã-documented ở trên (không phải blocker).
