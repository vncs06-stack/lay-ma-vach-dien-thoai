package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- Lỗi do trang taichinhcong (khác lỗi dữ liệu từng lô) ----------

type SiteError struct {
	Kind string // "mang" (không truy cập được) hoặc "cautruc" (trang đổi cấu trúc)
	Msg  string
}

func (e *SiteError) Error() string { return e.Msg }

type SiteState struct {
	OK      bool   `json:"ok"`
	Kind    string `json:"kind"`
	Msg     string `json:"msg"`
	Since   string `json:"since"`
	Checked string `json:"checked"`
}

var (
	siteMu sync.Mutex
	site   = SiteState{OK: true}
)

func siteOK() {
	siteMu.Lock()
	was := site.OK
	site = SiteState{OK: true, Checked: time.Now().Format("15:04")}
	siteMu.Unlock()
	if !was {
		logEv("trang", "taichinhcong.com hoạt động lại, tra lại các lô lỗi do trang")
		requeue(func(j *Job) bool { return j.Loai == "LOI_TRANG" }, "Trang hoạt động lại, đang tra lại…")
	}
}

func siteDown(e *SiteError) {
	siteMu.Lock()
	now := time.Now().Format("15:04")
	changed := site.OK || site.Msg != e.Msg
	if site.OK {
		site.Since = now
	}
	site.OK, site.Kind, site.Msg, site.Checked = false, e.Kind, e.Msg, now
	siteMu.Unlock()
	if changed {
		logEv("trang", "Lỗi trang: %s", e.Msg)
	}
}

func getSite() SiteState {
	siteMu.Lock()
	defer siteMu.Unlock()
	return site
}

// Kiểm tra trang chủ còn đúng form tra cứu mã vạch như công cụ đang dùng.
var siteLastTry time.Time

func checkSite() {
	siteMu.Lock()
	siteLastTry = time.Now()
	siteMu.Unlock()
	body, status, err := callSite(func() (*http.Response, error) { return client.Get(siteURL) })
	if err != nil {
		if status >= 400 {
			siteDown(&SiteError{"mang", fmt.Sprintf("taichinhcong.com đang lỗi (mã %d).", status)})
		} else {
			siteDown(&SiteError{"mang", "Không truy cập được taichinhcong.com (mất mạng hoặc trang đang lỗi)."})
		}
		return
	}
	if status >= 400 {
		siteDown(&SiteError{"mang", fmt.Sprintf("taichinhcong.com đang lỗi (mã %d).", status)})
		return
	}
	var miss []string
	for _, k := range []string{"/Home/MaVachKVGS", `name="maDoanhNghiep"`, `name="maHaiQuan"`, `name="soToKhai"`, `name="ngayToKhai"`} {
		if !strings.Contains(body, k) {
			miss = append(miss, strings.TrimSuffix(strings.TrimPrefix(k, `name="`), `"`))
		}
	}
	if len(miss) > 0 {
		siteDown(&SiteError{"cautruc", "Trang taichinhcong.com đã thay đổi form tra cứu mã vạch (không thấy: " + strings.Join(miss, ", ") + "). Công cụ cần được cập nhật."})
		return
	}
	siteOK()
}

func siteWatch() {
	for {
		checkSite()
		wait := 10 * time.Minute
		if !getSite().OK {
			wait = 2 * time.Minute
		}
		time.Sleep(wait)
	}
}

func apiSiteCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	checkSite()
	writeJSON(w, getSite())
}

// ---------- Tự kiểm tra lại lô chưa thông quan ----------

type Settings struct {
	AutoOn     bool              `json:"autoOn"`
	Minutes    int               `json:"minutes"`
	Notify     bool              `json:"notify"`
	Sound      bool              `json:"sound"`
	SaveSub    string            `json:"saveSub"`   // "", "ngay", "dn": chia thư mục con khi lưu
	SaveKinds  map[string]string `json:"saveKinds"` // thư mục dùng gần nhất theo kiểu tải
	SaveRecent []string          `json:"saveRecent"`
	SavePinned []string          `json:"savePinned"`
	SaveAsk    bool              `json:"saveAsk"`   // true: luôn hỏi nơi lưu; false: lưu thẳng vào thư mục mặc định
	SaveFixed  string            `json:"saveFixed"` // thư mục tải về mặc định (rỗng = Downloads\\MaVach_TaiVe)
	SaveDir    string            `json:"saveDir"`   // thư mục đã chọn lần trước khi tải PDF
	PdfKieu    string            `json:"pdf"`       // "goc" (in bằng Edge/Chrome) hoặc "tuve"
	Pus        bool              `json:"pus"`       // dùng pus.customs.gov.vn khi taichinhcong lỗi
}

var (
	setMu    sync.Mutex
	settings = Settings{AutoOn: true, Minutes: 30, Notify: true, Sound: true, Pus: true, PdfKieu: "goc"}
	nextAuto time.Time
)

// đơn vị chu kỳ (để chạy thử nhanh có thể đổi sang giây)
func unit() time.Duration {
	if os.Getenv("MAVACH_TEST_FAST") != "" {
		return time.Second
	}
	return time.Minute
}

func settingsPath() string { return filepath.Join(baseDir, "cai_dat.json") }

func loadSettings() {
	if b, err := os.ReadFile(settingsPath()); err == nil {
		json.Unmarshal(b, &settings)
	}
	if settings.Minutes < 5 {
		settings.Minutes = 30
	}
	if os.Getenv("MAVACH_PDF_KIEU") == "" { // giao diện không còn ô chọn kiểu PDF: luôn in PDF gốc từ trang web
		settings.PdfKieu = "goc"
	}
	nextAuto = time.Now().Add(time.Duration(settings.Minutes) * unit())
}

func getSettings() (Settings, time.Time) {
	setMu.Lock()
	defer setMu.Unlock()
	return settings, nextAuto
}

func apiSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		q := r.URL.Query()
		setMu.Lock()
		if v := q.Get("auto"); v != "" {
			settings.AutoOn = v == "1"
		}
		if v := q.Get("notify"); v != "" {
			settings.Notify = v == "1"
		}
		if v := q.Get("sound"); v != "" {
			settings.Sound = v == "1"
		}
		if v := q.Get("savesub"); v == "" || v == "ngay" || v == "dn" || v == "none" {
			if q.Has("savesub") {
				settings.SaveSub = strings.TrimPrefix(v, "none")
			}
		}
		if v := q.Get("saveask"); v != "" {
			settings.SaveAsk = v == "1"
		}
		if v := q.Get("pdf"); v == "goc" || v == "tuve" || v == "goc+tuve" {
			settings.PdfKieu = v
		}
		if v := q.Get("pus"); v != "" {
			settings.Pus = v == "1"
		}
		if v := q.Get("minutes"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 5 && n <= 720 {
				settings.Minutes = n
			} else {
				setMu.Unlock()
				http.Error(w, "Chu kỳ từ 5 đến 720 phút", 400)
				return
			}
		}
		nextAuto = time.Now().Add(time.Duration(settings.Minutes) * unit())
		b, _ := json.MarshalIndent(settings, "", "  ")
		os.WriteFile(settingsPath(), b, 0o644)
		setMu.Unlock()
	}
	s, n := getSettings()
	writeJSON(w, map[string]any{"autoOn": s.AutoOn, "minutes": s.Minutes, "notify": s.Notify, "sound": s.Sound, "pus": s.Pus, "pdf": s.PdfKieu, "saveRecent": s.SaveRecent, "savePinned": s.SavePinned, "saveKinds": s.SaveKinds, "next": n.Format("15:04")})
}

func autoRecheckLoop() {
	for {
		time.Sleep(unit() / 3)
		s, n := getSettings()
		reprintJobs(0)
		if !s.AutoOn || time.Now().Before(n) {
			continue
		}
		setMu.Lock()
		nextAuto = time.Now().Add(time.Duration(settings.Minutes) * unit())
		setMu.Unlock()
		if !getSite().OK {
			continue
		}
		k := requeue(func(j *Job) bool { return j.Loai == "CHUA_TKTQ" }, "Tự kiểm tra lại…")
		if k > 0 {
			logEv("tudong", "Tự kiểm tra lại %d lô chưa thông quan", k)
		}
	}
}

func requeue(match func(*Job) bool, note string) int {
	var todo []*Job
	mu.Lock()
	for _, j := range jobs {
		if j.Loai != "CHO" && j.Loai != "DANG" && !j.Hidden && match(j) {
			j.Loai, j.ChiTiet = "CHO", note
			todo = append(todo, j)
		}
	}
	mu.Unlock()
	for _, j := range todo {
		enqueue(j)
	}
	return len(todo)
}

func apiSeen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	mu.Lock()
	for _, j := range jobs {
		j.Moi = false
	}
	mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

func pusEnabled() bool {
	setMu.Lock()
	defer setMu.Unlock()
	return settings.Pus
}

func apiPusTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	pusMu.Lock()
	pusDownUntil = time.Time{}
	pusMu.Unlock()
	writeJSON(w, pusSelfTest())
}

func apiPdfTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	writeJSON(w, pdfSelfTest())
}
