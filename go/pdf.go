package main

import (
	"bytes"
	"embed"
	"encoding/base64"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-pdf/fpdf"
)

//go:embed fonts/*.ttf
var fontFS embed.FS

type gcell struct {
	text string
	imgs [][]byte
}

// Nội dung bản kê đã đọc ra từ trang kết quả (taichinhcong hoặc pus), để dựng PDF thống nhất.
type pdfDoc struct {
	Cuc, ChiCuc, NgayTren string
	HdrImg                []byte // mã vạch ở góc trên phải (kiểu hàng không container)
	Title                 []string
	Items                 []item
	Grid                  [][]gcell
	Head                  []bool
	Notes                 []string
	Footer                string
	Source                string
}

func imgType(b []byte) string {
	switch {
	case len(b) > 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "PNG"
	case len(b) > 3 && b[0] == 0xFF && b[1] == 0xD8:
		return "JPG"
	case len(b) > 4 && string(b[:4]) == "GIF8":
		return "GIF"
	}
	return ""
}

// Dựng PDF bản kê mã vạch từ trang kết quả của taichinhcong (không cần trình duyệt).
func luuPDF(page, soTK string) (string, error) {
	doc, err := parseTCC(page)
	if err != nil {
		return "", err
	}
	return renderPDF(doc, soTK)
}

func parseTCC(page string) (*pdfDoc, error) {
	span := func(id string) string {
		re := regexp.MustCompile(`(?s)id="` + regexp.QuoteMeta(id) + `"[^>]*>(.*?)</span>`)
		if m := re.FindStringSubmatch(page); m != nil {
			return cleanText(m[1])
		}
		return ""
	}
	// Hai kiểu trang: (a) hàng không có container: mã vạch 128 ở góc trên bên phải (ImgBarcode128);
	// (b) có container: mỗi dòng container có một mã QR nằm ngay trong cột (5) của bảng.
	d := &pdfDoc{Source: "taichinhcong.com"}
	if m := regexp.MustCompile(`id="ImgBarcode128"[^>]*src="data:image/png;base64,([^"]+)"|src="data:image/png;base64,([^"]+)"[^>]*id="ImgBarcode128"`).FindStringSubmatch(page); m != nil {
		b64 := m[1]
		if b64 == "" {
			b64 = m[2]
		}
		d.HdrImg, _ = base64.StdEncoding.DecodeString(b64)
	}
	if !strings.Contains(page, "data:image/png;base64,") {
		return nil, &SiteError{"cautruc", "Trang kết quả của taichinhcong.com đã đổi cấu trúc (không tìm thấy ảnh mã vạch)."}
	}
	d.Cuc, d.ChiCuc, d.NgayTren, d.Footer = span("lblTenCucHaiQuan"), span("lblTenChiCucHaiQuan"), span("lblNgayKetXuatDuLieuTren"), span("lblNgayKetXuatDuLieuDuoi")
	if m := regexp.MustCompile(`(?s)id="TieuDeBangKe"[^>]*>(.*?)</td>`).FindStringSubmatch(page); m != nil {
		d.Title = splitBR(m[1])
	} else {
		d.Title = []string{"DANH SÁCH HÀNG HÓA ĐỦ ĐIỀU KIỆN QUA KHU VỰC GIÁM SÁT HẢI QUAN"}
	}
	d.Items = parseItems(page)
	if tm := regexp.MustCompile(`(?s)<table[^>]*class="GridView"[^>]*>(.*?)</table>`).FindStringSubmatch(page); tm != nil {
		d.Grid, d.Head = parseGrid(tm[1])
	}
	if m := regexp.MustCompile(`(?s)id="divGhiChu2"[^>]*>(.*?)<div class="div4"`).FindStringSubmatch(page); m != nil {
		d.Notes = splitBR(m[1])
	}
	return d, nil
}

var (
	reGridRow  = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	reGridCell = regexp.MustCompile(`(?s)<t([hd])[^>]*>(.*?)</t[hd]>`)
	reGridImg  = regexp.MustCompile(`(?s)<img[^>]*src="data:image/(?:png|jpeg|jpg|gif);base64,([^"]+)"[^>]*>`)
)

// Bảng: mỗi ô có chữ và/hoặc ảnh (mã QR trong cột (5) của từng dòng container).
func parseGrid(tbl string) ([][]gcell, []bool) {
	var grid [][]gcell
	var head []bool
	for _, r := range reGridRow.FindAllStringSubmatch(tbl, -1) {
		var cells []gcell
		isHead := false
		for _, c := range reGridCell.FindAllStringSubmatch(r[1], -1) {
			gc := gcell{text: strings.Join(splitBR(reGridImg.ReplaceAllString(c[2], "")), "\n")}
			for _, im := range reGridImg.FindAllStringSubmatch(c[2], -1) {
				if b, err := base64.StdEncoding.DecodeString(im[1]); err == nil {
					gc.imgs = append(gc.imgs, b)
				}
			}
			cells = append(cells, gc)
			isHead = isHead || c[1] == "h"
		}
		if len(cells) > 0 {
			grid = append(grid, cells)
			head = append(head, isHead)
		}
	}
	return grid, head
}

func renderPDF(d *pdfDoc, soTK string) (string, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	for style, file := range map[string]string{"": "LiberationSerif-Regular.ttf", "B": "LiberationSerif-Bold.ttf", "I": "LiberationSerif-Italic.ttf"} {
		b, err := fontFS.ReadFile("fonts/" + file)
		if err != nil {
			return "", err
		}
		pdf.AddUTF8FontFromBytes("S", style, b)
	}
	pdf.SetMargins(15, 15, 15)
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFunc(func() {
		pdf.SetY(-12)
		pdf.SetFont("S", "", 9)
		pdf.CellFormat(0, 5, fmt.Sprintf("%d/{nb}", pdf.PageNo()), "", 0, "R", false, 0, "")
	})
	pdf.SetAutoPageBreak(true, 15)
	pdf.AddPage()
	W := 180.0
	L := 15.0

	// Đầu trang: chi cục bên trái, mã vạch + ngày bên phải
	pdf.SetFont("S", "B", 12)
	y0 := pdf.GetY()
	pdf.SetXY(L, y0+2)
	pdf.CellFormat(W*0.38, 6, d.Cuc, "", 2, "C", false, 0, "")
	pdf.CellFormat(W*0.38, 6, d.ChiCuc, "", 2, "C", false, 0, "")
	ly := pdf.GetY() + 1.5
	pdf.Line(L+W*0.38*0.25, ly, L+W*0.38*0.75, ly)
	bh := 12.0
	if t := imgType(d.HdrImg); t != "" {
		pdf.RegisterImageOptionsReader("bc", fpdf.ImageOptions{ImageType: t}, bytes.NewReader(d.HdrImg))
		bw := 70.0
		bh = 17.5
		pdf.ImageOptions("bc", L+W-bw, y0, bw, bh, false, fpdf.ImageOptions{ImageType: t}, 0, "")
	}
	pdf.SetFont("S", "I", 12)
	pdf.SetXY(L+W*0.4, y0+bh+1)
	pdf.CellFormat(W*0.6, 6, d.NgayTren, "", 1, "R", false, 0, "")

	// Tiêu đề
	pdf.Ln(5)
	pdf.SetFont("S", "B", 13)
	for _, ln := range d.Title {
		pdf.CellFormat(W, 6.5, ln, "", 1, "C", false, 0, "")
	}
	pdf.Ln(5)

	// Các mục 1..9
	field := func(x, w float64, label, val string) {
		pdf.SetX(x)
		pdf.SetFont("S", "B", 11.5)
		lw := pdf.GetStringWidth(label + " ")
		pdf.CellFormat(lw, 6.5, label+" ", "", 0, "L", false, 0, "")
		pdf.SetFont("S", "", 11.5)
		pdf.MultiCell(w-lw, 6.5, val, "", "L", false)
	}
	items := d.Items
	for i := 0; i < len(items); i++ {
		it := items[i]
		// ghép cặp 3-6, 4-7, 5-8 trên cùng dòng như bản gốc
		if i+1 < len(items) && items[i+1].pair {
			y := pdf.GetY()
			field(L+6, W*0.6-6, it.label, it.val)
			y1 := pdf.GetY()
			pdf.SetY(y)
			field(L+W*0.6, W*0.4, items[i+1].label, items[i+1].val)
			if pdf.GetY() < y1 {
				pdf.SetY(y1)
			}
			i++
			continue
		}
		field(L+6, W-6, it.label, it.val)
	}
	pdf.Ln(4)

	grid, head := d.Grid, d.Head
	if len(grid) > 0 {
		n := len(grid[0])
		hasImg := false
		for _, r := range grid {
			for _, c := range r {
				hasImg = hasImg || len(c.imgs) > 0
			}
		}
		widths := make([]float64, n)
		first, imgCol := 12.0, 0.0
		if hasImg {
			imgCol = 44.0 // cột (5): đủ chỗ cho mã QR 38 mm
		}
		rest := W - first - imgCol
		nn := n - 1
		if hasImg {
			nn = n - 2
		}
		for i := range widths {
			widths[i] = rest / float64(nn)
		}
		widths[0] = first
		if hasImg {
			widths[n-1] = imgCol
		}
		lh := 5.5
		const qr = 38.0
		imgN := 0
		drawRow := func(ri int, r []gcell) {
			if head[ri] {
				pdf.SetFont("S", "B", 10.5)
			} else {
				pdf.SetFont("S", "", 11)
			}
			lines := 1
			split := make([][]string, n)
			imgH := 0.0
			for ci := 0; ci < n; ci++ {
				txt := ""
				if ci < len(r) {
					txt = r[ci].text
					if k := len(r[ci].imgs); k > 0 {
						imgH = float64(k)*qr + float64(k-1)*2
					}
				}
				for _, part := range strings.Split(txt, "\n") {
					for _, ln := range pdf.SplitText(part, widths[ci]-2) {
						split[ci] = append(split[ci], ln)
					}
					if part == "" && len(split[ci]) == 0 {
						split[ci] = append(split[ci], "")
					}
				}
				if len(split[ci]) > lines {
					lines = len(split[ci])
				}
			}
			h := float64(lines)*lh + 3
			if !head[ri] && h < 12 {
				h = 12
			}
			if imgH > 0 && h < imgH+6 {
				h = imgH + 6
			}
			y := pdf.GetY()
			x := L
			for ci := 0; ci < n; ci++ {
				pdf.Rect(x, y, widths[ci], h, "D")
				align := "C"
				if !head[ri] && ci > 0 {
					align = "L"
				}
				if !head[ri] && ci == 0 {
					align = "R"
				}
				for li, ln := range split[ci] {
					pdf.SetXY(x+1, y+1.5+float64(li)*lh)
					pdf.CellFormat(widths[ci]-2, lh, ln, "", 0, align, false, 0, "")
				}
				if ci < len(r) {
					for k, im := range r[ci].imgs {
						imgN++
						name := fmt.Sprintf("qr%d", imgN)
						t := imgType(im)
						if t == "" {
							continue
						}
						pdf.RegisterImageOptionsReader(name, fpdf.ImageOptions{ImageType: t}, bytes.NewReader(im))
						pdf.ImageOptions(name, x+(widths[ci]-qr)/2, y+3+float64(k)*(qr+2), qr, qr, false, fpdf.ImageOptions{ImageType: t}, 0, "")
					}
				}
				x += widths[ci]
			}
			pdf.SetXY(L, y+h)
		}
		for ri, r := range grid {
			// ước lượng chiều cao dòng để ngắt trang đúng; dòng tiêu đề được vẽ lại ở trang mới
			need := 12.0
			for _, c := range r {
				if k := len(c.imgs); k > 0 {
					need = float64(k)*(qr+2) + 6
				}
			}
			if !head[ri] && pdf.GetY()+need > 280 {
				pdf.AddPage()
				for hi := range grid {
					if head[hi] {
						drawRow(hi, grid[hi])
						break
					}
				}
			}
			drawRow(ri, r)
		}
	}

	// Ghi chú
	if len(d.Notes) > 0 {
		if pdf.GetY() > 240 {
			pdf.AddPage()
		}
		pdf.Ln(5)
		pdf.SetFont("S", "I", 11)
		pdf.CellFormat(W, 5.5, "Ghi chú:", "", 1, "L", false, 0, "")
		pdf.SetFont("S", "", 10.5)
		for _, ln := range d.Notes {
			t := strings.TrimSpace(ln)
			if t == "Ghi chú:" || t == "" {
				continue
			}
			t = strings.TrimPrefix(t, "Ghi chú:")
			ind := float64(len(ln)-len(strings.TrimLeft(ln, " "))) * 0.9
			pdf.SetX(L + ind)
			pdf.MultiCell(W-ind, 5, strings.TrimSpace(t), "", "L", false)
		}
	}
	pdf.Ln(4)
	pdf.Line(L, pdf.GetY(), L+W, pdf.GetY())
	pdf.Ln(2)
	pdf.SetFont("S", "I", 11)
	pdf.CellFormat(W, 6, d.Footer, "", 1, "L", false, 0, "")

	out := filepath.Join(outDir, soTK+".pdf")
	tmp := out + ".tmp"
	if err := pdf.OutputFileAndClose(tmp); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("không ghi được file PDF: %v", err)
	}
	os.Remove(out)
	if err := os.Rename(tmp, out); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("không ghi đè được %s (file đang mở?): %v", filepath.Base(out), err)
	}
	return out, nil
}

type item struct {
	label, val string
	pair       bool // nằm cột phải (cùng dòng với mục trước)
}

// Lấy các cặp "N. Nhãn:" + giá trị theo thứ tự trên trang.
func parseItems(page string) []item {
	i := strings.Index(page, "lblTenChiCucHQGS")
	if i < 0 {
		return nil
	}
	start := strings.LastIndex(page[:i], "<table")
	end := strings.Index(page[i:], "</table>")
	if start < 0 || end < 0 {
		return nil
	}
	tbl := page[start : i+end]
	var out []item
	for _, tr := range regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`).FindAllStringSubmatch(tbl, -1) {
		tds := regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`).FindAllStringSubmatch(tr[1], -1)
		for k, td := range tds {
			lab := regexp.MustCompile(`(?s)class="TextMediumBold"[^>]*>(.*?)</span>`).FindStringSubmatch(td[1])
			if lab == nil {
				continue
			}
			label := cleanText(lab[1])
			val := ""
			if v := regexp.MustCompile(`(?s)class="TextMedium"[^>]*>(.*?)</span>\s*</span>`).FindStringSubmatch(td[1]); v != nil {
				val = cleanText(v[1])
			} else if v := regexp.MustCompile(`(?s)class="TextMedium"[^>]*>(.*?)</span>`).FindStringSubmatch(td[1]); v != nil {
				val = cleanText(v[1])
			}
			out = append(out, item{label: label, val: val, pair: k > 0})
		}
	}
	return out
}

func cleanText(s string) string {
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, " ", " ")
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

func splitBR(s string) []string {
	parts := regexp.MustCompile(`(?i)<br\s*/?>`).Split(s, -1)
	var out []string
	for _, p := range parts {
		raw := html.UnescapeString(reTag.ReplaceAllString(p, " "))
		indent := strings.HasPrefix(strings.TrimLeft(raw, "\r\n\t "), " ") || strings.Contains(p, "&nbsp;&nbsp;")
		t := cleanText(p)
		if t == "" {
			continue
		}
		if indent {
			t = "      " + t
		}
		out = append(out, t)
	}
	return out
}
