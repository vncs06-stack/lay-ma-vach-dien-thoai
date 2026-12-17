# Lấy mã vạch tờ khai – bản điện thoại (web app)

Web app cài lên màn hình chính iPhone/Android. Phần xử lý (đọc Excel/PDF/zip/7z, chặn Thông báo nộp phí,
trong zip chỉ nhận TKTQ, chọn mã HQ, MST, dò số đuôi, vẽ PDF) là mã Go của bản Windows LayMaVach,
biên dịch sang WebAssembly (`site/mv.wasm`) và chạy ngay trong trình duyệt.

taichinhcong.com không cho trang khác gọi thẳng, nên có trạm chuyển tiếp nhỏ `functions/tcc/[[path]].js`
(Cloudflare Pages Functions, gói miễn phí). Trạm chỉ chuyển tiếp tới taichinhcong.com và không lưu gì.

- `go/`: bản sao mã Go của bản Windows + `main_js.go` (cầu nối cho trình duyệt).
- `site/`: trang web (index.html, app.js, app.css, sw.js, manifest, mv.wasm).
- `build.sh`: dựng lại `site/mv.wasm`.
- `devserver.py`: chạy thử ở máy: `python3 devserver.py 8090 site`.

## Đưa lên Cloudflare Pages
Workers & Pages → Create → Pages → Connect to Git → chọn kho này →
Build command: để trống · Build output directory: `site` → Save and Deploy.
