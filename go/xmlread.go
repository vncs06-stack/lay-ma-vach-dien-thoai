package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

// Đọc file XML tờ khai (VNACCS/ECUS...) thành các "dòng ô" giống Excel để dùng chung docToKhai.
// CHƯA kiểm chứng với file XML thật: nhận diện theo tên thẻ phổ biến (không phân biệt hoa thường, bỏ _ và -).

func normTag(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(s)
}

var xmlTagMap = map[string][]string{
	"sotk":   {"sotk", "sotokhai", "sotokhaihq", "declarationno", "declarationnumber", "customsdeclarationno", "soTKDT"},
	"ngay":   {"ngaydk", "ngaydangky", "ngaytokhai", "ngaytk", "registerdate", "registrationdate", "declarationdate", "ngaydangkytk"},
	"mst":    {"madv", "madoanhnghiep", "mst", "masothue", "madvxnk", "taxcode", "importertaxcode", "mastaxcode", "madvnhapkhau", "madvxuatkhau"},
	"ten":    {"tendv", "tendoanhnghiep", "tendvxnk", "importername", "tendvnhapkhau", "tendvxuatkhau", "companyname"},
	"mahq":   {"mahq", "mahaiquan", "macuc", "customscode", "mahqtn", "machicuc", "macchq"},
	"tenhq":  {"tenhq", "tenhaiquan", "tenchicuc", "tencqhq", "customsname"},
	"kien":   {"sokien", "soluong", "soluongkien", "packagesnumber", "numberofpackages", "tongsokien"},
	"tl":     {"trluong", "trongluong", "tongtrongluong", "tongtrluong", "grossweight", "trongluonggross", "trluonggross"},
	"lh":     {"malh", "maloaihinh", "loaihinh", "declarationtype"},
	"kho":    {"diadiemluukho", "malkho", "makho", "madiadiemluukho", "diadiemxephang"},
	"status": {"trangthai", "trangthaitk", "tttk", "matrangthai", "status"},
	"luong":  {"luong", "maluong", "phanluong", "ketquaphanluong"},
}

var reLeading = regexp.MustCompile(`^\s+|\s+$`)

func readXMLRows(path string) ([][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = false
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	var stack []string
	var text strings.Builder
	vals := map[string][]string{}
	first := true
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if first {
				return nil, errors.New("không phải file XML hợp lệ: " + err.Error())
			}
			break
		}
		first = false
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			text.Reset()
			for _, a := range t.Attr { // thuộc tính cũng có thể mang giá trị
				if v := strings.TrimSpace(a.Value); v != "" {
					vals[normTag(a.Name.Local)] = append(vals[normTag(a.Name.Local)], v)
				}
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			if v := strings.TrimSpace(text.String()); v != "" {
				vals[normTag(t.Name.Local)] = append(vals[normTag(t.Name.Local)], v)
			}
			text.Reset()
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	get := func(k string) string {
		for _, name := range xmlTagMap[k] {
			if v := vals[normTag(name)]; len(v) > 0 {
				return reLeading.ReplaceAllString(v[0], "")
			}
		}
		return ""
	}
	so := get("sotk")
	// ECUS5VNACCS2018 xuất XML: <Root><Header>..</Header><Body>base64 đã mã hóa</Body></Root> (đã kiểm chứng file thật).
	if so == "" && len(vals["body"]) > 0 && len(vals["body"][0]) > 200 && len(vals["app"]) > 0 {
		return nil, errors.New("file XML xuất từ " + vals["app"][0] + " đã bị mã hóa (nội dung nằm trong thẻ Body), app không đọc được. Hãy dùng file Excel (ToKhaiHQ7X…) hoặc PDF của tờ khai")
	}
	if so == "" {
		return nil, errors.New("file XML này không thấy thẻ số tờ khai (đọc theo các tên thẻ phổ biến của VNACCS/ECUS, cần gửi file mẫu để bổ sung)")
	}
	rows := [][]string{}
	status := strings.ToLower(get("status") + " " + get("luong"))
	title := "Tờ khai hàng hóa (thông quan)"
	if strings.Contains(status, "phân luồng") || strings.Contains(status, "chờ") {
		title = "Tờ khai hàng hóa (thông báo kết quả phân luồng)"
	}
	rows = append(rows, []string{title}, []string{"Số tờ khai", so}, []string{"Ngày đăng ký", get("ngay")})
	ten := get("tenhq")
	if hq := get("mahq"); ten == "" && hq != "" {
		ten = hq
	}
	if ten != "" {
		rows = append(rows, []string{"Tên cơ quan Hải quan tiếp nhận tờ khai", ten})
	}
	kho := get("kho")
	if hq := get("mahq"); len(hq) == 4 && kho == "" {
		kho = hq // mã chi cục 4 ký tự: dùng làm gợi ý mã HQ
	}
	if kho != "" {
		rows = append(rows, []string{"Địa điểm lưu kho", kho})
	}
	if v := get("lh"); v != "" {
		rows = append(rows, []string{"Mã loại hình", v})
	}
	rows = append(rows, []string{"Người nhập khẩu"}, []string{"Mã", get("mst")}, []string{"Tên", get("ten")})
	if v := get("kien"); v != "" {
		rows = append(rows, []string{"Số lượng", v})
	}
	if v := get("tl"); v != "" {
		rows = append(rows, []string{"Tổng trọng lượng hàng (Gross)", v})
	}
	return rows, nil
}
