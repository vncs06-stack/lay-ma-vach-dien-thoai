package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-pdf/fpdf"
)

func mkPDF(t *testing.T, name string, draw func(p *fpdf.Fpdf)) string {
	p := fpdf.New("L", "mm", "A4", "")
	b, _ := fontFS.ReadFile("fonts/LiberationSerif-Regular.ttf")
	p.AddUTF8FontFromBytes("S", "", b)
	p.SetFont("S", "", 9)
	p.AddPage()
	draw(p)
	f := filepath.Join(t.TempDir(), name)
	if err := p.OutputFileAndClose(f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPDFTokhai(t *testing.T) {
	xl := "t/samples/ToKhaiHQ7X_QDTQ_309241928240.xlsx"
	want, err := docToKhai(xl)
	if err != nil {
		t.Skip("không có mẫu: ", err)
	}
	rows, _ := readRows(xl)
	// (a) ô đặt theo cột như Excel
	fa := mkPDF(t, "a.pdf", func(p *fpdf.Fpdf) {
		y := 8.0
		for i, r := range rows {
			if i > 70 {
				break
			}
			for c, v := range r {
				if strings.TrimSpace(v) != "" {
					p.Text(5+float64(c)*22, y, v)
				}
			}
			y += 3.6
			if y > 200 {
				break
			}
		}
	})
	if k := os.Getenv("PDF_KEEP"); k != "" {
		bb, _ := os.ReadFile(fa)
		os.WriteFile(k, bb, 0o644)
	}
	got, err := docToKhai(fa)
	t.Logf("(a) %+v err=%v", got, err)
	if err != nil || got.SoTK != want.SoTK || got.MST != want.MST || got.NgayISO != want.NgayISO {
		t.Errorf("(a) khác mẫu Excel: %+v vs %+v (%v)", got, want, err)
	}
	// (b) dạng "Nhãn: giá trị" trên một dòng
	fb := mkPDF(t, "b.pdf", func(p *fpdf.Fpdf) {
		p.Text(10, 20, "TỜ KHAI HÀNG HÓA NHẬP KHẨU (THÔNG QUAN)")
		p.Text(10, 28, "Số tờ khai: 308111222333   Ngày đăng ký: 03/12/2026 09:15:00")
		p.Text(10, 34, "Cơ quan Hải quan tiếp nhận: Chi cục HQ Cảng Hải Phòng KV1")
		p.Text(10, 40, "Người nhập khẩu: Mã số thuế: 0700643278  Tên: CÔNG TY TNHH ANAM")
	})
	g, err := docToKhai(fb)
	t.Logf("(b) %+v err=%v", g, err)
	if g.SoTK != "308111222333" || g.NgayISO == "" {
		t.Errorf("(b) không đọc được: %+v %v", g, err)
	}
	// (c) PDF không có chữ
	fc := mkPDF(t, "c.pdf", func(p *fpdf.Fpdf) { p.Rect(10, 10, 50, 50, "D") })
	if _, err := docToKhai(fc); err == nil || !strings.Contains(err.Error(), "không có chữ") {
		t.Errorf("(c) phải báo PDF scan: %v", err)
	} else {
		t.Log("(c)", err)
	}
	// (d) bản kê mã vạch do công cụ tạo
	if _, err := os.Stat("/tmp/pdfo/o2.pdf"); err == nil {
		if _, err := docToKhai("/tmp/pdfo/o2.pdf"); err == nil || !strings.Contains(err.Error(), "bản kê") {
			t.Errorf("(d) phải nhận ra bản kê: %v", err)
		} else {
			t.Log("(d)", err)
		}
	}
	// (e) hỏng / cắt cụt / đổi đuôi / rỗng
	dir := t.TempDir()
	good, _ := os.ReadFile(fa)
	cases := map[string][]byte{"trunc.pdf": good[:len(good)/2], "junk.pdf": []byte("hello world, not a pdf at all"), "empty.pdf": {}, "mid.pdf": append(append([]byte{}, good[:300]...), make([]byte, 300)...)}
	for n, b := range cases {
		p := filepath.Join(dir, n)
		os.WriteFile(p, b, 0o644)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("(e) %s panic: %v", n, r)
				}
			}()
			_, err := docToKhai(p)
			fmt.Printf("(e) %s -> %v\n", n, err)
			if err == nil {
				t.Errorf("(e) %s phải lỗi", n)
			}
		}()
	}
}

// PDF có tọa độ chữ thật: in một bảng HTML (dựng từ mẫu Excel) bằng Chrome.
func TestPDFChromeTable(t *testing.T) {
	for _, nowrap := range []bool{true, false} {
		t.Run(fmt.Sprint("nowrap=", nowrap), func(t *testing.T) { chromeTable(t, nowrap) })
	}
}

func chromeTable(t *testing.T, nowrap bool) {
	xl := "t/samples/ToKhaiHQ7X_QDTQ_309241928240.xlsx"
	want, err := docToKhai(xl)
	if err != nil || len(findBrowsers()) == 0 {
		t.Skip()
	}
	rows, _ := readRows(xl)
	var sb strings.Builder
	sb.WriteString("<html><body style='font:11px Times New Roman'><table style='border-collapse:collapse;width:100%'>")
	for i, r := range rows {
		if i > 60 {
			break
		}
		sb.WriteString("<tr>")
		for _, v := range r {
			sb.WriteString("<td style='padding:2px 14px;" + map[bool]string{true: "white-space:nowrap", false: ""}[nowrap] + "'>" + strings.ReplaceAll(v, "<", "&lt;") + "</td>")
		}
		sb.WriteString("</tr>")
	}
	sb.WriteString("</table></body></html>")
	p, _, err := printOriginal(sb.String())
	if err != nil {
		t.Skip(err)
	}
	dst := filepath.Join(t.TempDir(), "chrome.pdf")
	b, _ := os.ReadFile(p)
	os.WriteFile(dst, b, 0o644)
	got, err := docToKhai(dst)
	t.Logf("%+v err=%v", got, err)
	if err != nil || got.SoTK != want.SoTK || got.NgayISO != want.NgayISO || (nowrap && got.MST != want.MST) {
		t.Errorf("khác mẫu: %+v (%v)", got, err)
	}
}
