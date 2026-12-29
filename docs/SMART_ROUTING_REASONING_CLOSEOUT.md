# OpenCode · Khắc phục và nghiệm thu Smart Routing Reasoning

Đọc docs/SMART_ROUTING_REASONING_PROMPT.md và kiểm tra working tree hiện tại trên main, mốc review 1b43045. Tiếp tục từ thay đổi chưa commit, giữ cả file untracked. Không reset, stash, xóa thay đổi, sửa prompt hoặc hạ tiêu chí. Chỉ sửa trong repo. Không commit, push, release, deploy, dùng quota thật, sửa cấu hình production, cài gói hệ thống hay restart dịch vụ. Dùng mock và môi trường cách ly. Thực hiện đến khi có bằng chứng, báo cáo bằng tiếng Việt.

## 1. Thống nhất quyết định Fixed từ preview đến runtime

Tại internal/core/manage.go khoảng 1000 và 1105, preview trả fixed_effort_valid=false khi state khác ok nhưng nhánh lưu lại continue. Tại internal/core/catalog/catalog.go khoảng 276 và internal/core/intercept.go khoảng 99, Fixed công bố giá trị cấu hình vô điều kiện. internal/core/router/reasoning.go khoảng 186–201 vẫn stamp khi missing_data.

- Viết regression trước sửa. Ví dụ A chỉ low, B chỉ high, Fixed high. Gọi trực tiếp API create/update, không qua UI. Preview phải báo lỗi, save phải trả 400 invalid_fixed_effort và không thay đổi cấu hình lưu hay runtime. Lặp với unsupported, missing_data, ok thiếu mức, và enable alias cũ không hợp lệ. Giữ quy tắc no_targets hiện có. Không chặn lưu alias khác vì alias lỗi có sẵn.
- Dùng chung điều kiện cho Fixed đang bật. Chỉ cho phép khi state ok và mức thuộc giao. Preview phải thể hiện nhất quán cả valid, lỗi và fixed_effort_valid. Giữ rõ quy ước cho bản nháp disabled.
- Khi refresh làm mất mức hoặc không còn xác minh được, giữ nguyên giá trị đã lưu để quản trị viên sửa, bỏ mức khỏi catalog công khai, hiện cảnh báo quản trị. Với request Fixed đã cấu hình bị mất hỗ trợ, trả 409 fixed_effort_invalid trước upstream kể cả khi client bỏ trống. Chứng minh tự phục hồi khi metadata hợp lệ trở lại. Không làm hỏng khởi động khi discovery chưa xong.

## 2. Auto khi thiếu dữ liệu

Quyết định của leader cho đợt sửa này là chỉ cho chọn mức đã xác minh. Với missing_data, client bỏ trống vẫn chạy theo mặc định upstream. Nếu client gửi effort quan sát được, trả 400 invalid_reasoning_effort, nêu chưa xác minh và hướng dẫn bỏ trường này. Không chuyển tiếp mù. Ví dụ A chỉ low, B chưa rõ, client gửi max. Cả streaming và non-streaming phải có 0 lần gọi upstream. Giữ hành vi legacy và lỗi no_targets. Cập nhật test passthrough cũ có chủ đích, nêu thay đổi tương thích trong docs và báo cáo. Không dùng nhánh này để che việc host đã strip trước plugin.

## 3. Xóa mức cũ và kiểm tra ảnh hưởng model thật

- internal/core/intercept.go khoảng 105, 208, 246–270 chỉ thêm trường khi có levels. TestInterceptReasoningEviction khoảng dòng 301 dùng lại body sạch. Viết test dùng chính output lần đầu làm input sau refresh, cả danh sách và chi tiết model. Kiểm tra alias không có metadata khác, Fixed mất mức và trường capabilities có sẵn. Khi không còn mức công bố, xóa reasoning_levels và cờ reasoning do alias công bố sai. Giữ trường khác, model ngoài phạm vi và hành vi legacy. Không để nhánh meta.empty bỏ qua dọn dữ liệu.
- internal/core/catalog/catalog.go khoảng 137–149, 200–232 áp khai báo tương thích 7 mức cả khi target xác nhận không hỗ trợ. Phân biệt unsupported với unknown. Kiểm tra model thật trước/sau khi thêm vào alias và khi gỡ. Không biến 7 mức giả thành năng lực thật, không làm thay đổi request trực tiếp hoặc làm rò metadata giữa provider trùng ID. Chỉ duy trì khai báo tương thích cần thiết có bằng chứng, bảo toàn legacy. Ghi rõ giới hạn nếu host không tách được hai đường.
- Sửa nhãn preview khi cập nhật alias legacy chưa khai mode. Kiểm tra mở, chỉnh trường khác, lưu, tải lại vẫn giữ override. Kiểm tra placeholder preview và comment suffix-match nếu còn sai.

## 4. Bằng chứng nghiệm thu

1. Ghi test tái hiện thất bại trước sửa, kết quả sau sửa và các file đã đổi. Chạy lại bảng A/B/C, fallback, malformed/conflict, isolation giữa alias, go build ./..., go vet ./..., go test ./... -count=1, node --check và git diff --check. Báo riêng test skip.
2. Kiểm tra môi trường của chính OpenCode. Nếu có Go với cgo và compiler khả dụng, chạy make test hoặc go test -race ./... và build plugin trong bản sao tạm có cả file chưa track. Không ghi đè .so có sẵn. Không suy ra quyền Docker từ việc có CLI.
3. Đọc Makefile và poc/run_poc.sh trước khi chạy integration. Chỉ dùng host cách ly, thư mục và cổng riêng, mock upstream. Xác minh trực tiếp metadata public, effort hợp lệ xuyên fallback, effort sai có bị host đổi/strip trước plugin, Fixed mất mức, model thật gọi trực tiếp. make integration xanh không thay cho các ca này. Ghi version host và payload đã lọc.
4. Nếu có trình duyệt hoặc Playwright dùng được, chạy UI trên mock cục bộ. Kiểm tra đổi A/B/C, preview trả về ngược thứ tự, Fixed mất mức, legacy, lưu/tải lại và màn hình hẹp. Nếu thiếu browser, vẫn viết và chạy test logic UI khả thi, không tính node --check là browser PASS.
5. Review độc lập diff cuối. Báo riêng kết quả repo, race, host, browser theo PASS/FAIL/BLOCKED cùng lệnh, số liệu và lỗi cụ thể. Tiếp tục các phần độc lập nếu thiếu môi trường. Không kết luận sẵn sàng phát hành khi còn thiếu kiểm chứng. Dừng để leader review.
