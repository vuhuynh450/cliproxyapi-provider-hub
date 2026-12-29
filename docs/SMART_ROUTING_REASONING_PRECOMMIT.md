# OpenCode · Kiểm tra trước commit Smart Routing Reasoning

Leader đã duyệt logic tính năng ở mức dev qua review source và báo cáo CLOSEOUT. Chỉ xử lý cách ly test, độ tin cậy của bằng chứng và kiểm tra danh sách file. Đọc docs/SMART_ROUTING_REASONING_CLOSEOUT_RESULTS.md và kiểm tra lại working tree trước khi sửa. Giữ nguyên mọi thay đổi có sẵn. Không sửa logic production, không stage, commit, tag, push, release, deploy, cài hệ thống, gọi provider thật hay restart dịch vụ. Không xóa dữ liệu phiên cũ.

## 1. Loại dữ liệu runtime khỏi danh sách commit

- Tại thời điểm review có 17 file untracked dưới poc/runtime-closeout/ gồm secret, auth, config, DB, log và PID. Chỉ kiểm tra tên và trạng thái Git, không in nội dung. Thêm quy tắc ignore đúng /poc/runtime-closeout/ trong .gitignore. Giữ nguyên thư mục đang có. Không dùng git clean, git add hoặc reset.
- Kiểm tra git check-ignore -v trên các đường dẫn đại diện, git ls-files -- poc/runtime-closeout/ và git diff --cached --name-only. Nếu phát hiện dữ liệu runtime đã tracked/staged thì báo riêng, không tự sửa lịch sử hoặc index. Không bỏ qua source test, fixture hoặc tài liệu hợp lệ.

## 2. Sửa poc/tests/reasoning_closeout_host.sh

- Script hiện đặt PROD_SO mặc định trong RT rồi xóa RT trước khi copy. Tách nguồn .so khỏi thư mục sinh, dùng đường dẫn rõ ràng, kiểm tra input trước mọi tác động và dừng nếu copy thất bại. Cập nhật cách chạy. Không đụng binary repo hay thư mục cũ.
- Dùng thư mục tạm riêng mỗi lần chạy với quyền hạn chế. Không dùng chung PID file. Trap hiện cài trước preflight có thể kill nhầm PID cũ khi thiếu input. Chỉ dọn child thực sự do lần chạy này tạo, chờ kết thúc, không gửi tín hiệu từ PID của phiên khác. Khi KEEP_UP=1, ghi rõ cách dừng an toàn. Cổng bận phải dừng an toàn trước khi gửi dữ liệu test, không đụng dịch vụ có sẵn.
- Kiểm tra H4 và H8. Hai dòng ok vô điều kiện hiện chỉ diễn giải bằng chứng đã có. Chuyển thành INFO ngoài tổng PASS hoặc bổ sung assertion độc lập, không tự cộng PASS. Phân biệt quan sát effort đi qua host với kết luận shim là nguyên nhân. Không khẳng định H7 chứng minh mọi kiểu gọi trực tiếp khi chỉ thử request không effort. Kiểm tra đầu ra cuối phát hiện thiếu ca bắt buộc, mọi lỗi setup phải trả mã khác 0.

## 3. Kiểm chứng và báo cáo

- Chạy bash -n, kiểm thử thiếu binary, thiếu .so, cổng bận và đường chạy thành công trên host cách ly với mock. Kiểm tra file nguồn không đổi bằng checksum, không tạo dữ liệu mới trong repo và cleanup đúng. Chỉ dùng fixture tạm tự tạo. Không chạy bản script cũ có lỗi dọn dữ liệu.
- Cập nhật docs/SMART_ROUTING_REASONING_CLOSEOUT_RESULTS.md với số assertion thực tế, mục suy luận, mã thoát và phiên bản host. Giữ lịch sử lần chạy cũ có chú thích. Kết quả browser dùng mock phải được ghi riêng. Không cần chạy lại các suite Go/UI không liên quan nếu không thay source tương ứng.
- Chạy git diff --check, git status --short -uall, rà cả file untracked dự kiến bàn giao, phát hiện whitespace và dữ liệu nhạy cảm mà không in giá trị. Liệt kê nhóm file dự kiến commit và file loại trừ, tách riêng tài liệu giao việc. Ghi rõ nếu có phần BLOCKED. Không stage hay commit. Dừng để Leader review.
