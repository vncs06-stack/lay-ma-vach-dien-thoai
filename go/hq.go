package main

import (
	_ "embed"
	"encoding/json"
	"golang.org/x/text/unicode/norm"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ---------- Chọn mã hải quan: nhiều nguồn, có độ chắc chắn ----------
// Thứ tự ưu tiên: mã bạn tự thêm > mã đã tra thành công trước đó > mã trong "Địa điểm lưu kho" khớp bảng tra
// > bảng tra theo tên chi cục > đoán từ "Địa điểm lưu kho".
// Nguồn bảng: taichinhcong.com (Ma_DVHQ), bảng mã đơn vị HQ theo QĐ mới (mã mới/cũ sau sắp xếp 2025,
// hptoancau.com), danh mục mã chi cục (nitoda.com, thuvienxuatnhapkhau.com).

//go:embed mahq_valid.json
var embeddedValid []byte

type hqCand struct {
	Code string
	Src  string // mô tả nguồn
	Sure bool   // độ chắc chắn cao
}

var (
	validMu    sync.RWMutex
	validCodes = map[string]bool{}
	learned    = map[string]string{} // tên chi cục -> mã đã tra thành công
	overridden = map[string]bool{}   // tên chi cục có trong MA_HAI_QUAN_THEM.txt
	reKho      = regexp.MustCompile(`^[0-9]{2}[A-Z0-9]{2}`)
)

func learnedPath() string { return filepath.Join(baseDir, "MA_HAI_QUAN_DA_HOC.json") }

func loadValidAndLearned() {
	var list []string
	json.Unmarshal(embeddedValid, &list)
	validMu.Lock()
	for _, c := range list {
		validCodes[c] = true
	}
	if b, err := os.ReadFile(learnedPath()); err == nil {
		json.Unmarshal(b, &learned)
	}
	validMu.Unlock()
}

func rememberHQ(ten, code string) {
	if ten == "" || code == "" {
		return
	}
	validMu.Lock()
	if learned[ten] == code {
		validMu.Unlock()
		return
	}
	learned[ten] = code
	b, _ := json.MarshalIndent(learned, "", "  ")
	validMu.Unlock()
	os.WriteFile(learnedPath(), b, 0o644)
	logEv("he", "Ghi nhớ mã hải quan: %s = %s (tra thành công)", ten, code)
}

func maHQPlan(tk ToKhai) []hqCand {
	var out []hqCand
	add := func(code, src string, sure bool) {
		if code == "" {
			return
		}
		for _, o := range out {
			if o.Code == code {
				return
			}
		}
		out = append(out, hqCand{code, src, sure})
	}
	mhqMu.RLock()
	table := append([]string(nil), maHQ[tk.TenHQ]...)
	isOvr := overridden[tk.TenHQ]
	fuzzy := ""
	if len(table) == 0 {
		if k := fuzzyName(tk.TenHQ); k != "" {
			table = append(table, maHQ[k]...)
			fuzzy = k
		}
	}
	mhqMu.RUnlock()
	validMu.RLock()
	defer validMu.RUnlock()
	if isOvr {
		for _, c := range table {
			add(c, "bạn tự thêm trong "+overrideTxt, true)
		}
	}
	if c := learned[tk.TenHQ]; c != "" {
		add(c, "đã tra thành công lần trước", true)
	}
	kho := ""
	if reKho.MatchString(tk.KhoLuu) {
		kho = tk.KhoLuu[:4]
	}
	if kho != "" && contains(table, kho) {
		add(kho, "khớp cả bảng tra và địa điểm lưu kho", true)
	}
	for _, c := range table {
		if fuzzy != "" {
			add(c, "bảng tra theo tên gần giống ("+fuzzy+")", len(table) == 1)
		} else if len(table) == 1 {
			add(c, "bảng tra theo tên chi cục", true)
		} else {
			add(c, "bảng tra (tên khớp nhiều mã, thử lần lượt)", false)
		}
	}
	if kho != "" {
		if validCodes[kho] {
			add(kho, "đoán từ địa điểm lưu kho (mã có trong danh mục)", false)
		} else {
			add(kho, "đoán từ địa điểm lưu kho (mã KHÔNG có trong danh mục, độ chắc thấp)", false)
		}
	}
	return out
}

// Chuẩn hóa tên chi cục để so khớp mềm: bỏ dấu, khoảng trắng, ký tự lạ và tiền tố HQ.
func normHQName(s string) string {
	s = strings.ToUpper(norm.NFD.String(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == 'Đ' {
			b.WriteRune('D')
		}
	}
	return strings.TrimPrefix(b.String(), "HQ")
}

// Tên không có trong bảng: tìm tên gần giống (cùng sau chuẩn hóa, hoặc cái này chứa cái kia khi đủ dài). Gọi khi giữ mhqMu.
func fuzzyName(ten string) string {
	n := normHQName(ten)
	if len(n) < 4 {
		return ""
	}
	var keys []string
	for k := range maHQ {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if normHQName(k) == n {
			return k
		}
	}
	best := ""
	for _, k := range keys {
		kn := normHQName(k)
		if len(kn) >= 5 && len(n) >= 5 && (strings.Contains(n, kn) || strings.Contains(kn, n)) {
			if best == "" || len(kn) > len(normHQName(best)) {
				best = k
			}
		}
	}
	return best
}

// Mở rộng khi mọi mã trong kế hoạch đều "không tồn tại": các mã hợp lệ cùng 2 số đầu (cùng vùng/tỉnh) với mã đã thử, tối đa max mã.
func widerHQ(tk ToKhai, tried []string, max int) []string {
	have := map[string]bool{}
	pre := map[string]bool{}
	for _, c := range tried {
		have[c] = true
		if len(c) >= 2 {
			pre[c[:2]] = true
		}
	}
	if reKho.MatchString(tk.KhoLuu) {
		pre[tk.KhoLuu[:2]] = true
	}
	validMu.RLock()
	defer validMu.RUnlock()
	var out []string
	for c := range validCodes {
		if !have[c] && len(c) == 4 && pre[c[:2]] {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	// ưu tiên mã cùng 4 ký tự đầu kho, rồi cùng ký tự thứ 3-4 giống kho
	kho := ""
	if reKho.MatchString(tk.KhoLuu) {
		kho = tk.KhoLuu[:4]
	}
	sort.SliceStable(out, func(i, j int) bool {
		return commonLen(out[i], kho) > commonLen(out[j], kho)
	})
	if len(out) > max {
		out = out[:max]
	}
	return out
}

func commonLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}
