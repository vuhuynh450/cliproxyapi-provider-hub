# RESEARCH — CLIProxyAPI Plugin System & Ollama Cloud

Mục tiêu: tổng hợp các kết quả nghiên cứu nền tảng cho `provider-hub` — Single Native Plugin Multi-Provider.

**Phiên bản mục tiêu: CLIProxyAPI v8.0.35** (commit `ae3ee3be`).

## Báo cáo chi tiết

| File | Nội dung |
|---|---|
| `docs/research/RESEARCH-SDK.md` | Cơ chế plugin ABI, capabilities, auth/conductor, streaming, config, lifecycle — nguồn source v8.0.35 |
| `docs/research/RESEARCH-POC.md` | Deep-dive POC: `host.auth.save`, per-auth model scoping, `ExecutorRequest` fields, runtime add/remove |
| `docs/research/RESEARCH-MGMT-UI.md` | Management API + ResourceRoute, CPAMC iframe integration, security model |
| `docs/research/RESEARCH-OLLAMA.md` | Ollama Cloud API contract: base URLs, auth, `/api/tags` shape, `/v1/chat/completions`, tools, streaming, limits |

## Source code tham chiếu

Clone tại `/tmp/opencode/research/sdk/` (ephemeral — chỉ dùng để tra cứu):
- `CLIProxyAPI/` @ v8.0.35
- `cliproxyapi-ollama-plugin/` @ deec399 — blueprint ABI glue + discovery loop
- `opencode-go-cliproxyapi/` @ e8d3e36 — mẫu `auth_provider` + scope `oauth`

## Phát hiện then chốt (đã xác minh từ source)

1. **1 file `.so` = 1 plugin ID = 1 executor↔1 provider key.** Không có cơ chế multi-provider-per-file ngoài thiết kế `provider-hub` (một provider key chung + per-auth scoping).
2. **`Auth.Metadata/Attributes` + `ModelsForAuth`** tạo per-auth model scoping qua `scheduler.go:1189-1199` (`supportsModel`/`ensureModelLocked`) → credential isolation by-construction.
3. **`executor_model_scope: "oauth"`** bắt buộc để `model.static` không launder model sang mọi auth (`appendPluginModels` `service_executors.go:508`).
4. **`host.auth.save`** mint auth runtime đồng bộ (`auth_callbacks.go:297-466`); watcher auth-dir → `ModelsForAuth`. Không có `host.auth.delete` → xóa bằng `os.Remove` trên file trong auth-dir.
5. **Plugin mặc định disabled** (`plugins.configs.<id>.enabled` default false).
6. **`model.static` không auto-refresh** — chỉ startup/config-apply. Dynamic models cần `model.for_auth` per-auth + route claim (không cần `model_router` nếu muốn giữ conductor).
7. **Streaming**: async qua `host.stream.emit/close` với `stream_id`; chunk format phụ thuộc `request_path`.
8. **`host.http.*`** callbacks đi qua transport policy host (proxy/logging) — POC dùng `net/http` trực tiếp (debt).
9. **Panic → fuse toàn plugin** — bắt buộc `recover` mọi RPC boundary.
10. **darwin/amd64 unsupported** (golang/go#38692). Linux amd64/arm64, darwin/arm64, windows/amd64 OK.
11. **`management` capability**: `routes[]` authenticated (management key), `resources[]` public GET (CPAMC iframe), `menus` thuộc `resources[].Menu`. `schema_version:6` bắt buộc cho JSON response không bị escape.

## Câu hỏi còn mở → phải POC (trạng thái sau POC: xem `POC_RESULTS.md`)

- `executor.count_tokens` với per-auth scoped models.
- `model.static` catalog laundering — **đã giải quyết bằng scope `oauth`**.
- Watcher bắt buộc cho path `host.auth.save` → `ModelsForAuth` — **đã verify: watcher bật default**.
- `plugin.reconfigure` đổi capabilities giữa chừng — chưa test.
- Credential binding khi file bị sửa tay — **đã giải quyết bằng sig + config-binding**.
