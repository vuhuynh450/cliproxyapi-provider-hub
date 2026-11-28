# POC harness — provider-hub

Chứng minh end-to-end trên host **CLIProxyAPI v8.0.35 thật**: 2 mock
upstream (OpenAI-compat), seed credential, conductor native, integration
script. Production plugin là `provider-hub.so` ở repo root; `.so` mặc định
của harness là POC artifact `poc/plugin/provider-hub.so` (read-only, thiếu
discovery/management → các check T10–T14 sẽ SKIP).

## Chạy

```sh
# Production plugin (khuyên dùng):
make integration                # = build root .so + run_poc.sh -so ... -mode files
make integration MODE=save      # credential mint qua host.auth.save (không seed)

# Trực tiếp:
bash poc/run_poc.sh                       # files mode, .so mặc định = poc/plugin
bash poc/run_poc.sh -mode save            # save mode (auth-dir trống)
bash poc/run_poc.sh -so ./provider-hub.so # chỉ định .so
bash poc/run_poc.sh --no-tests --keep-up  # chỉ dựng stack, để chạy debug tay

# Chỉ test trên stack đang chạy:
bash poc/tests/integration.sh
```

Env: `CLIPROXY_BIN` (host binary, default
`/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`), `PLUGIN_SO`,
`HOST_PORT=18317`, `MOCK_A/B`, `CLIENT_KEY=poc-client-key`,
`MGMT_KEY=poc-mgmt-key`, `RUNTIME_POLL=60`, `PLUGIN_WAIT=30`.

## Kết quả mới nhất

`poc/RESULTS.md` — regenerate mỗi run (gitignored). Integration gần
nhất (v0.8.0): **106 PASS / 2 FAIL / 1 SKIP** — 2 fail flake fixture
`cc-pause` (T17m1, T17e — stateful trên mock :9903), skip T13d host
reload (unit-covered). Chi tiết nhóm test: `docs/TESTING.md`.

## Layout

```
poc/
├── CONTRACT.md            # contract 2-lane của POC
├── RESULTS.md             # output mới nhất (gitignored)
├── host/
│   ├── config.yaml        # template config host (placeholder __POC_ROOT__)
│   └── start_host.sh      # render config + stage .so + start/stop host :18317
├── mocks/                 # mock-upstream binary nguồn Go (stdlib)
│   ├── main.go
│   └── bin/mock-upstream  # artifact (gitignored)
├── plugin/                # module POC riêng (seed của production build)
│   └── provider-hub.so    # POC artifact — read-only, không production
├── tests/integration.sh   # T0–T14 assertions (62 check)
└── runtime/               # gitignored: config.rendered.yaml, auth/,
                           #   plugins/, host.log, mock-*.log
```

## Modes

- **files** (default): `start_host.sh` seed 3 auth file vào
  `runtime/auth/` → host watcher → `auth.parse`.
- **save**: auth-dir trống → plugin tự mint qua `host.auth.save`.

Cả hai mode phải cho cùng kết quả (verified 62/0/2).

## Notes

- Mock debug endpoints (`/__debug/requests`, `add_model`, `add_key`,
  `open_streams`, …) — xem `docs/TESTING.md`.
- Host re-materialize auth file đã registered sau `rm` — xóa đúng cách qua
  `DELETE /v0/management/auth-files?name=` rồi `rm` (helper
  `del_auth_file` trong `integration.sh`).
- POC config dùng `adapter: openai-chat` + `hub-adapter: ollamacloud` cho
  instance `ollama-native` — `hub-adapter` chỉ tồn tại vì POC plugin chỉ
  chấp nhận `openai-chat`; production config chỉ cần `adapter:`.
