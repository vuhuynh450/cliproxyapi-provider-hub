# provider-hub.so — smoke notes

Build:

```sh
export PATH=$HOME/.local/go/bin:$PATH
cd poc/plugin
make build          # CGO_ENABLED=1 go build -buildmode=c-shared
nm -D provider-hub.so | grep cliproxy_plugin_init
```

Copy `provider-hub.so` into the host `plugins.dir` (file name = plugin ID
`provider-hub`).

## ABI / wire quick facts (verified against CLIProxyAPI v8.0.35 source)

- Export `cliproxy_plugin_init(host_api*, plugin_api*)` → fills
  `cliproxy_plugin_api{abi_version:1, call, free_buffer, shutdown}`.
- All RPC = JSON envelope `{ok,result,error:{code,message,retryable,http_status}}`.
- `plugin.register`/`plugin.reconfigure` request: `{"config_yaml": <base64>, "schema_version": 6}`.
- Register response: `{"schema_version":6,"metadata":{...PascalCase...},"capabilities":{...,"executor_model_scope":"oauth"}}`.
- `management.register` result: `{"routes":[{Method,Path,Description}],"resources":[{Path,Menu,Description}]}` — no `menus` field; the CPAMC menu comes from `resources[].Menu`.
- `management.handle` request/response use PascalCase fields; `Body`/`RawJSON`/`StorageJSON`/`Payload`/`config_yaml` are base64 `[]byte` on the wire.
- `host.stream.emit` → `{"stream_id", "payload"(b64)}`; `host.stream.close` → `{"stream_id","error"}`.
- `host.auth.save` → `{"name":"*.json","json":<b64 raw file>}`; `host.auth.list` → `{"files":[{name,path,...}]}`.

## Credential file format (v2 — signed bindings)

```json
{"type":"provider-hub","kind":"provider-hub","instance":"<id>",
 "upstream_key":"<key>","name":"<label>","sig":"<hmac-hex32>",
 "models":["extra-model"],"disabled":false}
```

- `type`/`kind` = `provider-hub` — host dispatches the file to this plugin's
  `auth.parse` by the top-level `type` field.
- `sig` = `HMAC-SHA256(secret, instance + "\x00" + upstream_key)[:16B]`, hex;
  `secret` is a 32-byte key persisted at `<auth-dir>/.provider-hub-secret`
  (mode 0600; the watcher only reacts to `*.json` in auth-dir, so it is
  ignored). On boot the plugin loads the file if present, else generates a
  random secret and writes it — minted sigs stay valid across restarts. If
  auth-dir is undiscoverable the secret stays ephemeral and minted files are
  re-signed/pruned on the next reconcile.
- **Unsigned files are still accepted** (user-dropped runtime credentials)
  when the key is configured for the claimed instance OR not configured for
  any other instance; an unsigned key bound to a *different* configured
  instance is rejected at parse and again refused by the executor
  (`invalid_credential`) — no upstream call is made.
- Minted names are `provider-hub-<instance>-<shortid>.json` where `shortid`
  is a 10-hex sha256 fingerprint of the key — raw key material never appears
  in file names, labels, or `/status` output. The prune pass only removes
  files matching this minted naming scheme; foreign `provider-hub-*.json`
  files are left alone.

## Out-of-host smoke (optional)

The .so can be exercised without the host using a tiny C driver that
dlopens it and calls `cliproxyPluginCall` directly, e.g. `plugin.register`
with a fake config:

```sh
cat > /tmp/smoke.c <<'EOF'
#include <dlfcn.h>
#include <stdio.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct { void* ptr; size_t len; } buf_t;
typedef int (*call_fn)(char*, uint8_t*, size_t, buf_t*);
typedef void (*free_fn)(void*, size_t);
typedef void (*shutdown_fn)(void);
typedef struct { uint32_t abi; call_fn call; free_fn free_buffer; shutdown_fn shutdown; } plugin_api_t;
typedef int (*init_fn)(void*, plugin_api_t*);
typedef int (*host_call_fn)(void*, const char*, const uint8_t*, size_t, buf_t*);

static const char* payload = "{\"config_yaml\":\"ZW5hYmxlZDogdHJ1ZQppbnN0YW5jZXM6CiAgb2xsYW1hLWNsb3VkOgogICAgYmFzZS11cmw6IGh0dHA6Ly8xMjcuMC4wLjE6OTkwMQogICAga2V5czogW29jLWtleS0xXQogICAgbW9kZWxzOiBbbTFdCg==\",\"schema_version\":6}";

int main(void) {
    void* h = dlopen("./provider-hub.so", RTLD_NOW | RTLD_LOCAL);
    if (!h) { fprintf(stderr, "dlopen: %s\n", dlerror()); return 1; }
    init_fn init = (init_fn)dlsym(h, "cliproxy_plugin_init");
    plugin_api_t api; memset(&api, 0, sizeof api);
    // host api = NULL: host callbacks no-op (call_host_api returns 1)
    if (init(NULL, &api) != 0) return 2;
    buf_t resp = {0};
    int rc = api.call("plugin.register", (uint8_t*)payload, strlen(payload), &resp);
    if (resp.ptr) { fwrite(resp.ptr, 1, resp.len, stdout); fputc('\n', stdout); api.free_buffer(resp.ptr, resp.len); }
    api.shutdown();
    return rc;
}
EOF
cc -o /tmp/smoke /tmp/smoke.c -ldl
/tmp/smoke
```

Note: `host` is NULL so `host.auth.save` mint fails gracefully (recorded in
`/status` as `mint_issues`) — the plugin still registers.
