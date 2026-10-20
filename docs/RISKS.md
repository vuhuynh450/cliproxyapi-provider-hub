# RISKS — provider-hub

| # | Rủi ro | Mức | Mitigation / trạng thái |
|---|---|---|---|
| R1 | `host.auth.save` reentrancy trong `plugin.register` | Trung | Đã verify OK trong save mode (22/22); giữ soft-fail + reconcile retry |
| R2 | Secret HMAC mất → mọi file minted thành bad-sig | Đã xử lý | Persist `.provider-hub-secret` 0600; reconcile prune bad-sig + re-mint (POC run 5 PASS) |
| R3 | Credential file ngoài (unsigned, adhoc) — trusted bởi file-drop design | Trung | Rõ ràng trong docs: file-drop = trust path; executor check `foreign-key` reject key của instance khác |
| R4 | `model.static` staleness / launder | Đã xử lý | scope `oauth` + per-auth `model.for_auth` |
| R5 | Watcher delay auth→model visible (~1s quan sát) | Thấp | Async by design; UI báo "đang đồng bộ" |
| R6 | Panic fuse toàn plugin | Đã xử lý | recover mọi handler + pump goroutine |
| R7 | `net/http` trực tiếp bypass host transport policy | Đã lên kế hoạch | Task 1 chuyển `host.http.*` |
| R8 | SSRF qua custom base-url trong UI | Cao nếu bỏ qua | Default deny private ranges; HTTPS only; flag allow_private_upstream; validate + warn |
| R9 | Resource routes public → leak data | Đã xử lý | Chỉ serve HTML shell; mọi data qua authenticated routes |
| R10 | darwin/amd64 không chạy được (Go c-shared TLS) | Đã ghi nhận | Không build; LIMITATIONS.md |
| R11 | `.so` image không unload → memory +1 mỗi update | Thấp | Versioned filename; restart định kỳ |
| R12 | Plugin không truyền Retry-After → cooldown host là heuristic per-(auth,model) | Thấp | Dùng `error.code=force_cooldown`; host cooldown config per-provider override được |
| R13 | `count_tokens` với oauth scope chưa verify | Thấp | O1 — kiểm tra Task 1; fallback host |
| R14 | `plugin.reconfigure` đổi capabilities giữa chừng chưa test | Thấp | POC mở rộng hoặc v0.1.0 Task 7 test |
| R15 | Multi-node shared secret (O3) | Sau v0.1.0 | Ghi LIMITATIONS |
| R16 | Ollama Cloud `tool_calls.arguments` shape trên /v1 chưa verify bằng key thật | Trung | Mock-level OK; cần 1 live smoke test với key thật (xin user) trước khi tuyên bố tool-calling production-ready |
| R17 | Host config `plugins.configs` raw passthrough ổn định qua phiên bản | Thấp | Pin v8.0.35; CI regression khi bump |
| R18 | CPAMC key handoff qua localStorage là internals | Trung | Fallback nhập tay; không persist trừ user chọn |
