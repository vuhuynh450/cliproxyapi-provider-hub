# Kết quả nghiệm thu CLOSEOUT — Smart Routing Reasoning

Mốc review: 1b43045 (main). Working tree chưa commit, giữ nguyên file untracked.
Không commit/push/deploy/quota thật; mọi verification chạy trên môi trường cách ly.

## Gate tổng hợp (CLOSEOUT §4.5)

| Gate | Kết quả | Lệnh / evidence |
|---|---|---|
| repo | **PASS** | `go build ./...` rc=0; `go vet ./...` rc=0; `go test ./... -count=1 -v` rc=0 — **536 PASS / 0 FAIL / 1 SKIP** (TestVirtualMetaModalities, pre-existing từ trước feature); `node --check internal/management/assets/app.js` OK; `git diff --check` sạch. Log: /tmp/opencode/repo-test-final3.log |
| race | **PASS** | `CGO_ENABLED=1 go test -race -count=1 ./...` rc=0 — 12 packages ok, **0 data race** (toolchain: Go 1.26 + zig cc 0.14.1 cách ly tại /tmp/opencode/zigbin, không cài gói hệ thống). Log: /tmp/opencode/race-final2.log |
| host | **PASS** | `bash poc/tests/reasoning_closeout_host.sh` — **20/20 assertion PASS / 0 FAIL / 0 SKIP, exit 0** (run cuối cùng trên script đã sửa theo PRECOMMIT). Host: CLIProxyAPI build từ source router-for-me/CLIProxyAPI @ **ae3ee3be** (pinned commit, cgo enabled, version string "dev" vì build từ source không phải release binary — xem giới hạn), port 18417; mocks 9911/9913; plugin `.so` build trong bản sao tạm gồm cả file untracked, không ghi đè `.so` repo. Log: /tmp/opencode/host-closeout-final2.log |
| browser | **PASS** | `node poc/tests/ui_reasoning.mjs` (Playwright chromium-1259 + mock server Node mirror logic intersection — không phải backend Go thật) — **33/33 PASS, exit 0** (gồm case `e2.legacy-edit-save-preserves` thêm sau oracle round). Chi tiết: poc/tests/UI_REASONING_RESULTS.md |
| oracle | **PASS** | review độc lập diff cuối (vòng 1 FAIL→B1 đã fix→vòng 2 PASS); minors còn lại xử lý xong hoặc documented |

## Bằng chứng theo finding

### §1 Fixed nhất quán preview → save → publish → runtime
- Regression tests viết trước sửa, FAIL đúng kỳ vọng, PASS sau: `TestVirtualModelFixedEffortSaveValidation`, `TestVirtualModelFixedSaveNonOKStates`, `TestVirtualModelFixedPreviewConsistentWithSave` (manage_test.go), `TestFixedMissingMetadataIs409`/`…Recovers` (reasoning_test.go), `TestAliasThinkingByMode` (catalog_test.go).
- Host-level: H6a save fixed lên target unsupported → **400 invalid_fixed_effort**, config/runtime không đổi (H6b); H6c alias `cc-fixed-bad` trong file config (load-time validation là syntactic) → runtime **409 fixed_effort_invalid trước upstream kể cả client bỏ trống**, 0 upstream call; H5a fixed absent → upstream nhận đúng `reasoning_effort=high`; H5b client gửi effort khác fixed → 400, 0 upstream.
- Tự phục hồi khi metadata hồi: unit test 2-phase `TestFixedMissingMetadataIs409`/recovery (host-level không thể bẻ metadata embedded catalog — nêu rõ giới hạn evidence).
- Draft disabled: save OK, enable alias cũ invalid → 400 (unit tests).

### §2 Auto + missing_data
- Client gửi effort quan sát được → 400 invalid_reasoning_effort, message hướng dẫn bỏ trường; 0 upstream cả stream/non-stream (`TestAutoMissingMetadataRejectsObservedEffort`/`…Stream`; test passthrough cũ thay bằng `TestAutoMissingMetadataAbsentEffortPassesThrough` — thay đổi tương thích có chủ đích, đã ghi docs + rollback note).
- Host-level: H9b thêm target gn/g1 (openai-compat, không capability surface) → effort → **400, 0 upstream**; H9c absent effort → **200** upstream mặc định.
- Host strip check: source host xác nhận `ApplyRequestThinking` chỉ chạy trong native executors; không có applier cho provider plugin → passthrough. Empirical: H2b/H3/H5a body upstream chứa effort nguyên vẹn.

### §3 Eviction + shim + model thật
- Eviction: tests dùng output lần đầu làm input sau refresh (list + detail), fixed mất mức, meta.empty vẫn dọn, capabilities khác giữ nguyên, foreign byte-identical (`intercept_test.go`).
- Shim: confirmed-unsupported không shim 7 mức; unknown shim fallback; verified publish thật (`TestReasoningTargetShimUnsupportedVsUnknown`); 7 mức giả không vào intersection (test probe). Host-level: H7a/H7b request trực tiếp model thật không đổi payload; H8 ghi rõ shim là registry property — host `/v1/models` chỉ serialize 4 trường cho mọi model (verified trong source host `openai_handlers.go`), hiệu ứng shim chứng minh qua forwarding nested-path.
- Preview label legacy-unset: `rtReasonSaveMode()` resolver chung preview/save; placeholder create-preview skip khi chưa nhập alias; comment suffix-match sửa đúng.
- Browser: case a–h PASS (chips A/B/C, preview out-of-order không repaint sai, fixed mất mức select disabled, legacy badge, save→reload giữ giá trị — kể cả fixed effort (BUG-2 đã fix), narrow 375px không tràn).

### Bug UI phát hiện trong đợt nghiệm thu (đã fix + verify)
1. `aliasCard` use-before-declaration `targets` → TypeError, 0 card render. Fix: hoist declaration. Browser case 0 PASS trên UI gốc.
2. `openRouteForm` gán fixed effort khi select 0 options → giá trị bị nuốt, preview reset về levels[0]. Fix: `rtFixedEffortPreferred` park/claim. Case `f.reload-fixed` PASS.

## Oracle review vòng 2 (độc lập, sau closeout)

Verdict vòng đầu: **FAIL — 1 blocker + 7 minor**. Tất cả đã xử lý:

- **B1 (blocker)**: UI edit-save convert legacy→auto giết overrides (trái PROMPT §4). Fix: `rtReasonSaveMode` trả `""` cho unset cả create lẫn edit — backend derive legacy từ override rows, overrides sống. Browser regression `e2.legacy-edit-save-preserves` (8 sub-checks) chứng minh PUT body `reasoning_mode=""`, stored mode unset, reload giữ Legacy. `rtRenderReasonWarn` chuyển sang effective mode cho đúng semantics mới.
- **M1**: preferred fixed effort clear khi user chủ động đổi select.
- **M2**: documented trong giới hạn (legacy không evict stale reasoning keys — lý thuyết).
- **M3**: không phải bug — commandcode DiscoverModels chỉ trả catalog models nên "model vắng catalog" không tồn tại trong registry.
- **M4**: documented constraint — target id phải trùng published id `<inst>/<m>`.
- **M5**: đã documented sẵn (preview/PUT raw semantics khác nhau).
- **M6**: fix — `reasoning` non-object (string/bool) là malformed → auto/fixed 400; regression cases trong TestAutoMalformedEffortRejected.
- **M7**: cosmetic, chấp nhận.

Verdict cuối sau re-verify: **PASS** — "B1 fix đúng hướng spec §4, regression test bắt buộc đã có và assert đúng; M1/M2/M6 khép. Nghiệm thu được."

Sau verdict PASS, 2 minor cuối cũng đã xử lý:
- **M8** (preview explicit→unset diverge): fix bằng key-presence transport (`ReasoningModeSet`/`FixedEffortSet` decode từ raw body tại preview endpoint) — preview mirror đúng save PATCH semantics (present-empty = clear, absent = keep). Regression `TestPreviewExplicitToUnsetMirrorsSave` cover cả 3 chiều (clear→derive auto, clear→derive legacy, absent→keep stored).
- **M7-comment**: comment lỗi thời trong submitRoute đã sửa.
Gates chạy lại sau các fix này: repo 536 PASS/0 FAIL/1 SKIP, race rc=0, host 20/20, browser 33/33 exit 0.

## Chuẩn hóa bằng chứng theo PRECOMMIT (đợt cuối)

Lịch sử chạy host harness: các lần chạy trước (run1–run8) dùng bản script cũ có lỗi cleanup/staging — kết quả cuối cùng của chúng (20/20) vẫn hợp lệ về mặt assertion nhưng quy trình không đạt chuẩn cách ly; script đã được viết lại và **kết quả chính thức là lần chạy trên script mới** (exit 0, 20/20). Chi tiết sửa đổi:

- `.so` nguồn tách khỏi thư mục sinh (PROD_SO trỏ ra ngoài run dir); input được kiểm tra **trước mọi tác động** (thiếu binary/.so → exit 2); copy `.so` thất bại → exit 4.
- Mỗi lần chạy dùng thư mục riêng `poc/runtime-closeout/run-<ts>-<pid>` (mode 700), không xóa dữ liệu phiên cũ; pidfile per-run nhưng cleanup chỉ kill PID trong biến shell của chính lần chạy và `wait` chúng — không bao giờ signal process của phiên khác.
- Cổng bận → exit 3 **trước khi** khởi động hay ghi bất cứ thứ gì, không đụng dịch vụ đang listen (đã kiểm chứng bằng fixture python socket giữ cổng 18417).
- KEEP_UP=1 in lệnh dừng an toàn chỉ gồm PID của lần chạy đó; đã kiểm chứng stack sống sau run và dừng sạch bằng đúng lệnh in ra. Bug `KEEP_UP=0` ghi đè biến môi trường đã được phát hiện và sửa trong đợt này.
- **H4/H8 chuẩn hóa**: hai dòng ok vô điều kiện cũ (chỉ diễn giải evidence) được chuyển thành `INFO` không tính PASS. H8 giờ có **assertion độc lập** (H8a): alias legacy `gn-legacy` stamp override `high` lên gn/g1 (target UNKNOWN — không có discovery Thinking nào khác); upstream nhận đúng effort → host không strip khi shim đang bật. **Giới hạn diễn giải**: không có thí nghiệm đối chứng tắt shim nên H8a chứng minh hệ thống đang hoạt động đúng với shim bật, không kết luận duy nhất shim tạo ra kết quả (negative space "effort vắng" là signature kỳ vọng của shim hỏng nhưng chưa được quan sát trực tiếp). Phân biệt rõ: quan sát effort đi qua host (H2b/H3/H5a) là evidence chuyển tiếp; H8a là evidence trên target không có nguồn declaration nào khác.
- **H7 bổ sung + giới hạn rõ ràng**: H7c direct call với in-set effort (`max`) qua verbatim; INFO ghi rõ phạm vi chỉ cover absent + in-set trên một model, không khẳng định mọi kiểu gọi trực tiếp.
- Completeness: 20 case bắt buộc (20 ID duy nhất trong biến REQUIRED của script: H1a H1b H2a H2b H2c H2d H3a H3b H5a H5b H6a H6b H6c H6d H7a H7b H7c H8a H9b H9c) được kiểm đã chạy đủ — thiếu case → exit 1 kể cả khi không FAIL. Phân biệt: các lần chạy script cũ cũng báo "pass=20" nhưng trong đó có 2 dòng chỉ diễn giải evidence (H4/H8 dạng ok vô điều kiện); bản mới 20/20 đều là assertion thật, phần diễn giải nằm ở dòng INFO không cộng PASS. Mã thoát: 0 pass / 1 assertion-failure-hoặc-incomplete / 2 input / 3 environment / 4 staging.
- Kiểm chứng failure paths: thiếu host binary → rc=2; thiếu `.so` → rc=2; cổng bận → rc=3 và không tạo thư mục runtime nào; cleanup sau normal run không sót process (verify bằng pidfile + kill -0); checksum file nguồn production không đổi qua các lần chạy.
- **Browser**: kết quả 33/33 đo trên **mock server Node mirror logic intersection** (`poc/tests/ui_reasoning_server.mjs`, port 18211) — KHÔNG phải backend Go thật; backend Go được cover riêng bởi unit/integration tests và host harness.

## Giới hạn evidence (không che giấu)
- Host build từ source pinned commit thay vì binary release chính thức 8.0.35 (release binary không tải được — repo release 404); version string hiển thị "dev". Đây là cùng commit host kỳ vọng ae3ee3be.
- Zig cc glibc 2.41 vs host system 2.43: cả host binary và plugin .so build cùng toolchain nên tương thích; không phát hiện vấn đề runtime trong 20 ca host.
- Tự phục hồi fixed sau metadata-refresh: chứng minh unit-level (2-phase); host-level embedded catalog không cho phép bẻ metadata theo thời gian thực.
- Error body client không chứa internal code (`fixed_effort_invalid`): host error translation chỉ giữ message/type — verified trên wire (H6d assert nội dung semantic). Cân nhắc follow-up nếu Leader muốn code ra client.
- H3 fallback: upstream_calls=5 thay vì 2 do host retry thêm trước khi fallback — tất cả attempts đều mang effort=low (assertion quan trọng PASS).
- TestVirtualMetaModalities: SKIP pre-existing, không liên quan feature.

## File thay đổi trong đợt closeout (ngoài pass 1)
- `internal/core/router/reasoning.go` + test — fixed 409 mọi state ≠ ok; auto missing_data 400
- `internal/core/manage.go` + test — save 400 invalid_fixed_effort (scoped, draft exempt); preview nhất quán
- `internal/core/catalog/catalog.go` + test — publish fixed có điều kiện; shim unsupported-vs-unknown
- `internal/core/intercept.go` + test — eviction stale reasoning keys
- `internal/management/management.go` — comment suffix-match
- `internal/management/assets/app.js` — rtReasonSaveMode, preview skip placeholder, BUG-1 hoist, BUG-2 rtFixedEffortPreferred
- `docs/SMART_ROUTING.md`, `examples/config.example.yaml` — contract mới + compat notes
- `poc/tests/reasoning_closeout_host.sh` (mới) — harness host cách ly
- `poc/tests/ui_reasoning{,_server}.mjs`, `poc/tests/UI_REASONING_RESULTS.md` (mới) — harness browser
