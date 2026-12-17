package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xuri/excelize/v2"
)

// ---------- Nhật ký hoạt động (hiện trên giao diện + ghi vào nhat_ky.log) ----------

type Event struct {
	Time string `json:"time"`
	Kind string `json:"kind"` // nhan, ok, chua, loi, trang, tudong, he
	Msg  string `json:"msg"`
}

var (
	evMu   sync.Mutex
	events []Event // cũ -> mới, tối đa 2000
)

const maxEvents = 2000

func logEv(kind, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Printf("[%s] %s", kind, msg)
	evMu.Lock()
	events = append(events, Event{Time: time.Now().Format("2006-01-02 15:04:05"), Kind: kind, Msg: msg})
	if len(events) > maxEvents {
		events = append([]Event(nil), events[len(events)-maxEvents:]...)
	}
	evMu.Unlock()
}

// Nạp lại phần cuối của nhật ký lần chạy trước để xem được lịch sử hoạt động.
func loadEventsFromLog(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	var tail []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		ln := sc.Text()
		if len(ln) < 21 || ln[4] != '/' || ln[7] != '/' {
			continue
		}
		t := strings.ReplaceAll(ln[:19], "/", "-")
		msg := strings.TrimSpace(ln[19:])
		kind := "he"
		if strings.HasPrefix(msg, "[") {
			if k := strings.Index(msg, "]"); k > 1 {
				kind = msg[1:k]
				msg = strings.TrimSpace(msg[k+1:])
			}
		}
		switch kind {
		case "nhan", "ok", "chua", "loi", "trang", "tudong", "he", "qua":
		default: // dòng nhật ký kiểu cũ: [OK] / [LOI]...
			switch strings.ToUpper(kind) {
			case "OK":
				kind = "ok"
			case "CHUA_TKTQ":
				kind = "chua"
			case "LOI", "LOI_TRANG":
				kind = "loi"
			case "DA_QUA":
				kind = "qua"
			default:
				kind = "he"
			}
		}
		tail = append(tail, Event{t, kind, msg})
		if len(tail) > 500 {
			tail = tail[1:]
		}
	}
	evMu.Lock()
	events = append(tail, events...)
	evMu.Unlock()
}

func apiLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind, text := q.Get("kind"), strings.ToLower(q.Get("q"))
	evMu.Lock()
	defer evMu.Unlock()
	out := make([]Event, 0, 300)
	for i := len(events) - 1; i >= 0 && len(out) < 500; i-- {
		e := events[i]
		if kind != "" && e.Kind != kind {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(e.Msg), text) {
			continue
		}
		out = append(out, e)
	}
	writeJSONSame(w, r, map[string]any{"events": out, "total": len(events), "file": filepath.Join(baseDir, "nhat_ky.log")})
}

// ---------- Tiến độ xử lý nhiều file ----------

var (
	progMu                sync.Mutex
	progTotal, progDone   int
	progStart, progFinish time.Time
)

func trackAdd(n int) {
	progMu.Lock()
	if progDone >= progTotal { // đợt mới
		progTotal, progDone = 0, 0
		progStart = time.Now()
	}
	progTotal += n
	progMu.Unlock()
}

func trackDone() {
	progMu.Lock()
	progDone++
	if progDone >= progTotal {
		progFinish = time.Now()
	}
	progMu.Unlock()
}

func progJSON() map[string]any {
	progMu.Lock()
	defer progMu.Unlock()
	running := progDone < progTotal
	eta := -1
	if running && progDone > 0 {
		per := time.Since(progStart) / time.Duration(progDone)
		eta = int((per * time.Duration(progTotal-progDone)).Seconds())
	}
	ago := -1
	if !running && progTotal > 0 {
		ago = int(time.Since(progFinish).Seconds())
	}
	return map[string]any{"total": progTotal, "done": progDone, "running": running, "eta": eta, "ago": ago}
}

// Mọi lô đưa vào hàng đợi đều đi qua đây để thanh tiến độ đếm đúng.
func enqueue(j *Job) {
	trackAdd(1)
	queue <- j
}

// ---------- Tìm lịch sử theo khoảng ngày ----------

func apiHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := strings.ReplaceAll(q.Get("from"), "-", "")
	to := strings.ReplaceAll(q.Get("to"), "-", "")
	status, text := q.Get("status"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	histMu.Lock()
	defer histMu.Unlock()
	ckey := histFileKey() + "|" + r.URL.RawQuery
	histCacheMu.Lock()
	if histCacheKey == ckey && histCacheVal != nil {
		v := histCacheVal
		histCacheMu.Unlock()
		writeJSONSame(w, r, v)
		return
	}
	histCacheMu.Unlock()
	f, err := excelize.OpenFile(histPath)
	if err != nil {
		writeJSON(w, map[string]any{"rows": []any{}, "count": 0, "sheets": []string{}})
		return
	}
	defer f.Close()
	sheets := f.GetSheetList()
	sort.Slice(sheets, func(a, b int) bool { return dayKey(sheets[a]) > dayKey(sheets[b]) })
	rows := []map[string]string{}
	truncated := false
	for _, sh := range sheets {
		k := dayKey(sh)
		if (from != "" && k < from) || (to != "" && k > to) {
			continue
		}
		for _, m := range readHistSheet(f, sh) {
			l := loaiFromText(m["Kết quả"])
			switch status {
			case "OK":
				if l != "OK" && l != "DA_QUA" {
					continue
				}
			case "CHUA_TKTQ", "DA_QUA":
				if l != status {
					continue
				}
			case "LOI":
				if l != "LOI" && l != "LOI_TRANG" {
					continue
				}
			}
			if text != "" {
				hay := strings.ToLower(m["Số tờ khai"] + " " + m["Doanh nghiệp"] + " " + m["MST"] + " " + m["File Excel gốc"])
				if !strings.Contains(hay, text) {
					continue
				}
			}
			m["Ngày xử lý"] = sh
			rows = append(rows, m)
			if len(rows) >= 5000 {
				truncated = true
				break
			}
		}
		if truncated {
			break
		}
	}
	out := map[string]any{"rows": rows, "count": len(rows), "truncated": truncated, "sheets": sheets}
	histCacheMu.Lock()
	histCacheKey, histCacheVal = ckey, out
	histCacheMu.Unlock()
	writeJSONSame(w, r, out)
}

// ---------- Tải PDF về chỗ người dùng chọn ----------

// GET /api/pdf?so=<số tờ khai>  trả file PDF trong thư mục mã vạch (chỉ file <số>.pdf, không đọc chỗ khác).
func apiPDF(w http.ResponseWriter, r *http.Request) {
	so := filepath.Base(strings.TrimSpace(r.URL.Query().Get("so")))
	for _, c := range so {
		if c < '0' || c > '9' {
			http.Error(w, "số tờ khai không hợp lệ", 400)
			return
		}
	}
	p := filepath.Join(outDir, so+".pdf")
	b, err := os.ReadFile(p)
	if err != nil {
		http.Error(w, "chưa có file PDF của lô này", 404)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `attachment; filename="`+so+`.pdf"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// Gộp nhiều PDF vào một file .zip. X-Co: số file đã có, X-Thieu: số tờ khai chưa có PDF.
func apiZip(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	var miss []string
	n := 0
	seen := map[string]bool{}
	for _, so := range strings.Split(r.URL.Query().Get("so"), ",") {
		so = strings.TrimSpace(so)
		ok := so != "" && len(so) <= 20
		for _, c := range so {
			if c < '0' || c > '9' {
				ok = false
			}
		}
		if !ok || seen[so] {
			continue
		}
		seen[so] = true
		b, err := os.ReadFile(filepath.Join(outDir, so+".pdf"))
		if err != nil {
			miss = append(miss, so)
			continue
		}
		f, err := zw.Create(so + ".pdf")
		if err == nil {
			_, err = f.Write(b)
		}
		if err != nil {
			miss = append(miss, so)
			continue
		}
		n++
	}
	zw.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="MaVach.zip"`)
	w.Header().Set("X-Co", strconv.Itoa(n))
	w.Header().Set("X-Thieu", strings.Join(miss, ","))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(buf.Bytes())
}
