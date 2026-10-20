# PHASE 3 STAGING — install/upgrade/rollback matrix (S1–S7)

Trạng thái: **script sẵn sàng** — `poc/tests/staging.sh`, self-contained
(tự build mock nếu thiếu, tự dựng/dọn stack, không cần stack chạy sẵn).

## Cách chạy

```bash
bash poc/tests/staging.sh                                  # mặc định
bash poc/tests/staging.sh -so <current.so> -old-so <v011.so> [--keep-up]
```

Mặc định: current = `provider-hub-v0.1.1.so` ở repo root (`make build`),
old = `dist/provider-hub-v0.1.1-linux-amd64.so` (release artifact v0.1.1).
Khi release cắt v0.1.2, giữ `dist/…v0.1.1…` làm `-old-so` để S3/S4 vẫn là
đường upgrade/rollback thật giữa hai binary khác nhau.

## Ma trận kịch bản

| ID | Kịch bản | Assert | Pass criteria |
|---|---|---|---|
| S1 | Fresh install | Runtime wipe hoàn toàn (auth/overlay/secret/.so) → start host → poll model | Host up + `ollama-cloud/m1,m2` + `provider-b/m1` publish **≤ 60s** |
| S2 | Persisted creds | Restart host (giữ auth dir, mode=files) → chat | Seeded + minted creds vẫn serve, `ollama-cloud/m1` 200 |
| S3 | Upgrade | Start **old .so** → tạo `ui-migrated` qua mgmt → restart **current .so** | `ui-migrated/m1` publish lại + `managed=true` (overlay sống sót upgrade) |
| S4 | Rollback | Restart lại **old .so** → chat → restore current | Baseline models vẫn serve trên .so cũ |
| S5 | Credential deletion | File-drop cred `stag-key-1` (key KHÔNG nằm config) publish model exclusive `m-stag` (hidden → chỉ cred đó publish) → `DELETE /v0/management/auth-files` | Model retract ≤30s và **không quay lại** sau 5s (không có re-mint vì không config nào claim key) |
| S6 | SSRF + UI + auth | `POST /instances` base-url `169.254.169.254` + `file:///etc/passwd`; `GET /v0/resource/plugins/provider-hub/ui` không auth; `GET /instances` no-key/wrong-key | 400/400; UI 200 HTML; 401/401(hoặc 403) |
| S7 | Disabled persistence | `disable provider-b` → restart → poll | `provider-b/m1` vẫn absent + `disabled=true` sau restart |
| S-final | Panic sweep | `grep -i panic host.log` | 0 dòng mới |

## Ghi chú thiết kế

- **`-mode files` giữ state**: `start_host.sh -mode files` chỉ *ghi đè* 3
  auth file seed (`oc-key-1/2`, `pb-key-1`), không wipe `*.json` khác —
  minted/signed creds và overlay sống sót restart. `-mode save` mới wipe.
- **S5 dùng key ngoài config**: cred file-drop với `stag-key-1` (key không
  thuộc `keys[]` của instance nào) để test "xóa thật". Nếu xóa cred của key
  nằm trong config, `reconcileAuths` re-mint ngay — đó là hành vi by-design
  (D24), không phải lỗi.
- **`m-stag` hidden**: model chỉ có trên cred file-drop, không vào
  discovery surface (`hidden`), nên retraction assert đúng nghĩa.
- **S3/S4 cần hai binary khác nhau**: cùng file `.so` cho current và old
  khiến upgrade/rollback thành no-op test — script báo lỗi sớm nếu
  `-old-so` thiếu, không giả lập.
- Cleanup (trap EXIT) luôn: xóa `ui-migrated`, re-enable `provider-b`, gỡ
  `provider-hub-stagdrop.json` + `m-stag`, stop host + mocks (trừ `--keep-up`).

## Quan hệ với các suite khác

- `integration.sh` — functional contract (T0–T16); chạy trên stack do
  `run_poc.sh` dựng.
- `stability.sh` — reliability/concurrency (E1–E17) trên stack `--keep-up`.
- `staging.sh` — lifecycle (install/upgrade/rollback/persistence); tự quản
  stack vì các bước restart liên tục đổi `.so`.
- `live_ollama.sh` / `live_protocol.sh` — live upstream probes (fail-closed).
