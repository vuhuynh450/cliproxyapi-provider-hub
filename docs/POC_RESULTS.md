# POC RESULTS — provider-hub v0.1.0-poc

Ngày: 2026-10-20. Host: CLIProxyAPI **v8.0.35** (commit `ae3ee3be`), binary Linux amd64.
Plugin: `provider-hub.so` (~11MB, CGO c-shared, Go 1.27.3).

## Test matrix

| Mode | Command | Kết quả |
|---|---|---|
| files (auth seed sẵn) | `bash poc/run_poc.sh` | **22 PASS / 0 FAIL** |
| files (auth-dir dơ từ run trước) | `bash poc/run_poc.sh` | **22 PASS / 0 FAIL** |
| save (mint qua `host.auth.save`) | `bash poc/run_poc.sh -mode save` | **22 PASS / 0 FAIL** |

Raw log: `poc/RESULTS.md` (regenerate mỗi run). Test cases: `poc/tests/integration.sh` (T0–T9, 22 check).

## Acceptance criteria (§11) — trạng thái

- [x] Build được `provider-hub.so` — `CGO_ENABLED=1 go build -buildmode=c-shared`
- [x] Host load thành công — `plugin.register` OK, capabilities đủ
- [x] Cả hai mock upstream hoạt động — 9901/9902
- [x] Models prefix phân biệt — `ollama-cloud/m1,m2` vs `provider-b/m1`
- [x] Credentials không cross-use — T2c/T3c PASS: request ollama-cloud không chạm 9902 và ngược lại
- [x] Executor nhận đúng selected credential — `ExecutorRequest` mang `StorageJSON`/`AuthMetadata`/`AuthAttributes`
- [x] Conductor chọn credential theo model — T2/T3: model `provider-b/m1` nhận `pb-*`, không bao giờ `oc-*`
- [x] Round-robin multi-key — T4: 4 request → oc-key-1 ×2, oc-key-2 ×2
- [x] Cooldown khi 429 — T5: key lỗi cooldown, host retry sang key còn lại, request vẫn thành công
- [x] Streaming — T6: SSE `data:` + `[DONE]` qua `host.stream.emit`
- [x] Runtime provider/model update — T7: file-drop auth → `ollama-cloud/m3` xuất hiện ~1s, callable ngay
- [x] Không leak API key — T8b PASS sau fix (filename hash, `/status` masked)
- [x] Integration test với binary thật — `poc/tests/integration.sh`

## Quyết định kiến trúc đã chứng minh

| Giả thuyết | Kết quả | Bằng chứng |
|---|---|---|
| Một executor `provider-hub` phục vụ nhiều upstream | ✅ | T2/T3 |
| Per-auth model scoping ngăn cross-provider credential | ✅ | `supportsModel`/`ensureModelLocked`; T2c/T3c + defense-in-depth T9 |
| `host.auth.save` → runtime auth → conductor ngay | ✅ | save mode 22/22; T7 (file-drop ~1s visible) |
| `executor_model_scope:"oauth"` cần thiết | ✅ | Chọn sau phân tích `service_executors.go:508`; không launder catalog |
| Model discovery động không cần `model_router` | ✅ | `model.for_auth` per-auth + route tự động qua conductor |
| Panic-free ABI boundary | ✅ | `recover` mọi handler |
| Management UI nhúng khả thi | ✅ | `/v0/resource/plugins/provider-hub/ui` public HTML + `/v0/management/plugins/provider-hub/status` authed |

## Rủi ro / giới hạn ghi nhận từ POC

1. **Secret mint HMAC phải persist** — random-per-boot làm file minted cũ thành `bad-sig`. Đã fix bằng `.provider-hub-secret` (0600) trong auth-dir; watcher chỉ đọc `*.json` nên an toàn (`internal/watcher/events.go:75`).
2. **Watcher race nhỏ** giữa `host.auth.save` (empty→write) — vô hại nhờ event thứ hai; auth mới visible sau `ModelsForAuth` (async ~1s).
3. **Cooldown là per-(auth,model), không nhận `Retry-After`** từ plugin — `rpcError` chỉ giữ code/message/status (`rpc_client.go:45-60`). Plugin gửi `error.code="force_cooldown"` khi cần ép cooldown.
4. **`host.auth.delete` không tồn tại** — xóa = `os.Remove` file trong auth-dir, watcher pick-up.
5. **`net/http` trực tiếp** trong POC — production phải chuyển `host.http.*` để đi qua proxy/log/WireProfile của host (debt).
6. **`sig` chỉ chống tamper ngẫu nhiên**, không phải định danh credential tuyệt đối — nếu cần non-forgeable binding mạnh hơn, thêm `instance` trong key name convention hoặc mã hóa StorageJSON.
7. **`model.static` không refresh**: models runtime mới cần `model.for_auth` (per-auth) hoặc `response_interceptor` rewrite `/v1/models` nếu muốn catalog tổng.
8. **Plugin config `Raw` map passthrough**: `plugins.configs.provider-hub.*` → `config_yaml` bytes — mọi trường tùy ý dưới `<id>` đều truyền được; `enabled`/`priority` được host tách riêng.
9. **CPAMC auth**: `/v0/resource/...` public → không nhúng secret vào HTML; `/v0/management/...` cần `Authorization: Bearer <secret-key>` (browser fetch cùng origin OK nhờ CORS `*`).
10. **`count_tokens`** với scope oauth chưa verify — có thể cần khai `token_counter` hoặc chấp nhận host fallback.

## Files POC

```
poc/
├── CONTRACT.md            # contract 2 lane
├── run_poc.sh             # orchestrator (files|save)
├── RESULTS.md             # output mới nhất (gitignored)
├── plugin/                # module riêng `poc/provider-hub`
│   ├── cmd/provider-hub/  # ABI glue (main/wire/dispatch/host)
│   ├── internal/hub/      # config/auth/models/executor/management/service
│   └── Makefile, SMOKE.md
├── mocks/                 # mock-upstream binary (stdlib)
├── host/                  # config.yaml template + start_host.sh
├── tests/integration.sh   # T0–T9 assertions
└── runtime/               # gitignored
```
