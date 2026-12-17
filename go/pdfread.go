package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"golang.org/x/text/unicode/norm"
)

// Đọc file PDF tờ khai (in từ phần mềm khai báo VNACCS/ECUS) thành các "dòng ô" giống Excel
// để dùng chung bộ đọc docToKhai. Chưa kiểm chứng với PDF thật: đọc theo nhãn chữ thường gặp.

var errPDFScan = errors.New("PDF này không có chữ (có thể là bản scan/ảnh) nên chưa đọc được. Hãy dùng file Excel hoặc PDF xuất trực tiếp từ phần mềm khai báo")

// nhãn chuẩn: so khớp không phân biệt hoa thường/khoảng trắng để ô nhãn khớp với bộ đọc Excel
var pdfLabels = []string{
	"Số tờ khai", "Ngày đăng ký", "Tên cơ quan Hải quan tiếp nhận tờ khai", "Địa điểm lưu kho", "Mã loại hình",
	"Số lượng", "Tổng trọng lượng hàng (Gross)",
}

func canonLabel(s string) string {
	k := strings.ToLower(strings.Join(strings.Fields(s), " "))
	for _, l := range pdfLabels {
		if k == strings.ToLower(l) {
			return l
		}
	}
	return s
}

// Tách "Nhãn: giá trị" thành hai ô khi vế trái ngắn và là nhãn.
func splitLabel(c string) []string {
	if i := strings.Index(c, ":"); i > 0 && i <= 60 {
		l, v := strings.TrimSpace(c[:i]), strings.TrimSpace(c[i+1:])
		if l != "" && v != "" && !strings.ContainsAny(l, "0123456789/") {
			return []string{canonLabel(l), v}
		}
		if l != "" && v == "" {
			return []string{canonLabel(l)}
		}
	}
	return []string{canonLabel(c)}
}

type pdfText struct {
	Rows [][]string
	Full string
}

func extractPDF(path string) (res *pdfText, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("không đọc được cấu trúc PDF (%v)", r)
		}
	}()
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	if !bytes.HasPrefix(bytes.TrimLeft(b, "\x00 \r\n\t"), []byte("%PDF")) {
		return nil, errors.New("không phải file PDF thật (file hỏng hoặc đổi đuôi)")
	}
	r, e := pdf.NewReader(bytes.NewReader(b), int64(len(b)))
	if e != nil {
		if strings.Contains(strings.ToLower(e.Error()), "encrypt") || strings.Contains(strings.ToLower(e.Error()), "password") {
			return nil, errors.New("PDF có mật khẩu/bị khóa, không đọc được")
		}
		return nil, fmt.Errorf("PDF hỏng: %v", e)
	}
	res = &pdfText{}
	var stream strings.Builder
	np := r.NumPage()
	if np > 6 {
		np = 6 // tờ khai nằm ở các trang đầu
	}
	for p := 1; p <= np; p++ {
		func() {
			defer func() { recover() }()
			pg := r.Page(p)
			if pg.V.IsNull() {
				return
			}
			for _, t := range pg.Content().Text { // thứ tự chữ trong file PDF (thường theo thứ tự đọc)
				if t.S = strings.TrimSpace(t.S); t.S != "" && utf8.ValidString(t.S) {
					stream.WriteString(t.S + " ")
				}
			}
			stream.WriteString("\n")
			if gr := glyphRows(pg.Content().Text); len(gr) > 0 {
				for _, out := range gr {
					var sp []string
					for _, c := range out {
						sp = append(sp, splitLabel(c)...)
					}
					res.Rows = append(res.Rows, sp)
					res.Full += strings.Join(sp, " ") + "\n"
				}
				return
			}
			rows, e := pg.GetTextByRow()
			if e != nil {
				return
			}
			// GetTextByRow trả các dòng theo tọa độ Y (từ dưới lên trên); sắp xếp từ trên xuống
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].Position > rows[j].Position })
			for _, row := range rows {
				var cells []string
				var cur strings.Builder
				lastX, lastW := -1e9, 0.0
				ts := row.Content
				hasPos := false
				for _, t := range ts {
					if t.X != 0 || t.W != 0 {
						hasPos = true
					}
				}
				if hasPos {
					sort.SliceStable(ts, func(i, j int) bool { return ts[i].X < ts[j].X })
				}
				flush := func() {
					if s := strings.TrimSpace(norm.NFC.String(cur.String())); s != "" {
						cells = append(cells, s)
					}
					cur.Reset()
				}
				for _, t := range ts {
					if !utf8.ValidString(t.S) || strings.TrimSpace(t.S) == "" {
						continue
					}
					if !hasPos {
						// không có tọa độ (một số kiểu font): mỗi đoạn chữ là một ô
						cur.WriteString(t.S)
						flush()
						continue
					}
					gap := t.X - (lastX + lastW)
					if cur.Len() > 0 && gap > 6 {
						flush()
					} else if cur.Len() > 0 && gap > 0.3 && !strings.HasSuffix(cur.String(), " ") && !strings.HasPrefix(t.S, " ") {
						cur.WriteByte(' ')
					}
					cur.WriteString(t.S)
					lastX, lastW = t.X, t.W
				}
				flush()
				var out []string
				for _, c := range cells {
					out = append(out, splitLabel(c)...)
				}
				if len(out) > 0 {
					res.Rows = append(res.Rows, out)
					res.Full += strings.Join(out, " ") + "\n"
				}
			}
		}()
	}
	if st := strings.TrimSpace(norm.NFC.String(stream.String())); st != "" {
		res.Rows = append(res.Rows, []string{st})
		res.Full += st + "\n"
	}
	if len(strings.Fields(res.Full)) < 10 {
		return nil, errPDFScan
	}
	return res, nil
}

func readPDFRows(path string) ([][]string, error) {
	t, err := extractPDF(path)
	if err != nil {
		return nil, err
	}
	low := strings.ToLower(t.Full)
	// bản kê mã vạch do chính công cụ (hoặc trang web) tạo ra, không phải tờ khai
	if strings.Contains(low, "đủ điều kiện qua khu vực giám sát") || strings.Contains(low, "danh sách container") {
		return nil, errors.New("đây là bản kê mã vạch (kết quả), không phải tờ khai hải quan")
	}
	// Thông báo nộp phí (Mẫu 01/TBNP của Cảng vụ…): không phải tờ khai, dù có ghi số tờ khai hải quan
	nospace := strings.Join(strings.Fields(low), "")
	if strings.Contains(nospace, "thôngbáonộpphí") || strings.Contains(nospace, "01/tbnp") {
		return nil, errors.New("đây là Thông báo nộp phí (mẫu 01/TBNP), không phải tờ khai hải quan nên không nhận")
	}
	return t.Rows, nil
}

var (
	rePdfSo     = regexp.MustCompile(`Số tờ khai\s*[:\-]?\s*(\d{12})`)
	rePdfSo2    = regexp.MustCompile(`(?:Số TK|Số tờ khai)[^\d\n]{0,25}(\d{12})`)
	rePdfNgay   = regexp.MustCompile(`Ngày đăng ký\s*[:\-]?\s*(\d{1,2}[/\-.]\d{1,2}[/\-.]\d{4})`)
	rePdfHQ     = regexp.MustCompile(`(?i)(?:cơ quan hải quan tiếp nhận(?: tờ khai)?|chi cục hải quan đăng ký(?: tờ khai)?|chi cục hq đăng ký(?: tờ khai)?)\s*[:\-]?\s*([^\n]{3,90})`)
	reNextLabel = regexp.MustCompile(`\s+(?:Người|Mã|Số|Ngày|Tên|Địa chỉ)\b.*$`)
	rePdfMST    = regexp.MustCompile(`(?i)mã số thuế[^\d\n]{0,30}(\d{10}(?:-?\d{3})?)`)
)

// Bổ sung các trường còn thiếu từ toàn văn PDF (khi nhãn và giá trị nằm lệch ô).
var reLabelish = regexp.MustCompile(`^(mã|ngày|số|tên|người|phân loại|địa|thời)(?:\s|$)`)

func pdfFallback(tk *ToKhai, full string) {
	if reLabelish.MatchString(strings.ToLower(tk.TenHQ)) { // giá trị lệch sang nhãn khác: bỏ, không đoán
		tk.TenHQ = ""
	}
	if tk.SoTK == "" {
		if m := rePdfSo.FindStringSubmatch(full); m != nil {
			tk.SoTK = m[1]
		} else if m := rePdfSo2.FindStringSubmatch(full); m != nil {
			tk.SoTK = m[1]
		}
	}
	if tk.NgayDK == "" {
		if m := rePdfNgay.FindStringSubmatch(full); m != nil {
			tk.NgayDK = m[1]
		}
	}
	if tk.TenHQ == "" {
		if m := rePdfHQ.FindStringSubmatch(full); m != nil {
			v := reNextLabel.ReplaceAllString(m[1], "")
			if i := strings.Index(v, "  "); i > 0 {
				v = v[:i]
			}
			v = strings.TrimSpace(v)
			if lv := strings.ToLower(v); v != "" && !regexp.MustCompile(`^(mã|ngày|số|tên|người|phân loại|địa|thời)(?:\s|$)`).MatchString(lv) {
				tk.TenHQ = strings.ToUpper(v)
			}
		}
	}
	if tk.MST == "" {
		if m := rePdfMST.FindStringSubmatch(full); m != nil {
			tk.MST = finishMST(normMSTRaw(m[1]))
		}
	}
	// Chữ bị tách từng ký tự (PDF in từ trình duyệt): so khớp bỏ hết khoảng trắng
	ns := strings.Join(strings.Fields(full), "")
	if tk.SoTK == "" {
		if m := regexp.MustCompile(`Sốtờkhai[:\-]?(\d{12})`).FindStringSubmatch(ns); m != nil {
			tk.SoTK = m[1]
		}
	}
	if tk.NgayDK == "" {
		if m := regexp.MustCompile(`Ngàyđăngký[:\-]?(\d{1,2}[/\-.]\d{1,2}[/\-.]\d{4})`).FindStringSubmatch(ns); m != nil {
			tk.NgayDK = m[1]
		}
	}
	if tk.MST == "" {
		if m := regexp.MustCompile(`Mãsốthuế[:\-]?(\d{10}(?:-?\d{3})?)`).FindStringSubmatch(ns); m != nil {
			tk.MST = finishMST(normMSTRaw(m[1]))
		}
	}
	l := strings.ToLower(full)
	if strings.Contains(l, "thông quan") && strings.Contains(l, "tờ khai") {
		tk.LaTKTQ = true
	}
}

// glyphRows dựng lại dòng từ từng ký tự theo tọa độ: PDF xuất từ Excel vẽ từng ô riêng
// nên thứ tự trong file không theo thứ tự đọc và độ rộng ký tự có thể bằng 0.
// Gom ký tự thành "đoạn" (cùng Y, liền nhau), gom đoạn cùng Y thành dòng, sắp theo X.
func glyphRows(ts []pdf.Text) [][]string {
	type run struct {
		x, y float64
		s    strings.Builder
	}
	var runs []*run
	var cur *run
	var px, pw, py float64
	for _, t := range ts {
		if t.S == "\n" || !utf8.ValidString(t.S) {
			cur = nil
			continue
		}
		if cur != nil {
			dy := t.Y - py
			dx := t.X - px
			if dy > 1 || dy < -1 || dx < -2 || (pw > 0 && dx-pw > 6) || (pw == 0 && dx > 12) {
				cur = nil
			}
		}
		if cur == nil {
			if strings.TrimSpace(t.S) == "" {
				continue
			}
			cur = &run{x: t.X, y: t.Y}
			runs = append(runs, cur)
		}
		cur.s.WriteString(t.S)
		px, pw, py = t.X, t.W, t.Y
	}
	type line struct {
		y  float64
		rs []*run
	}
	var lines []*line
	for _, r := range runs {
		var ln *line
		for _, l := range lines {
			if d := l.y - r.y; d < 2.5 && d > -2.5 {
				ln = l
				break
			}
		}
		if ln == nil {
			ln = &line{y: r.y}
			lines = append(lines, ln)
		}
		ln.rs = append(ln.rs, r)
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].y > lines[j].y })
	var out [][]string
	for _, l := range lines {
		sort.SliceStable(l.rs, func(i, j int) bool { return l.rs[i].x < l.rs[j].x })
		var cells []string
		for _, r := range l.rs {
			if c := strings.TrimSpace(norm.NFC.String(strings.ReplaceAll(r.s.String(), "\uFFFD", ""))); c != "" {
				cells = append(cells, c)
			}
		}
		if len(cells) > 0 {
			out = append(out, cells)
		}
	}
	return out
}
