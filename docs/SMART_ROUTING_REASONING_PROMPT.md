# OpenCode · Reasoning tự động cho Smart Routing

Bạn phụ trách triển khai và kiểm thử tính năng trong repo cliproxyapi-provider-hub. Đọc hết tài liệu, kiểm tra trạng thái Git và hướng dẫn repo, nêu kế hoạch ngắn rồi thực hiện đến khi có bằng chứng nghiệm thu. Trả lời bằng tiếng Việt. Giữ nguyên thay đổi có sẵn của người dùng. Không tự commit, push, tạo tag, phát hành, deploy, restart dịch vụ hay sửa cấu hình thật. Dùng fixture và môi trường cách ly, không gửi request tốn quota.

## 1. Kết quả người dùng cần

Khi chọn model ảo như `smart/vhcoding`, client chỉ được thấy các mức reasoning mà mọi target đang bật đều hỗ trợ. Khi chuyển dự phòng, mức đã chọn phải được giữ nguyên. Người quản trị xem được lý do một mức biến mất ngay khi chỉnh danh sách target.

Ví dụ chuẩn với dữ liệu mẫu lấy từ catalog CommandCode, không hardcode tên model vào thuật toán.

| Target | Mức hỗ trợ | Giao tích lũy khi thêm theo thứ tự |
| --- | --- | --- |
| A · DeepSeek V4.1 Flash | low, high, max | low, high, max |
| B · MiniMax M3.1 Flash | low, medium, high, xhigh, max | low, high, max |
| C · MiniMax M3 | low, medium, high | low, high |

Tắt C phải khôi phục low, high, max. Nếu C chỉ cooldown hoặc hết quota tạm thời, kết quả vẫn là low, high.

## 2. Khảo sát trước khi sửa

Mốc tham khảo là main tại `1b43045`. Kiểm tra lại trên HEAD hiện hành, không reset repo. Đọc `docs/SMART_ROUTING.md`, `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md` và truy vết các điểm sau.

- `internal/core/catalog/catalog.go`, `dynamic.go` và `internal/core/modelmeta/` — TargetMeta, VirtualMeta, ResolveAlias, LevelsSource, ThinkingLevelsPublished. Phân biệt mức thực do provider công bố với khai báo tương thích để host giữ reasoning_effort.
- `internal/core/intercept.go` và `manage.go` — danh sách, chi tiết model, preview, lưu và cập nhật catalog. Xác minh định dạng metadata thực tế mà host và client đọc.
- `internal/core/config/routing.go`, `internal/core/router/estimate.go`, `router.go` và `internal/providers/commandcode_convert.go` — override từng target, chuyển đổi payload, làm tròn mức gần nhất, retry và fallback.
- Tìm nguồn UI Smart Routing và quy trình build. Nếu UI thuộc repo khác, hoàn thành phần thuộc repo này, cung cấp mẫu dữ liệu và hướng tích hợp cụ thể, ghi rõ UI chưa hoàn tất. Không sửa bundle sinh tự động bằng tay hay tự thay đổi repo ngoài phạm vi.

## 3. Quy tắc tính toán

1. Dùng chung một bộ tính toán ở backend cho preview, catalog, API quản trị và runtime. Tính độc lập với Safe, Adaptive, Custom. Giữ hành vi context, output, tools, modalities, quota và thứ tự routing hiện tại. Không khôi phục alias đã loại bỏ.
2. Lấy danh sách từ metadata thật theo đúng provider, instance và model. Tôn trọng độ ưu tiên nguồn hiện hành. Không suy đoán theo tên, không lấy tập 7 mức tổng hợp làm bằng chứng. Phân biệt hỗ trợ reasoning dạng bật/tắt hoặc budget với hỗ trợ chọn effort cụ thể.
3. Chuẩn hóa khoảng trắng, chữ thường, loại trùng và sắp ổn định theo thứ tự chuẩn host hỗ trợ. Không tự đồng nhất max với xhigh, none với off hoặc tự thêm dynamic. Chỉ ánh xạ khi có bằng chứng tương đương trên toàn đường truyền.
4. Lấy giao tất cả target enabled, kể cả dự phòng. Một target kế thừa đúng tập của nó. Bỏ target bị tắt. Không thay đổi metadata theo health, quota, cooldown hoặc khả năng vừa context của một request.
5. Phân biệt không có target, thiếu dữ liệu, xác nhận không hỗ trợ và giao rỗng. Không công bố mức tùy chọn trong cả bốn trường hợp. Trả lý do cùng target liên quan trong API quản trị, không lộ ID nội bộ qua API công khai. Nếu không có target, giữ lỗi routing hiện hành.
6. Tính lại khi thêm, xóa, đổi, bật/tắt target hoặc refresh metadata. Không lưu tập giao như cấu hình tĩnh. Bảo đảm dữ liệu cũ bị loại khi mức biến mất, kể cả khi tập chuyển thành rỗng. Dùng cùng snapshot cho một chuỗi retry.

## 4. Chế độ và tương thích

- **Auto** mặc định cho alias mới và cấu hình cũ không có override. Client chọn mức thuộc giao thì truyền đúng mức qua mọi lần thử. Không có mức yêu cầu thì để upstream dùng mặc định. Không tự chèn high, không để override riêng ghi đè.
- **Fixed** chọn một mức thuộc giao. Validate khi lưu và khi metadata đổi. Chỉ công bố mức cố định. Nếu client bỏ trống thì áp mức đó, nếu gửi mức khác thì trả lỗi rõ ràng. Khi mức đã lưu mất hỗ trợ, báo cấu hình không còn hợp lệ và chặn trước upstream, không tự đổi mức.
- **Cấu hình cũ** có `targets[].reasoning` nhưng chưa chọn chế độ phải tiếp tục hoạt động theo hành vi cũ, kể cả các mức khác nhau. Hiển thị cảnh báo override và không quảng bá mức client không thể điều khiển. Không tự ghi lại YAML. Khi chuyển sang Auto hoặc Fixed, yêu cầu xử lý xung đột rõ trong UI và validate phía backend. Kiểm thử đọc, lưu, tải lại và chuyển chế độ.
- Giữ thay đổi schema tối thiểu, tương thích API cũ. Ghi ví dụ cấu hình theo tên field thật sau triển khai.

## 5. API, runtime và UI

- Đồng bộ Thinking, cờ capability và danh sách mức cụ thể trên model list, detail nếu được hỗ trợ, API quản trị và UI. Xác minh trường host thực sự xuất ra. Không chỉ đặt reasoning=true. Không thay đổi dữ liệu model ngoài phạm vi. Không phụ thuộc tùy tiện vào DynamicAllowed.
- Kiểm tra các dạng request thực sự được repo hỗ trợ, gồm reasoning_effort và reasoning.effort nếu có. Với Auto/Fixed, từ chối mức sai hoặc trường mâu thuẫn bằng HTTP 400 trước lần gọi upstream đầu tiên nếu còn quan sát được đầu vào. Nêu mức hợp lệ trong lỗi. Không retry lỗi này. Nếu host đã strip hoặc đổi mức trước plugin, tìm điểm kiểm tra sớm nhất được hỗ trợ và báo rõ giới hạn thực nghiệm.
- Kiểm chứng payload cuối cùng tại mock upstream, cả streaming và non-streaming. Không để adapter tự làm tròn mức của alias. Giữ tương thích request trực tiếp tới model thật. Không bỏ khai báo host cần để chuyển tiếp khi chưa có kiểm thử thay thế.
- Trên thẻ routing, hiển thị Auto/Fixed, các mức chung và mức riêng từng target. Trong form, cập nhật preview ngay khi sửa trước khi lưu, giải thích mức mất do target nào, bỏ qua phản hồi preview cũ đến muộn. Fixed chỉ chọn được mức hợp lệ. Kiểm tra hiển thị khi thiếu metadata, giao rỗng, tên dài và màn hình hẹp.

## 6. Nghiệm thu và bàn giao

- Viết test cho bảng A/B/C, đảo thứ tự, trùng mức, thay đổi catalog, target tắt, cooldown, khác provider cùng tên, dữ liệu thiếu, không hỗ trợ, giao rỗng và 0 target. Chạy với Safe, Adaptive và Custom. Xác nhận không có vòng lặp lấy metadata tổng hợp làm nguồn thật.
- Test Auto, Fixed, cấu hình cũ, mức không hợp lệ với số lần gọi upstream bằng 0, request không chỉ định mức và fallback buộc target đầu lỗi trước khi stream bắt đầu. So sánh mức gửi vào và payload nhận ở target sau. Test list/detail và cập nhật sau refresh, bao gồm xóa mức cũ.
- Chạy test tập trung rồi regression Go và vet theo Makefile. Chạy race test phần liên quan nếu môi trường hỗ trợ. Chạy build/test UI và kiểm tra trình duyệt nếu có nguồn UI. Dùng host cách ly nếu có để xác minh strip/forward. Không chạy script tác động hệ thống thật. Kiểm tra git diff --check và git status cuối.
- Cập nhật tài liệu Smart Routing với ví dụ, hành vi lỗi, tương thích và cách quay lại cấu hình trước. Không sửa prompt này để hạ tiêu chí.
- Báo cáo file thay đổi, quyết định kỹ thuật, ví dụ metadata trước/sau, bằng chứng fallback, lệnh và số test pass/fail/skip, phần chưa kiểm chứng và blocker. Tách rõ mock, host thật và UI. Không kết luận hoàn tất toàn bộ khi còn thiếu bằng chứng. Không đưa token hoặc dữ liệu nhạy cảm vào báo cáo.
