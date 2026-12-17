package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Tờ khai luồng vàng/đỏ bị sửa hoặc chuyển kiểm: số tờ khai tăng chữ số cuối (…230 -> …231 … -> …239),
// 11 số đầu giữ nguyên. Khi số trong file không tra được thì thử các đuôi cao hơn ,
// thử từ bé tới lớn, chọn số cao nhất có bản kê = bản mới nhất.
func process(j Job) Job {
	res := processBase(j)
	if res.TK.SoTK == "" || len(res.TK.SoTK) != 12 || res.Loai == "LOI_TRANG" {
		return res
	}
	orig := res.TK.SoTK
	if res.SoGoc != "" {
		orig = res.SoGoc
	}
	cur := res.TK.SoTK
	// không có mã vạch vì: số không tồn tại, hoặc "chưa được cấp phép qua khu vực giám sát" (số cũ bị sửa/chuyển kiểm)
	notFound := (res.Loai == "LOI" || res.Loai == "CHUA_TKTQ") && res.PDF == "" && !res.ChoIn &&
		(strings.Contains(res.ChiTiet, "không tồn tại") || strings.Contains(res.ChiTiet, "chưa được cấp phép") || strings.Contains(res.ChiTiet, "Không lấy được mã vạch"))
	noList := res.Loai == "DA_QUA" && res.PDF == ""
	if !(notFound || noList) {
		return res
	}
	d := int(cur[11] - '0')
	hqs := []string{}
	if res.MaHQ != "" {
		hqs = []string{res.MaHQ}
	} else {
		for _, c := range maHQPlan(res.TK) {
			if len(hqs) < 2 {
				hqs = append(hqs, c.Code)
			}
		}
	}
	if len(hqs) == 0 {
		return res
	}
	srcOf := map[string]hqCand{}
	for _, h := range hqs {
		srcOf[h] = hqCand{h, "mã đã dùng cho số trước", true}
	}
	// một tờ khai chỉ có một mã vạch: thử từ đuôi kế tiếp lên 9, gặp đuôi nào có kết quả đầu tiên thì dừng ngay
	var order []int
	for t := d + 1; t <= 9; t++ {
		order = append(order, t)
	}
	type found struct {
		t   int
		job Job
		pdf bool
		had bool
	}
	var fs []found
	var tried []string
	for _, t := range order {
		tk2 := res.TK
		tk2.SoTK = cur[:11] + fmt.Sprint(t)
		tried = append(tried, fmt.Sprint(t))
		had := fileExists(filepath.Join(outDir, tk2.SoTK+".pdf"))
		r2, nf := lookupHQ(res, j, tk2, hqs, srcOf)
		logEv("duoi", "Thử số %s (từ số %s): %s", tk2.SoTK, cur, r2.Loai)
		if r2.Loai == "LOI_TRANG" {
			return res // trang lỗi: giữ kết quả cũ, lần sau thử lại
		}
		if nf || r2.Loai == "LOI" || r2.Loai == "" {
			continue
		}
		if r2.Loai == "DA_QUA" && r2.PDF == "" && !strings.Contains(r2.ChiTiet, "giám sát xác nhận") {
			continue
		}
		if r2.PDF == "" && r2.Loai != "DA_QUA" {
			continue // đuôi này tồn tại nhưng chưa có mã vạch (chưa cấp phép…): thử đuôi kế tiếp
		}
		hasPage := r2.PDF != "" && filepath.Base(r2.PDF) == tk2.SoTK+".pdf"
		r2.TK.SoTK = tk2.SoTK
		fs = append(fs, found{t, r2, hasPage, had})
		break
	}
	if len(fs) == 0 {
		if (notFound || noList) && len(tried) > 0 {
			res.ChiTiet += " Đã thử thêm các số đuôi " + strings.Join(tried, ", ") + " (số sau khi sửa/chuyển kiểm): không có số nào có mã vạch. Nếu biết số mới, gõ vào ô số tờ khai rồi Tra lại."
		}
		return res
	}
	// chọn: ưu tiên số có bản kê (mã vạch) hiện hành, trong đó đuôi lớn nhất; nếu không có thì đuôi lớn nhất
	best := -1
	for i, f := range fs {
		if best < 0 || (f.pdf && !fs[best].pdf) || (f.pdf == fs[best].pdf && f.t > fs[best].t) {
			best = i
		}
	}
	var all []string
	for i, f := range fs {
		all = append(all, fmt.Sprintf("%s%d", cur[:11], f.t))
		if i != best && f.pdf && !f.had { // bỏ PDF của số không được chọn do dò sinh ra
			{
				os.Remove(filepath.Join(outDir, cur[:11]+fmt.Sprint(f.t)+".pdf"))
			}
		}
	}
	r2 := fs[best].job
	r2.SoGoc = orig
	warn := "Số trong file " + orig + ", số hiện hành " + r2.TK.SoTK + " (đã sửa/chuyển kiểm)."
	if len(fs) > 1 {
		warn += " Các số tồn tại: " + strings.Join(all, ", ") + "."
	}
	r2.ChiTiet = warn + " " + r2.ChiTiet
	logEv("duoi", "%s", warn)
	return r2
}

func reverse(s []string) []string {
	o := make([]string, len(s))
	for i, v := range s {
		o[len(s)-1-i] = v
	}
	return o
}
