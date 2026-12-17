package main

import (
	"math/big"
	"regexp"
	"strings"
)

// ---------- Đọc mã số thuế (MST) từ tờ khai ----------

type mstCand struct{ MST, Ten, Role string }

var (
	reMSTChars = regexp.MustCompile(`^[\d\-‐–—_/]+$`)
	reSci      = regexp.MustCompile(`^\d+(\.\d+)?[eE]\+?\d+$`)
	reDecZero  = regexp.MustCompile(`^(\d+)\.0+$`)
)

// Chuẩn hóa một giá trị thành MST 10 hoặc 13 số; trả về "" nếu không phải MST.
// Xử lý: dấu gạch/cách/chấm, tiền tố "MST:"/"Mã số thuế:", số mất số 0 đầu (9 số -> thêm 0),
// số lưu dạng thập phân/khoa học (700828864.0, 7.00828864E+08), ký tự lạ (nháy đơn, khoảng trắng đặc biệt).
func normMST(v string) string {
	v = strings.NewReplacer("\u00a0", " ", "\u200b", "", "\ufeff", "", "'", "", "’", "", "`", "").Replace(v)
	v = strings.TrimSpace(v)
	lv := strings.ToLower(v)
	for _, p := range []string{"mã số thuế", "mst", "mã"} {
		if strings.HasPrefix(lv, p) {
			v = strings.TrimSpace(v[len(p):])
			lv = strings.ToLower(v)
			break
		}
	}
	v = strings.TrimSpace(strings.TrimPrefix(v, ":"))
	v = strings.NewReplacer(" ", "", ".", "", ",", "").Replace(v)
	// số dạng thập phân / khoa học do Excel lưu: xử lý trước khi bỏ dấu chấm
	return finishMST(v)
}

func finishMST(v string) string {
	if v == "" {
		return ""
	}
	if !reMSTChars.MatchString(v) {
		return ""
	}
	d := onlyDigits(v)
	if len(d) == 9 {
		d = "0" + d
	}
	if len(d) != 10 && len(d) != 13 {
		return ""
	}
	if strings.Trim(d, "0") == "" || strings.Count(d, d[:1]) == len(d) {
		return ""
	}
	return d
}

// normMSTRaw giữ nguyên dấu chấm để nhận ra 700828864.0 và 7.00828864E+08.
func normMSTRaw(v string) string {
	t := strings.TrimSpace(strings.NewReplacer("\u00a0", " ", "'", "", ",", "").Replace(v))
	t = strings.ReplaceAll(t, " ", "")
	if m := reDecZero.FindStringSubmatch(t); m != nil {
		return finishMST(m[1])
	}
	if reSci.MatchString(t) {
		if f, _, err := big.ParseFloat(t, 10, 128, big.ToNearestEven); err == nil {
			i, _ := f.Int(nil)
			return finishMST(i.String())
		}
	}
	return normMST(v)
}

// Tìm mọi MST trong file theo từng mục: người XNK (ưu tiên), người ủy thác, đại lý, còn lại.
func timMSTAll(cells [][]string) []mstCand {
	maAt := func(r []string) (string, bool) {
		for k, v := range r {
			t := strings.TrimSpace(v)
			lt := strings.ToLower(t)
			isLabel := t == "Mã" || t == "Mã:" || lt == "mst" || lt == "mst:" || lt == "mã số thuế" || lt == "mã số thuế:"
			if isLabel {
				for q := k + 1; q < len(r) && q <= k+3; q++ {
					if m := normMSTRaw(r[q]); m != "" {
						return m, true
					}
				}
			} else if strings.HasPrefix(t, "Mã ") || strings.HasPrefix(t, "Mã:") || strings.HasPrefix(lt, "mst") {
				if m := normMSTRaw(t); m != "" {
					return m, true
				}
			}
		}
		return "", false
	}
	tenAt := func(from int) string {
		for j := from; j < len(cells) && j <= from+3; j++ {
			for k, v := range cells[j] {
				if strings.TrimSpace(v) == "Tên" && k+1 < len(cells[j]) {
					return cells[j][k+1]
				}
			}
		}
		return ""
	}
	var out []mstCand
	seen := map[string]bool{}
	add := func(m, ten, role string) {
		if !seen[m] {
			seen[m] = true
			out = append(out, mstCand{m, ten, role})
		}
	}
	for i, r := range cells {
		head := strings.ToLower(strings.Join(r, " "))
		role := ""
		switch {
		case strings.Contains(head, "ủy thác") || strings.Contains(head, "uỷ thác"):
			role = "uythac"
		case strings.Contains(head, "người nhập khẩu") || strings.Contains(head, "người xuất khẩu"):
			role = "nk"
		case strings.Contains(head, "đại lý hải quan") || strings.Contains(head, "người khai hải quan"):
			role = "daily"
		}
		if role == "" {
			continue
		}
		for j := i; j < len(cells) && j <= i+4; j++ {
			if j > i && roleOf(cells[j]) != "" {
				break // sang mục khác
			}
			if m, ok := maAt(cells[j]); ok {
				add(m, tenAt(j+1), role)
				break
			}
		}
	}
	for i, r := range cells {
		if m, ok := maAt(r); ok {
			add(m, tenAt(i+1), "khac")
		}
	}
	return out
}

func roleOf(r []string) string {
	h := strings.ToLower(strings.Join(r, " "))
	if strings.Contains(h, "ủy thác") || strings.Contains(h, "uỷ thác") || strings.Contains(h, "người nhập khẩu") || strings.Contains(h, "người xuất khẩu") || strings.Contains(h, "đại lý hải quan") {
		return "x"
	}
	return ""
}

// Chọn MST chính (người XNK trước) và danh sách MST thay thế.
func pickMST(cells [][]string, soTK string) (mst, ten string, alt []string, role string) {
	all := timMSTAll(cells)
	var list []mstCand
	for _, c := range all {
		if c.MST != soTK {
			list = append(list, c)
		}
	}
	if len(list) == 0 {
		return "", "", nil, ""
	}
	best := 0
	for i, c := range list {
		if c.Role == "nk" {
			best = i
			break
		}
	}
	p := list[best]
	for i, c := range list {
		if i != best {
			alt = append(alt, c.MST)
		}
	}
	names := map[string]string{"nk": "mục Người xuất khẩu/nhập khẩu", "uythac": "mục Người ủy thác", "daily": "mục Đại lý hải quan", "khac": "một ô \"Mã\" trong file"}
	return p.MST, p.Ten, alt, names[p.Role]
}

// Tương thích với kiểm thử cũ.
func timMST(cells [][]string) (string, string) {
	m, t, _, _ := pickMST(cells, "")
	return m, t
}

// Các dạng MST khác để thử khi trang báo "không tồn tại": 10 số của MST 13 số, và các MST khác trong file.
func mstVariants(tk ToKhai) []string {
	seen := map[string]bool{tk.MST: true}
	var out []string
	add := func(m string) {
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	if len(tk.MST) == 13 {
		add(tk.MST[:10])
	}
	for _, a := range tk.MSTAlt {
		add(a)
		if len(a) == 13 {
			add(a[:10])
		}
	}
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

func mstWhy(tk ToKhai) string {
	if tk.MSTRole == "" {
		return "MST do bạn nhập tay"
	}
	return "MST chính lấy từ " + tk.MSTRole
}
