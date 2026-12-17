package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// ---------- Xóa lô (khác "Ẩn": xóa khỏi bảng, tùy chọn xóa PDF và dòng lịch sử Excel) ----------

func tombPath() string { return filepath.Join(baseDir, "lo_da_xoa.json") }

var tombLayout = "02/01/2006 15:04:05"

func loadTombs() map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(tombPath()); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

func saveTombs(m map[string]string) {
	if len(m) == 0 {
		os.Remove(tombPath())
		return
	}
	b, _ := json.Marshal(m)
	os.WriteFile(tombPath(), b, 0o644)
}

// dòng lịch sử có được coi là đã bị xóa (cập nhật trước thời điểm xóa) không
func tombSkips(tombs map[string]string, so, stamp string) bool {
	t, ok := tombs[so]
	if !ok || so == "" {
		return false
	}
	del, e1 := time.ParseInLocation(tombLayout, t, time.Local)
	s := strings.TrimSpace(stamp)
	if len(s) > 16 {
		s = s[:16]
	}
	up, e2 := time.ParseInLocation("02/01/2006 15:04", s, time.Local)
	if e1 != nil || e2 != nil {
		return true
	}
	return !up.After(del)
}

// đường dẫn nằm trong thư mục PDF và là .pdf
func inOutDir(p string) bool {
	if p == "" || !strings.EqualFold(filepath.Ext(p), ".pdf") {
		return false
	}
	rel, err := filepath.Rel(outDir, p)
	return err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

type delResult struct {
	Count    int      `json:"count"`    // số lô bị xóa / sẽ xóa
	Busy     int      `json:"busy"`     // lô đang xử lý, bỏ qua
	Pdf      int      `json:"pdf"`      // số file PDF đã xóa / sẽ xóa
	PdfFail  []string `json:"pdfFail"`  // PDF không xóa được (đang mở/khóa)
	PdfKeep  int      `json:"pdfKeep"`  // PDF giữ lại vì lô khác còn dùng
	HistRows int      `json:"histRows"` // dòng lịch sử đã xóa
	HistFail string   `json:"histFail"` // lý do không xóa được lịch sử
}

// POST /api/delete?so=a,b,c | upto=yyyy-mm-dd  [&preview=1][&pdf=1][&hist=1]
func apiDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	q := r.URL.Query()
	preview := q.Get("preview") != ""
	wantPDF, wantHist := q.Get("pdf") != "", q.Get("hist") != ""
	sos := map[string]bool{}
	for _, s := range strings.Split(q.Get("so"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			sos[s] = true
		}
	}
	upto := strings.ReplaceAll(q.Get("upto"), "-", "")
	if len(sos) == 0 && len(upto) != 8 {
		http.Error(w, "Chọn lô hoặc ngày cần xóa", 400)
		return
	}
	var res delResult
	res.PdfFail = []string{}
	mu.Lock()
	var del []*Job
	delSet := map[*Job]bool{}
	for _, j := range jobs {
		match := false
		if len(sos) > 0 {
			match = sos[j.TK.SoTK] && j.TK.SoTK != ""
		} else {
			match = jobDay(j) <= upto
		}
		if !match {
			continue
		}
		if j.Loai == "CHO" || j.Loai == "DANG" {
			res.Busy++
			continue
		}
		del = append(del, j)
		delSet[j] = true
	}
	res.Count = len(del)
	// PDF cần xóa (không trùng lặp, không xóa nếu lô còn lại dùng chung)
	keepSo, keepPDF := map[string]bool{}, map[string]bool{}
	for _, j := range jobs {
		if !delSet[j] {
			keepSo[j.TK.SoTK] = true
			if j.PDF != "" {
				keepPDF[strings.ToLower(j.PDF)] = true
			}
		}
	}
	pdfs := map[string]bool{}
	for _, j := range del {
		for _, p := range []string{j.PDF, filepath.Join(outDir, j.TK.SoTK+".pdf")} {
			if j.TK.SoTK == "" && p != j.PDF {
				continue
			}
			if !inOutDir(p) || !fileExists(p) || pdfs[p] {
				continue
			}
			base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
			if keepPDF[strings.ToLower(p)] || keepSo[base] {
				res.PdfKeep++
				continue
			}
			pdfs[p] = true
		}
	}
	res.Pdf = len(pdfs)
	if preview {
		mu.Unlock()
		writeJSON(w, res)
		return
	}
	// bỏ khỏi danh sách
	var keep []*Job
	for _, j := range jobs {
		if !delSet[j] {
			keep = append(keep, j)
		}
	}
	jobs = keep
	for _, j := range del {
		delete(prevLoai, j.ID)
	}
	saveHidden()
	mu.Unlock()
	soDel := map[string]bool{}
	for _, j := range del {
		if j.TK.SoTK != "" {
			soDel[j.TK.SoTK] = true
		}
		if j.SoGoc != "" {
			soDel[j.SoGoc] = true
		}
	}
	// ghi dấu đã xóa để lô chưa TKTQ không tự hiện lại từ file lịch sử khi mở lại công cụ
	tombs := loadTombs()
	now := time.Now().Format(tombLayout)
	for s := range soDel {
		tombs[s] = now
	}
	saveTombs(tombs)
	if wantPDF {
		res.Pdf = 0
		for p := range pdfs {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				res.PdfFail = append(res.PdfFail, filepath.Base(p))
			} else {
				res.Pdf++
			}
		}
	} else {
		res.Pdf = 0
	}
	if wantHist {
		res.HistRows, res.HistFail = deleteHistRows(soDel)
	}
	logEv("he", "ĐÃ XÓA %d lô (xóa PDF: %v → %d file, %d không xóa được; xóa lịch sử Excel: %v → %d dòng %s). Không hoàn tác được.",
		res.Count, wantPDF, res.Pdf, len(res.PdfFail), wantHist, res.HistRows, res.HistFail)
	writeJSON(w, res)
}

// Xóa các dòng có số tờ khai trong tập `sos` khỏi file lịch sử Excel (và hàng đợi ghi lịch sử).
func deleteHistRows(sos map[string]bool) (int, string) {
	histMu.Lock()
	defer histMu.Unlock()
	var np []Job
	for _, j := range pendingHist {
		if !sos[j.TK.SoTK] {
			np = append(np, j)
		}
	}
	if len(np) != len(pendingHist) {
		pendingHist = np
		persistPendingHist()
	}
	if _, e := os.Stat(histPath); e != nil {
		return 0, ""
	}
	fh, err := os.OpenFile(histPath, os.O_RDWR, 0)
	if err != nil {
		return 0, "file LichSu_MaVach.xlsx đang mở bằng Excel, hãy đóng file rồi xóa lại (lô đã bỏ khỏi bảng)"
	}
	fh.Close()
	f, err := excelize.OpenFile(histPath)
	if err != nil {
		return 0, "không mở được file lịch sử: " + err.Error()
	}
	defer f.Close()
	n := 0
	for _, sh := range f.GetSheetList() {
		rows, _ := f.GetRows(sh)
		for i := len(rows) - 1; i >= 1; i-- {
			if len(rows[i]) > 1 && sos[rows[i][1]] {
				if f.RemoveRow(sh, i+1) == nil {
					n++
				}
			}
		}
	}
	if n == 0 {
		return 0, ""
	}
	for _, sh := range f.GetSheetList() { // bỏ sheet ngày đã hết dòng
		if rows, _ := f.GetRows(sh); len(rows) <= 1 && len(f.GetSheetList()) > 1 {
			f.DeleteSheet(sh)
		}
	}
	tmp := strings.TrimSuffix(histPath, ".xlsx") + ".tam.xlsx"
	if err := f.SaveAs(tmp); err != nil {
		os.Remove(tmp)
		return 0, "không ghi được file lịch sử: " + err.Error()
	}
	if err := os.Rename(tmp, histPath); err != nil {
		os.Remove(tmp)
		return 0, "file LichSu_MaVach.xlsx đang mở bằng Excel, hãy đóng file rồi xóa lại (lô đã bỏ khỏi bảng)"
	}
	return n, ""
}

var _ = fmt.Sprint
