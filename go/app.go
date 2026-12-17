package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xuri/excelize/v2"
)

//go:embed ui.html
var uiHTML []byte

//go:embed logo.png
var logoPNG []byte

const (
	inDirName   = "THA_FILE_EXCEL_VAO_DAY"
	doneDirName = "DA_XU_LY"
	histName    = "LichSu_MaVach.xlsx"
	outDirName  = "MA_VACH_DA_LAY"
)

// Loai: CHO (đang chờ), DANG (đang xử lý), OK, CHUA_TKTQ, LOI
type Job struct {
	ID        int    `json:"id"`
	File      string `json:"file"`
	Path      string `json:"-"`
	TK        ToKhai `json:"tk"`
	MaHQ      string `json:"maHQ"`
	TrangThai string `json:"trangThai"`
	Luong     string `json:"luong"`
	PDF       string `json:"pdf"`
	Loai      string `json:"loai"`
	ChiTiet   string `json:"chiTiet"`
	CapNhat   string `json:"capNhat"`
	Lan       int    `json:"lan"`
	Moi       bool   `json:"moi"` // vừa chuyển từ chưa thông quan sang thông quan
	Stamp     string `json:"stamp"`
	NoteOnly  bool   `json:"noteOnly"` // chỉ còn để bỏ qua dòng chờ ghi của bản cũ
	Hidden    bool   `json:"hidden"`
	ChoIn     bool   `json:"choIn"` // đã lấy được mã vạch nhưng chưa in được PDF gốc (trang kết quả được giữ lại)
	SoGoc     string `json:"soGoc"` // số tờ khai trong file khi số hiện hành đã đổi đuôi do sửa/chuyển kiểm
	Nguon     string `json:"nguon"` // nguồn dữ liệu nếu không phải taichinhcong (vd pus.customs.gov.vn)
}

var (
	port      = 37217
	startWarn string
	mu        sync.Mutex
	jobs      []*Job
	nextID    = 1
	queue     = make(chan *Job, 1000)
	histWarn  string
	lastPing  = time.Now()
	gotPing   bool
	doneDir   string
	inDir     string
	histPath  string
)

const version = "2026.12.35"

// Thử tạo và ghi file trong các thư mục làm việc; trả lỗi nếu không ghi được.
func setupDirs(base string) error {
	outDir = filepath.Join(base, outDirName)
	if v := os.Getenv("MAVACH_OUT"); v != "" {
		outDir = v
	}
	inDir = filepath.Join(base, inDirName)
	doneDir = filepath.Join(base, doneDirName)
	histPath = filepath.Join(outDir, histName)
	for _, d := range []string{inDir, doneDir, outDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		t := filepath.Join(d, ".ghi_thu")
		if err := os.WriteFile(t, []byte("x"), 0o644); err != nil {
			return err
		}
		os.Remove(t)
	}
	return nil
}

func rotateLog(p string) {
	if st, err := os.Stat(p); err == nil && st.Size() > 2<<20 {
		os.Remove(p + ".cu")
		os.Rename(p, p+".cu")
	}
}

func serverMain() {
	exe, _ := os.Executable()
	baseDir = filepath.Dir(exe)
	if err := setupDirs(baseDir); err != nil {
		// thư mục công cụ không ghi được (vd để trong Program Files hoặc ổ chỉ đọc): dùng thư mục dự phòng
		alt := filepath.Join(os.Getenv("LOCALAPPDATA"), "LayMaVach")
		if os.Getenv("LOCALAPPDATA") == "" {
			alt = filepath.Join(os.TempDir(), "LayMaVach")
		}
		os.MkdirAll(alt, 0o755)
		old := baseDir
		baseDir = alt
		if err2 := setupDirs(baseDir); err2 != nil {
			startWarn = "Không ghi được file vào thư mục công cụ (" + old + ") cũng như thư mục dự phòng: " + err2.Error() + ". Hãy chép công cụ sang một thư mục bạn có quyền ghi (vd Documents)."
		} else {
			startWarn = "Thư mục " + old + " không ghi được (" + err.Error() + "). Công cụ đang dùng tạm thư mục " + alt + ". Nên chép công cụ sang thư mục bạn có quyền ghi (vd D:\\LayMaVach)."
		}
	}
	// Bản trước lưu ở Downloads\MaVach: chép file lịch sử cũ sang nếu chỗ mới chưa có.
	if home, err := os.UserHomeDir(); err == nil {
		old := filepath.Join(home, "Downloads", "MaVach", histName)
		if _, e := os.Stat(histPath); e != nil {
			if b, e := os.ReadFile(old); e == nil {
				os.WriteFile(histPath, b, 0o644)
			}
		}
	}
	logPath := filepath.Join(baseDir, "nhat_ky.log")
	rotateLog(logPath)
	loadEventsFromLog(logPath)
	if lf, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); lf != nil {
		log.SetOutput(io.MultiWriter(os.Stderr, lf))
	}
	logEv("he", "Khởi động LayMaVach %s tại %s", version, baseDir)

	// Chọn cổng; nếu cổng đã có một bản LayMaVach cùng thư mục thì chỉ mở lại giao diện của nó.
	var ln net.Listener
	var err error
	for p := 37217; p < 37227; p++ {
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			port = p
			break
		}
		if sameInstance(p) {
			log.Println("Đã có một cửa sổ LayMaVach đang chạy trong thư mục này, mở lại giao diện.")
			openUI(fmt.Sprintf("http://127.0.0.1:%d/", p))
			return
		}
	}
	if ln == nil {
		log.Println("Không mở được cổng nào:", err)
		return
	}
	appURL := fmt.Sprintf("http://127.0.0.1:%d/", port)
	jar, _ := cookiejar.New(nil)
	client = &http.Client{Jar: jar, Timeout: envDur("MAVACH_TIMEOUT_MS", 45*time.Second)}
	loadMaHQ()
	loadSettings()
	loadPendingHist()
	histMu.Lock()
	if len(pendingHist) > 0 {
		flushHistory() // ghi ngay các dòng còn dở lần trước; nếu file đang khóa thì giữ lại
	}
	histMu.Unlock()
	loadHistoryJobs()
	addPendingJobs()
	loadHidden()
	markHeld()
	go func() { // tắt công cụ bằng Ctrl+C / tắt máy: ghi nốt lịch sử trước khi thoát
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		histMu.Lock()
		if len(pendingHist) > 0 {
			flushHistory()
			if len(pendingHist) > 0 && pendDirty { // chưa ghi được Excel: giữ bản dự phòng
				persistPendingHist()
			}
			pendDirty = false
		}
		histMu.Unlock()
		killShared()
		os.Exit(0)
	}()
	for i := 0; i < numWorkers(); i++ {
		go worker()
	}
	loadPending()
	go siteWatch()
	go autoRecheckLoop()
	go watchFolder()
	go histFlusher()

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(uiHTML)
	})
	mux.HandleFunc("/logo.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(logoPNG)
	})
	mux.HandleFunc("/api/who", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"app": "LayMaVach", "dir": baseDir, "version": version})
	})
	mux.HandleFunc("/api/state", apiState)
	mux.HandleFunc("/api/upload", apiUpload)
	mux.HandleFunc("/api/open", apiOpen)
	mux.HandleFunc("/api/recheck", apiRecheck)
	mux.HandleFunc("/api/fix", apiFix)
	mux.HandleFunc("/api/settings", apiSettings)
	mux.HandleFunc("/api/sitecheck", apiSiteCheck)
	mux.HandleFunc("/api/seen", apiSeen)
	mux.HandleFunc("/api/clear", apiClear)
	mux.HandleFunc("/api/history", apiHistory)
	mux.HandleFunc("/api/log", apiLog)
	mux.HandleFunc("/api/hide", apiHide)
	mux.HandleFunc("/api/delete", apiDelete)
	mux.HandleFunc("/api/pdf", apiPDF)
	mux.HandleFunc("/api/pustest", apiPusTest)
	mux.HandleFunc("/api/pdftest", apiPdfTest)
	mux.HandleFunc("/api/zip", apiZip)
	mux.HandleFunc("/api/saveto", apiSaveTo)
	mux.HandleFunc("/api/savepin", apiSavePin)
	mux.HandleFunc("/api/reprint", apiReprint)
	mux.HandleFunc("/api/notifytest", apiNotifyTest)
	mux.HandleFunc("/api/bye", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastPing = time.Now().Add(-170 * time.Second) // thoát sau ~10 giây nếu không mở lại
		mu.Unlock()
	})
	go func() {
		if os.Getenv("MAVACH_NOWINDOW") == "" {
			openUI(appURL)
		}
	}()
	go autoExit()
	logEv("he", "Đang chạy tại %s", appURL)
	http.Serve(ln, gzipMW(guard(mux)))
}

// Chỉ nhận yêu cầu từ chính máy này qua 127.0.0.1/localhost.
func guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		okHost := host == fmt.Sprintf("127.0.0.1:%d", port) || host == fmt.Sprintf("localhost:%d", port)
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+host {
			okHost = false
		}
		if !okHost {
			http.Error(w, "forbidden", 403)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			mu.Lock()
			lastPing, gotPing = time.Now(), true
			mu.Unlock()
		}
		h.ServeHTTP(w, r)
	})
}

func autoExit() {
	if os.Getenv("MAVACH_NOWINDOW") != "" {
		return
	}
	for {
		time.Sleep(5 * time.Second)
		st, _ := getSettings()
		autoOn := st.AutoOn
		mu.Lock()
		idle := time.Since(lastPing)
		busy := false
		for _, j := range jobs {
			if j.Loai == "CHO" || j.Loai == "DANG" {
				busy = true
			}
			if (j.Loai == "CHUA_TKTQ" || j.Loai == "LOI_TRANG") && autoOn && !j.Hidden {
				busy = true // còn lô chờ thông quan: chạy nền để tự kiểm tra lại
			}
		}
		g := gotPing
		mu.Unlock()
		if histPending() {
			busy = true
		}
		if g && !busy && idle > 3*time.Minute {
			logEv("he", "Cửa sổ đã đóng và không còn việc chờ, thoát.")
			killShared()
			os.Exit(0)
		}
	}
}

func openUI(u string) {
	if b := findEdge(); b != "" {
		prof := filepath.Join(os.TempDir(), "LayMaVach_ui")
		c := exec.Command(b, "--app="+u, "--window-size=1320,860", "--user-data-dir="+prof, "--no-first-run")
		if c.Start() == nil {
			return
		}
	}
	openPath(u)
}

func findEdge() string {
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LocalAppData"} {
		if b := os.Getenv(env); b != "" {
			for _, p := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
				f := filepath.Join(b, p)
				if _, err := os.Stat(f); err == nil {
					return f
				}
			}
		}
	}
	return ""
}

// ---------- Hàng đợi ----------

func addJobQuiet(path, name string) *Job {
	mu.Lock()
	j := &Job{ID: nextID, File: name, Path: path, Loai: "CHO", CapNhat: time.Now().Format("15:04:05")}
	nextID++
	jobs = append(jobs, j)
	mu.Unlock()
	enqueue(j)
	return j
}

func addJob(path, name string) *Job {
	mu.Lock()
	j := &Job{ID: nextID, File: name, Path: path, Loai: "CHO", CapNhat: time.Now().Format("15:04:05")}
	nextID++
	jobs = append(jobs, j)
	mu.Unlock()
	savePending()
	enqueue(j)
	return j
}

var prevLoai = map[int]string{}

func worker() {
	for j := range queue {
		mu.Lock()
		j.Loai, j.ChiTiet = "DANG", "Đang tra cứu…"
		mu.Unlock()
		mu.Lock()
		wasChua := prevLoai[j.ID] == "CHUA_TKTQ" || (j.TrangThai != "" && !strings.EqualFold(j.TrangThai, "Thông quan"))
		mu.Unlock()
		r := process(*j)
		r.Lan = j.Lan + 1
		if wasChua && r.Loai == "OK" {
			r.Moi = true
			notifyCleared(r.TK.SoTK, r.PDF)
			r.ChiTiet = "VỪA THÔNG QUAN lúc " + time.Now().Format("15:04 02/01") + ", đã tự lấy mã vạch: " + filepath.Base(r.PDF)
			if r.SoGoc != "" && r.SoGoc != r.TK.SoTK {
				r.ChiTiet += ". Số tờ khai đã đổi đuôi: " + r.SoGoc + " → " + r.TK.SoTK + " (đã sửa/chuyển kiểm)"
			}
		}
		mu.Lock()
		prevLoai[j.ID] = r.Loai
		mu.Unlock()
		r.CapNhat = time.Now().Format("15:04:05")
		r.Stamp = time.Now().Format("02/01/2006 15:04")
		mu.Lock()
		*j = r
		// gộp lô trùng số tờ khai: giữ dòng mới nhất
		if r.TK.SoTK != "" {
			// nếu lần này lỗi mà đã có dòng lấy được mã vạch thì giữ dòng đó, bỏ dòng lỗi
			hasOK := false
			for _, o := range jobs {
				if o != j && o.TK.SoTK == r.TK.SoTK && o.Loai == "OK" {
					hasOK = true
				}
			}
			keep := jobs[:0]
			for _, o := range jobs {
				same := o != j && o.TK.SoTK == r.TK.SoTK && o.Loai != "CHO" && o.Loai != "DANG"
				if (r.Loai == "LOI" || r.Loai == "LOI_TRANG") && hasOK {
					if o == j {
						continue
					}
				} else if same {
					continue
				}
				keep = append(keep, o)
			}
			jobs = keep
		}
		mu.Unlock()
		kind := map[string]string{"OK": "ok", "CHUA_TKTQ": "chua", "DA_QUA": "qua", "LOI": "loi", "LOI_TRANG": "trang"}[r.Loai]
		if kind == "" {
			kind = "he"
		}
		if r.Moi {
			kind = "ok"
		}
		logEv(kind, "%s (%s): %s", nz(r.TK.SoTK), r.File, r.ChiTiet)
		trackDone()
		saveHistory(r)
		savePending()
	}
}

func processBase(j Job) Job {
	r := j
	r.PDF, r.TrangThai, r.Luong, r.Nguon = "", "", "", ""
	if r.TK.SoTK == "" || r.TK.MST == "" { // chưa đọc Excel
		keep := j.TK.SoTK
		tk, err := docToKhai(j.Path)
		tk.File = j.File
		if j.SoGoc != "" && keep != "" && tk.SoTK == j.SoGoc {
			tk.SoTK = keep // đọc lại file nhưng giữ số hiện hành đã dò được, khỏi dò lại từ đuôi cũ
		}
		r.TK = tk
		if err != nil {
			r.Loai, r.ChiTiet = "LOI", "Không đọc được file tờ khai: "+friendlyReadErr(err)
			return r
		}
	}
	tk := r.TK
	plan := maHQPlan(tk)
	if j.MaHQ != "" {
		found := false
		for _, c := range plan {
			found = found || c.Code == j.MaHQ
		}
		if !found {
			plan = append([]hqCand{{j.MaHQ, "mã bạn nhập tay hoặc đã dùng trước đó", true}}, plan...)
		}
	}
	var cands []string
	srcOf := map[string]hqCand{}
	for _, c := range plan {
		cands = append(cands, c.Code)
		srcOf[c.Code] = c
	}
	if len(cands) == 0 {
		r.Loai, r.ChiTiet = "LOI", fmt.Sprintf("Không tìm được mã hải quan cho %q (tên chưa có trong bảng, tờ khai không có địa điểm lưu kho để đoán). Gõ mã HQ (vd 28NJ) vào ô \"Mã HQ\" trên dòng này rồi bấm Tra lại, app sẽ nhớ cho lần sau.", tk.TenHQ)
		return r
	}
	// trang đang sập thì không dồn hàng trăm lô vào chờ timeout: kiểm tra lại trang rồi báo lỗi trang ngay
	if st := getSite(); !st.OK && st.Kind == "mang" {
		siteMu.Lock()
		stale := time.Since(siteLastTry) > 30*time.Second
		siteMu.Unlock()
		if stale {
			checkSite()
		}
		if st = getSite(); !st.OK && st.Kind == "mang" {
			r.Loai, r.ChiTiet = "LOI_TRANG", "Lỗi do trang taichinhcong.com, không phải do tờ khai: "+st.Msg+" Công cụ sẽ tự tra lại khi trang hoạt động."
			if res, ok, note := pusBackup(r, tk, cands, srcOf); ok {
				return res
			} else {
				r.ChiTiet += note
			}
			return r
		}
	}
	res, notFound := lookupHQ(r, j, tk, cands, srcOf)
	if !notFound {
		return res
	}
	// Tờ khai "không tồn tại" với mọi mã HQ: có thể do mã số thuế. Thử các dạng MST khác (10 số, 13 số, MST khác trong file).
	tried := []string{tk.MST}
	for _, v := range mstVariants(tk) {
		tk2 := tk
		tk2.MST = v
		tried = append(tried, v)
		res2, nf2 := lookupHQ(r, j, tk2, cands, srcOf)
		if !nf2 {
			res2.TK.MST = v
			if res2.Loai != "LOI" {
				res2.ChiTiet += " [MST đã dùng: " + v + " — MST đọc từ file (" + tk.MST + ") không được trang chấp nhận]"
			}
			return res2
		}
	}
	// Mọi mã HQ trong kế hoạch và mọi dạng MST đều "không tồn tại": thử thêm các mã HQ cùng vùng/tỉnh (tối đa 10) với MST gốc
	if more := widerHQ(tk, cands, 10); len(more) > 0 {
		sm := map[string]hqCand{}
		for _, c := range more {
			sm[c] = hqCand{c, "thử rộng: mã cùng vùng/tỉnh với mã đã thử", false}
		}
		res3, nf3 := lookupHQ(r, j, tk, more, sm)
		if !nf3 {
			if res3.Loai != "LOI" && res3.MaHQ != "" {
				res3.ChiTiet += " [Mã HQ " + res3.MaHQ + " tìm ra bằng cách thử các mã cùng vùng, tên chi cục trên tờ khai: " + tk.TenHQ + "]"
				rememberHQ(tk.TenHQ, res3.MaHQ)
			}
			return res3
		}
		res.ChiTiet += " Đã thử thêm " + fmt.Sprint(len(more)) + " mã HQ cùng vùng: " + strings.Join(more, ", ") + "."
	}
	res.ChiTiet += " MST đã thử: " + strings.Join(tried, ", ") + " (" + mstWhy(tk) + ")."
	return res
}

// Tra cứu lần lượt các mã HQ với một MST. Trả về true nếu mọi mã đều báo "không tồn tại" (sai mã HQ hoặc sai MST).
func lookupHQ(r Job, j Job, tk ToKhai, cands []string, srcOf map[string]hqCand) (Job, bool) {
	var lastMsg string
	allNF := len(cands) > 0
	for _, hq := range cands {
		page, msg, err := traCuu(tk, hq)
		if se, ok := err.(*SiteError); ok {
			siteDown(se)
			r.Loai, r.ChiTiet = "LOI_TRANG", "Lỗi do trang taichinhcong.com, không phải do tờ khai: "+se.Msg+" Công cụ sẽ tự tra lại khi trang hoạt động."
			if res, ok, note := pusBackup(r, tk, cands, srcOf); ok {
				return res, false
			} else {
				r.ChiTiet += note
			}
			return r, false
		}
		if err != nil {
			lastMsg = err.Error()
			allNF = false
			continue
		}
		siteOK()
		if page == "" {
			if !strings.Contains(msg, "không tồn tại") {
				allNF = false
			}
			// "không tồn tại" = sai mã HQ, thử mã tiếp; thông báo khác = đúng tờ khai, giữ lại để báo
			if !strings.Contains(msg, "không tồn tại") || lastMsg == "" || strings.Contains(lastMsg, "không tồn tại") {
				if !strings.Contains(msg, "không tồn tại") {
					r.MaHQ = hq
				}
				if !(strings.Contains(msg, "không tồn tại") && lastMsg != "" && !strings.Contains(lastMsg, "không tồn tại")) {
					lastMsg = msg
				}
			}
			if strings.Contains(msg, "đã được HQ giám sát xác nhận") || strings.Contains(msg, "không có danh sách container chờ") {
				r.Loai = "DA_QUA"
				r.ChiTiet = "Hàng đã được hải quan giám sát xác nhận qua khu vực giám sát (mã HQ " + hq + "), trang không còn mã vạch để lấy." + hqSrcNote(srcOf[hq], hq)
				if p := filepath.Join(outDir, tk.SoTK+".pdf"); fileExists(p) {
					r.PDF = p
					r.ChiTiet += " Bản mã vạch đã lấy trước đó vẫn còn."
				}
				return r, false
			}
			continue
		}
		r.MaHQ = hq
		hqNote := hqSrcNote(srcOf[hq], hq)
		if srcOf[hq].Src != "đã tra thành công lần trước" {
			rememberHQ(tk.TenHQ, hq)
		}
		txt := text(page)
		r.TrangThai = field(txt, `Trạng thái tờ khai:\s*(.*?)\s+\d\.`)
		r.Luong = field(txt, `Luồng:\s*(\S+)`)
		if r.TK.TenDN == "" {
			r.TK.TenDN = field(txt, `Đơn vị XNK:\s*(.*?)\s+3\.`)
		}
		if chuaChuanNiemPhong(page) { // luồng Xanh nhưng trang chưa chuyển sang "Tờ khai không phải niêm phong": đợi, chưa lưu PDF
			r.Loai = "CHUA_TKTQ"
			r.ChiTiet = "Đang chờ trang chuyển sang \"Tờ khai không phải niêm phong\" (hiện trang còn ghi \"Tờ khai chưa được kiểm tra điều kiện niêm phong\"). Chưa lưu PDF, công cụ tự kiểm tra lại định kỳ và chỉ lưu khi trang đã chuẩn." + hqNote
			logEv("chua", "%s: luồng Xanh, trang còn ghi \"chưa được kiểm tra điều kiện niêm phong\", chờ chuyển sang \"không phải niêm phong\"", tk.SoTK)
			return r, false
		}
		pdf, kieu, err := luuPDFKieu(page, tk.SoTK)
		if se, ok := err.(*SiteError); ok {
			siteDown(se)
			r.Loai, r.ChiTiet = "LOI_TRANG", "Lỗi do trang taichinhcong.com: "+se.Msg
			return r, false
		}
		if pe, ok := err.(*PrintErr); ok {
			r.Loai, r.ChoIn = "LOI", true
			r.ChiTiet = pe.Msg + " — trang kết quả đã được giữ, bấm \"In lại PDF gốc\" để thử lại (app cũng tự thử lại)."
			setWarn("Chưa in được PDF gốc (cần Edge hoặc Chrome). Bấm \"Thử in PDF gốc\" để xem lý do.")
			return r, false
		}
		if err != nil {
			r.Loai, r.ChiTiet = "LOI", "Có mã vạch nhưng không lưu được PDF: "+err.Error()
			setWarn("Không lưu được PDF vào thư mục " + outDir + " (ổ đĩa đầy hoặc không có quyền ghi). Hãy giải phóng ổ đĩa rồi bấm \"Kiểm tra lại\" các lô lỗi.")
			return r, false
		}
		if strings.HasPrefix(histWarn, "Không lưu được PDF") {
			setWarn("")
		}
		r.PDF = pdf
		if !strings.EqualFold(strings.TrimSpace(r.TrangThai), "Thông quan") {
			r.Loai = "CHUA_TKTQ"
			r.ChiTiet = "Chưa thông quan (trạng thái: " + nz(r.TrangThai) + "). Đã lưu bản kê hiện tại (" + kieu + ")." + hqNote
		} else {
			r.Loai, r.ChiTiet = "OK", "Đã lưu "+filepath.Base(pdf)+" ("+kieu+")"+hqNote
		}
		return r, false
	}
	r.Loai = "LOI"
	if !tk.LaTKTQ {
		r.Loai = "CHUA_TKTQ"
	}
	r.ChiTiet = fmt.Sprintf("Không lấy được mã vạch (đã thử mã HQ %s). %s", strings.Join(cands, ", "), lastMsg)
	if lastMsg == "" || strings.Contains(lastMsg, "không tồn tại") {
		r.ChiTiet += " Nếu tên chi cục trên tờ khai (" + tk.TenHQ + ") chưa có mã đúng, gõ mã vào ô \"Mã HQ\" rồi Tra lại."
	}
	if r.MaHQ == "" {
		r.MaHQ = j.MaHQ
	}
	return r, allNF
}

func watchFolder() {
	for {
		scanInDir()
		time.Sleep(4 * time.Second)
	}
}

func sleep2() { time.Sleep(2 * time.Second) }

var (
	recvMu   sync.Mutex
	recvID   int
	lastRecv *intakeResult
	lastSent int
)

func setLastRecv(r intakeResult, sent int) int {
	recvMu.Lock()
	defer recvMu.Unlock()
	recvID++
	lastRecv, lastSent = &r, sent
	return recvID
}

func uniquePath(p string) string {
	if _, err := os.Stat(p); err != nil {
		return p
	}
	ext := filepath.Ext(p)
	return strings.TrimSuffix(p, ext) + time.Now().Format("_150405.000") + ext
}

// ---------- API ----------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func apiState(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	list := make([]Job, 0, len(jobs))
	for i := len(jobs) - 1; i >= 0; i-- {
		list = append(list, *jobs[i])
	}
	warn := strings.TrimSpace(startWarn + " " + histWarn)
	mu.Unlock() // không giữ khóa khi mã hóa JSON và gửi đi
	s, n := getSettings()
	writeJSONSame(w, r, map[string]any{"jobs": list, "outDir": outDir, "inDir": inDir, "histPath": histPath, "warn": warn,
		"recv": recvJSON(), "progress": progJSON(), "version": version, "site": getSite(), "autoOn": s.AutoOn, "minutes": s.Minutes, "notify": s.Notify, "sound": s.Sound, "pus": s.Pus, "next": n.Format("15:04"),
		"pdf": s.PdfKieu, "saveRecent": s.SaveRecent, "savePinned": s.SavePinned, "saveKinds": s.SaveKinds})
}

type skipInfo struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Nhận mọi file gửi lên, báo rõ file nào xử lý, file nào bỏ qua và lý do (không bỏ im lặng).
func apiUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if err := r.ParseMultipartForm(256 << 20); err != nil {
		http.Error(w, "Không nhận được file: "+err.Error(), 400)
		return
	}
	var items []inItem
	var pre []skipInfo
	for _, fh := range r.MultipartForm.File["files"] {
		name := fh.Filename
		if rel := r.MultipartForm.Value["paths"]; len(rel) > 0 {
			_ = rel
		}
		src, err := fh.Open()
		if err != nil {
			pre = append(pre, skipInfo{name, "không mở được file: " + err.Error()})
			continue
		}
		b, err := io.ReadAll(src)
		src.Close()
		if err != nil {
			pre = append(pre, skipInfo{name, "lỗi khi đọc file: " + err.Error()})
			continue
		}
		items = append(items, inItem{Name: name, Data: b})
	}
	res := intake(items)
	res.Received = len(items) + len(pre)
	res.Skipped = append(append([]skipInfo{}, pre...), res.Skipped...)
	id := setLastRecv(res, res.Received)
	writeJSON(w, map[string]any{"id": id, "received": res.Received, "added": res.Added, "names": res.Names,
		"updated": res.Updated, "skipped": res.Skipped, "zips": res.Zips})
}

func apiOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	what := r.URL.Query().Get("what")
	var err error
	switch what {
	case "out":
		err = openPath(outDir)
	case "hist":
		if _, e := os.Stat(histPath); e != nil {
			err = fmt.Errorf("chưa có file lịch sử")
		} else {
			err = openPath(histPath)
		}
	case "in":
		err = openPath(inDir)
	case "savedir":
		setMu.Lock()
		d := settings.SaveDir
		if d == "" {
			d = fixedSaveDir(settings)
		}
		setMu.Unlock()
		if d == "" {
			err = fmt.Errorf("chưa lưu PDF vào thư mục nào")
		} else {
			err = openPath(d)
		}
	case "pus":
		err = openPath("https://pus1.customs.gov.vn/BarcodeContainer/BarcodeContainer.aspx")
	case "pdf", "folder":
		id, _ := strconv.Atoi(r.URL.Query().Get("id"))
		p := r.URL.Query().Get("so")
		pdf := ""
		mu.Lock()
		for _, j := range jobs {
			if j.ID == id {
				pdf = j.PDF
			}
		}
		mu.Unlock()
		if pdf == "" && p != "" { // từ trang lịch sử: chỉ mở file trong thư mục mã vạch
			cand := filepath.Join(outDir, filepath.Base(p)+".pdf")
			if _, e := os.Stat(cand); e == nil {
				pdf = cand
			}
		}
		if pdf == "" {
			err = fmt.Errorf("không có file PDF")
		} else if what == "pdf" {
			err = openPath(pdf)
		} else {
			err = showInFolder(pdf)
		}
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func apiRecheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	idStr := r.URL.Query().Get("id")
	var todo []*Job
	mu.Lock()
	for _, j := range jobs {
		if idStr != "" {
			if strconv.Itoa(j.ID) == idStr && j.Loai != "CHO" && j.Loai != "DANG" {
				todo = append(todo, j)
			}
		} else if j.Loai == "CHUA_TKTQ" {
			todo = append(todo, j)
		}
	}
	for _, j := range todo {
		j.Loai, j.ChiTiet = "CHO", "Chờ kiểm tra lại…"
		// còn file Excel gốc: đọc lại từ đầu (bỏ các giá trị nhập tay có thể bị sai)
		if _, err := os.Stat(j.Path); j.Path != "" && err == nil {
			keepSo := ""
			if j.SoGoc != "" {
				keepSo = j.TK.SoTK
			}
			j.TK = ToKhai{SoTK: keepSo}
			j.MaHQ = ""
		}
	}
	mu.Unlock()
	for _, j := range todo {
		enqueue(j)
	}
	writeJSON(w, map[string]int{"queued": len(todo)})
}

func apiClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	mu.Lock()
	var keep []*Job
	for _, j := range jobs {
		if j.Loai != "OK" {
			keep = append(keep, j)
		}
	}
	jobs = keep
	mu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

// ---------- Lịch sử Excel: một file, mỗi ngày một sheet "dd-mm-yyyy" ----------

var histCols = []string{"STT", "Số tờ khai", "Ngày TK", "Doanh nghiệp", "MST", "Loại hình", "Mã HQ", "Số kiện", "Trọng lượng",
	"Trạng thái TK", "Luồng", "Kết quả", "Ghi chú", "File PDF", "Cập nhật lúc", "File Excel gốc", "Tên HQ"}

var histMu sync.Mutex
var pendingHist []Job

func loaiText(l string) string {
	switch l {
	case "OK":
		return "Đã lấy mã vạch"
	case "CHUA_TKTQ":
		return "Chưa có TKTQ"
	case "DA_QUA":
		return "Đã qua KVGS"
	case "LOI_TRANG":
		return "Lỗi trang web"
	case "LOI":
		return "Lỗi"
	}
	return l
}

func loaiFromText(s string) string {
	switch s {
	case "Đã lấy mã vạch":
		return "OK"
	case "Chưa có TKTQ":
		return "CHUA_TKTQ"
	case "Đã qua KVGS":
		return "DA_QUA"
	case "Lỗi trang web":
		return "LOI_TRANG"
	}
	return "LOI"
}

func pendHistPath() string { return filepath.Join(baseDir, "lich_su_cho_ghi.json") }

func persistPendingHist() {
	if len(pendingHist) == 0 {
		os.Remove(pendHistPath())
		return
	}
	b, _ := json.Marshal(pendingHist)
	os.WriteFile(pendHistPath()+".tmp", b, 0o644)
	os.Rename(pendHistPath()+".tmp", pendHistPath())
}

// Các dòng lịch sử chưa kịp ghi lần chạy trước (vd file đang mở bằng Excel lúc tắt công cụ).
func loadPendingHist() {
	b, err := os.ReadFile(pendHistPath())
	if err != nil {
		return
	}
	histMu.Lock()
	defer histMu.Unlock()
	var list []Job
	if json.Unmarshal(b, &list) == nil {
		pendingHist = append(list, pendingHist...)
		logEv("he", "Khôi phục %d dòng lịch sử chưa ghi từ lần chạy trước", len(list))
	}
}

func saveHistory(j Job) {
	histMu.Lock()
	defer histMu.Unlock()
	pendingHist = append(pendingHist, j)
	pendDirty = true // file dự phòng được ghi bởi histFlusher (tối đa 2 giây/lần), không ghi mỗi lô
}

var pendDirty bool

// Ghi lịch sử theo lô mỗi 2 giây (một lần mở/lưu file cho cả loạt, nhanh khi xử lý hàng trăm lô).
func histFlusher() {
	for {
		time.Sleep(2 * time.Second)
		histMu.Lock()
		if len(pendingHist) > 0 {
			flushHistory()
		}
		histMu.Unlock()
	}
}

func histPending() bool {
	histMu.Lock()
	defer histMu.Unlock()
	return len(pendingHist) > 0
}

const histLockMsg = "Không ghi được file lịch sử LichSu_MaVach.xlsx (đang mở bằng Excel?). Hãy đóng file đó; các dòng đang được giữ lại và sẽ tự ghi ngay khi file mở khóa."

func flushHistory() {
	exists := false
	if _, e := os.Stat(histPath); e == nil {
		exists = true
		// file đang bị Excel giữ (Windows chặn ghi) thì không đụng vào, giữ lại để ghi sau
		fh, err := os.OpenFile(histPath, os.O_RDWR, 0)
		if err != nil {
			setWarn(histLockMsg)
			return
		}
		fh.Close()
	}
	var f *excelize.File
	if exists {
		var err error
		f, err = excelize.OpenFile(histPath)
		if err != nil { // file hỏng: cất sang một bên, tạo file mới để không mất các lô mới
			bad := strings.TrimSuffix(histPath, ".xlsx") + ".hong_" + time.Now().Format("20060102_150405") + ".xlsx"
			if os.Rename(histPath, bad) != nil {
				setWarn("File lịch sử bị hỏng và không chuyển đi được: " + err.Error())
				return
			}
			logEv("loi", "File lịch sử hỏng, đã chuyển thành %s", bad)
			f = excelize.NewFile()
			setWarn("File lịch sử cũ bị hỏng, đã cất thành " + filepath.Base(bad) + " và tạo file mới.")
		}
	} else {
		f = excelize.NewFile()
	}
	defer f.Close()
	idx := buildHistIndex(f)
	for _, j := range pendingHist {
		writeHistRow(f, j, idx)
	}
	if i, err := f.GetSheetIndex("Sheet1"); err == nil && i >= 0 && len(f.GetSheetList()) > 1 {
		f.DeleteSheet("Sheet1")
	}
	tmp := strings.TrimSuffix(histPath, ".xlsx") + ".tam.xlsx"
	if err := f.SaveAs(tmp); err != nil {
		os.Remove(tmp)
		setWarn("Chưa ghi được lịch sử: " + err.Error())
		return
	}
	if err := os.Rename(tmp, histPath); err != nil { // Windows: Excel đang giữ file
		os.Remove(tmp)
		setWarn(histLockMsg)
		return
	}
	pendingHist = nil
	persistPendingHist()
	if w := strings.TrimSpace(histWarn); strings.HasPrefix(w, "Không ghi được file lịch sử") || strings.HasPrefix(w, "Chưa ghi được lịch sử") {
		setWarn("")
	}
}

func setWarn(s string) {
	mu.Lock()
	histWarn = s
	mu.Unlock()
}

func sheetStyle(f *excelize.File) (head, ok, chua, loi int) {
	head, _ = f.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true, Color: "FFFFFF"}, Fill: excelize.Fill{Type: "pattern", Color: []string{"1F4E9C"}, Pattern: 1},
		Alignment: &excelize.Alignment{Horizontal: "center", Vertical: "center", WrapText: true}})
	ok, _ = f.NewStyle(&excelize.Style{Fill: excelize.Fill{Type: "pattern", Color: []string{"DCFCE7"}, Pattern: 1}, Font: &excelize.Font{Color: "166534", Bold: true}})
	chua, _ = f.NewStyle(&excelize.Style{Fill: excelize.Fill{Type: "pattern", Color: []string{"FEF3C7"}, Pattern: 1}, Font: &excelize.Font{Color: "92400E", Bold: true}})
	loi, _ = f.NewStyle(&excelize.Style{Fill: excelize.Fill{Type: "pattern", Color: []string{"FEE2E2"}, Pattern: 1}, Font: &excelize.Font{Color: "991B1B", Bold: true}})
	return
}

type histLoc struct {
	sheet string
	row   int
	ok    bool
}

type histIdx struct {
	by   map[string]histLoc
	next map[string]int // sheet -> dòng trống kế tiếp
}

func buildHistIndex(f *excelize.File) *histIdx {
	h := &histIdx{by: map[string]histLoc{}, next: map[string]int{}}
	for _, sh := range f.GetSheetList() {
		rows, _ := f.GetRows(sh)
		h.next[sh] = len(rows) + 1
		if h.next[sh] < 2 {
			h.next[sh] = 2
		}
		for i, r := range rows {
			if i > 0 && len(r) > 1 && r[1] != "" {
				h.by[r[1]] = histLoc{sh, i + 1, len(r) > 11 && (r[11] == "Đã lấy mã vạch" || r[11] == "Đã qua KVGS")}
			}
		}
	}
	return h
}

func writeHistRow(f *excelize.File, j Job, h *histIdx) {
	head, sOK, sChua, sLoi := sheetStyle(f)
	loc, found := h.by[j.TK.SoTK]
	if j.TK.SoTK == "" {
		found = false
	}
	if j.NoteOnly { // dòng chờ ghi của bản cũ (ghi chú riêng đã bỏ)
		return
	}
	// không ghi đè một dòng đã lấy được mã vạch bằng một lần lỗi
	if found && loc.ok && (j.Loai == "LOI" || j.Loai == "LOI_TRANG") {
		return
	}
	sheet, row := loc.sheet, loc.row
	if !found {
		sheet = time.Now().Format("02-01-2006")
		if idx, _ := f.GetSheetIndex(sheet); idx < 0 {
			f.NewSheet(sheet)
			for c, hd := range histCols {
				cell, _ := excelize.CoordinatesToCellName(c+1, 1)
				f.SetCellValue(sheet, cell, hd)
			}
			f.SetCellStyle(sheet, "A1", "Q1", head)
			f.SetRowHeight(sheet, 1, 30)
			widths := []float64{5, 15, 11, 34, 13, 10, 8, 11, 13, 13, 8, 16, 50, 40, 17, 36, 12}
			for c, wd := range widths {
				col, _ := excelize.ColumnNumberToName(c + 1)
				f.SetColWidth(sheet, col, col, wd)
			}
			f.SetPanes(sheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
			// sheet mới nhất đứng đầu
			if i2, _ := f.GetSheetIndex(sheet); i2 > 0 {
				f.MoveSheet(sheet, f.GetSheetList()[0])
			}
			f.SetActiveSheet(0)
			h.next[sheet] = 2
		}
		row = h.next[sheet]
		h.next[sheet] = row + 1
	}
	stamp := j.Stamp
	if stamp == "" {
		stamp = time.Now().Format("02/01/2006 15:04")
	}
	vals := []any{row - 1, j.TK.SoTK, j.TK.NgayDK, j.TK.TenDN, j.TK.MST, j.TK.LoaiHinh, j.MaHQ, j.TK.SoKien, j.TK.TrongLuong,
		j.TrangThai, j.Luong, loaiText(j.Loai), j.ChiTiet, j.PDF, stamp, j.File, j.TK.TenHQ}
	cell, _ := excelize.CoordinatesToCellName(1, row)
	f.SetSheetRow(sheet, cell, &vals)
	st := sLoi
	if j.Loai == "OK" || j.Loai == "DA_QUA" {
		st = sOK
	} else if j.Loai == "CHUA_TKTQ" {
		st = sChua
	}
	c, _ := excelize.CoordinatesToCellName(12, row)
	f.SetCellStyle(sheet, c, c, st)
	h.by[j.TK.SoTK] = histLoc{sheet, row, j.Loai == "OK" || j.Loai == "DA_QUA"}
}

func readHistSheet(f *excelize.File, sh string) []map[string]string {
	rows, _ := f.GetRows(sh)
	var out []map[string]string
	for i, r := range rows {
		if i == 0 {
			continue
		}
		m := map[string]string{}
		for c, h := range histCols {
			if c < len(r) {
				m[h] = r[c]
			}
		}
		if m["Số tờ khai"] != "" {
			out = append(out, m)
		}
	}
	return out
}

func dayKey(s string) string { // "dd-mm-yyyy" -> "yyyymmdd"
	p := strings.Split(s, "-")
	if len(p) == 3 {
		return p[2] + p[1] + p[0]
	}
	return s
}

// Khi mở lại: nạp lô của hôm nay và mọi lô "Chưa có TKTQ" từ lịch sử để theo dõi/kiểm tra lại.
func loadHistoryJobs() {
	f, err := excelize.OpenFile(histPath)
	if err != nil {
		return
	}
	defer f.Close()
	today := time.Now().Format("02-01-2006")
	tombs := loadTombs()
	for _, sh := range f.GetSheetList() {
		for _, m := range readHistSheet(f, sh) {
			if tombSkips(tombs, m["Số tờ khai"], m["Cập nhật lúc"]) {
				continue
			}
			loai := loaiFromText(m["Kết quả"])
			if sh != today && loai != "CHUA_TKTQ" {
				continue
			}
			tk := ToKhai{File: m["File Excel gốc"], SoTK: m["Số tờ khai"], MST: m["MST"], TenDN: m["Doanh nghiệp"], NgayDK: m["Ngày TK"],
				LoaiHinh: m["Loại hình"], SoKien: m["Số kiện"], TrongLuong: m["Trọng lượng"], TenHQ: m["Tên HQ"], LaTKTQ: true}
			if p := strings.Split(strings.Fields(tk.NgayDK + " x")[0], "/"); len(p) == 3 {
				tk.NgayISO = p[2] + "-" + p[1] + "-" + p[0]
			}
			// trùng số tờ khai: bỏ dòng cũ, giữ dòng sau
			keep := jobs[:0]
			for _, o := range jobs {
				if o.TK.SoTK != tk.SoTK {
					keep = append(keep, o)
				}
			}
			jobs = keep
			j := &Job{ID: nextID, File: tk.File, TK: tk, MaHQ: m["Mã HQ"], TrangThai: m["Trạng thái TK"], Luong: m["Luồng"],
				PDF: m["File PDF"], Loai: loai, ChiTiet: m["Ghi chú"], CapNhat: m["Cập nhật lúc"], Lan: 1, Stamp: m["Cập nhật lúc"]}
			prevLoai[j.ID] = loai
			nextID++
			jobs = append(jobs, j)
		}
	}
}

// Nhập tay mã số thuế / mã hải quan cho một lô rồi tra lại.
func apiFix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	id, _ := strconv.Atoi(r.URL.Query().Get("id"))
	mst := strings.TrimSpace(r.URL.Query().Get("mst"))
	hq := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("hq")))
	if mst != "" {
		m, _ := timMST([][]string{{"Mã", mst}})
		if m == "" {
			http.Error(w, "Mã số thuế phải có 10 hoặc 13 số", 400)
			return
		}
		mst = m
	}
	var soTK string
	mu.Lock()
	for _, j := range jobs {
		if j.ID == id {
			soTK = j.TK.SoTK
		}
	}
	mu.Unlock()
	if mst != "" && strings.Contains(mst, soTK) && soTK != "" {
		http.Error(w, "Bạn đang nhập số tờ khai vào ô mã số thuế. Mã số thuế có 10 hoặc 13 số, ví dụ 0102795154", 400)
		return
	}
	if hq != "" && !regexp.MustCompile(`^[0-9]{2}[A-Z0-9]{2}$`).MatchString(hq) {
		http.Error(w, "Mã hải quan có 4 ký tự, ví dụ 28NJ", 400)
		return
	}
	var job *Job
	mu.Lock()
	for _, j := range jobs {
		if j.ID == id && j.Loai != "CHO" && j.Loai != "DANG" {
			job = j
		}
	}
	if job != nil {
		if mst != "" {
			job.TK.MST = mst
		}
		if hq != "" {
			job.MaHQ = hq
		}
		job.Loai, job.ChiTiet = "CHO", "Chờ tra lại…"
	}
	mu.Unlock()
	if job == nil {
		http.Error(w, "Không tìm thấy lô", 404)
		return
	}
	enqueue(job)
	writeJSON(w, map[string]bool{"ok": true})
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func recvJSON() any {
	recvMu.Lock()
	defer recvMu.Unlock()
	if lastRecv == nil {
		return nil
	}
	r := lastRecv
	return map[string]any{"id": recvID, "received": r.Received, "sent": lastSent, "added": r.Added, "updated": r.Updated, "skipped": r.Skipped, "zips": r.Zips}
}

// Cổng p có đang là một bản LayMaVach chạy trong cùng thư mục không?
func sameInstance(p int) bool {
	c := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/who", p))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var w map[string]string
	if json.NewDecoder(resp.Body).Decode(&w) != nil {
		return false
	}
	return w["app"] == "LayMaVach" && strings.EqualFold(filepath.Clean(w["dir"]), filepath.Clean(baseDir))
}

// ---------- Hàng đợi bền: tắt công cụ giữa chừng thì lần mở sau xử lý tiếp ----------

type pendItem struct{ Path, File string }

var pendMu sync.Mutex

func savePending() {
	pendMu.Lock()
	defer pendMu.Unlock()
	var list []pendItem
	mu.Lock()
	for _, j := range jobs {
		if j.Path != "" && (j.Loai == "CHO" || j.Loai == "DANG") {
			list = append(list, pendItem{j.Path, j.File})
		}
	}
	mu.Unlock()
	p := filepath.Join(baseDir, "HANG_DOI.json")
	if len(list) == 0 {
		os.Remove(p)
		return
	}
	b, _ := json.Marshal(list)
	os.WriteFile(p+".tmp", b, 0o644)
	os.Rename(p+".tmp", p)
}

func loadPending() {
	b, err := os.ReadFile(filepath.Join(baseDir, "HANG_DOI.json"))
	if err != nil {
		return
	}
	var list []pendItem
	if json.Unmarshal(b, &list) != nil {
		return
	}
	n := 0
	for _, it := range list {
		if _, err := os.Stat(it.Path); err == nil {
			addJob(it.Path, it.File)
			n++
		}
	}
	if n > 0 {
		logEv("he", "Khôi phục %d lô đang chờ từ lần chạy trước", n)
	}
}

// Diễn giải lỗi đọc file bằng tiếng Việt dễ hiểu.
func friendlyReadErr(err error) string {
	m := err.Error()
	l := strings.ToLower(m)
	switch {
	case strings.Contains(l, "password") || strings.Contains(l, "encrypt"):
		return "file Excel có đặt mật khẩu — hãy bỏ mật khẩu rồi thả lại"
	case strings.Contains(l, "not a valid zip") || strings.Contains(l, "not an excel") || strings.Contains(l, "eof") || strings.Contains(l, "zip:") || strings.Contains(l, "ole"):
		return "file bị hỏng, rỗng hoặc không phải Excel thật — thử mở bằng Excel rồi lưu lại (" + m + ")"
	case strings.Contains(l, "no such file") || strings.Contains(l, "cannot find") || strings.Contains(l, "used by another process"):
		return "không mở được file (đang bị chương trình khác dùng hoặc đã bị xóa) (" + m + ")"
	}
	return m
}

// Dòng lịch sử chưa ghi được vào Excel (file đang khóa) vẫn phải hiện trong bảng.
func addPendingJobs() {
	histMu.Lock()
	list := append([]Job(nil), pendingHist...)
	histMu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	for _, p := range list {
		if p.NoteOnly {
			continue
		}
		keep := jobs[:0]
		for _, o := range jobs {
			if o.TK.SoTK != p.TK.SoTK || p.TK.SoTK == "" {
				keep = append(keep, o)
			}
		}
		jobs = keep
		q := p
		q.ID = nextID
		nextID++
		q.Path = ""
		prevLoai[q.ID] = q.Loai
		jobs = append(jobs, &q)
	}
}

// Ghi chú nguồn mã HQ; chỉ nhắc rõ khi độ chắc chắn không cao.
func hqSrcNote(c hqCand, hq string) string {
	if c.Src == "" || c.Sure {
		return ""
	}
	return " [Mã HQ " + hq + ": " + c.Src + "]"
}

// Nguồn dự phòng: pus.customs.gov.vn khi taichinhcong lỗi. Chưa kiểm chứng trên trang thật.
// Trả về (kết quả, true) nếu pus đã trả lời chắc chắn; ngược lại trả ghi chú để nối vào thông báo lỗi.
func pusBackup(r Job, tk ToKhai, cands []string, srcOf map[string]hqCand) (Job, bool, string) {
	if !pusEnabled() {
		return r, false, ""
	}
	tag := " [Nguồn: " + pusName + " (dự phòng vì taichinhcong lỗi)]"
	var lastMsg string
	notFound := 0
	for _, hq := range cands {
		res, err := pusLookup(tk, hq)
		if err != nil {
			switch {
			case errors.Is(err, errPusCaptcha):
				return r, false, " Trang dự phòng pus có captcha nên không dùng được."
			case errors.Is(err, errPusUnrec):
				return r, false, " Chưa đọc được trang dự phòng pus (đã lưu HTML vào thư mục nhat_ky_trang, gửi kèm nhat_ky.log để chỉnh)."
			}
			return r, false, " Trang dự phòng pus cũng không truy cập được."
		}
		if res.Doc == nil {
			switch {
			case res.AlreadyQ:
				r.Loai, r.Nguon, r.MaHQ = "DA_QUA", pusName, hq
				r.ChiTiet = "Hàng đã được hải quan giám sát xác nhận qua khu vực giám sát (mã HQ " + hq + "), trang không còn mã vạch để lấy." + tag
				if p := filepath.Join(outDir, tk.SoTK+".pdf"); fileExists(p) {
					r.PDF = p
					r.ChiTiet += " Bản mã vạch đã lấy trước đó vẫn còn."
				}
				return r, true, ""
			case res.NotFound:
				notFound++
			default:
				lastMsg = res.Msg
			}
			continue
		}
		pdf, kieu, err := savePDF(res.HTML, res.Doc, tk.SoTK)
		if pe, ok := err.(*PrintErr); ok {
			r.MaHQ, r.TrangThai, r.Luong, r.Nguon = hq, res.TrangThai, res.Luong, pusName
			r.Loai, r.ChoIn = "LOI", true
			r.ChiTiet = pe.Msg + " (mã vạch lấy từ pus) — trang kết quả đã được giữ, bấm \"In lại PDF gốc\" để thử lại." + tag
			return r, true, ""
		}
		if err != nil {
			r.Loai, r.Nguon = "LOI", pusName
			r.ChiTiet = "Có mã vạch từ pus nhưng không lưu được PDF: " + err.Error()
			setWarn("Không lưu được PDF vào thư mục " + outDir + " (ổ đĩa đầy hoặc không có quyền ghi).")
			return r, true, ""
		}
		r.MaHQ, r.TrangThai, r.Luong, r.PDF, r.Nguon = hq, res.TrangThai, res.Luong, pdf, pusName
		if !strings.EqualFold(strings.TrimSpace(r.TrangThai), "Thông quan") {
			r.Loai = "CHUA_TKTQ"
			r.ChiTiet = "Chưa thông quan (trạng thái: " + nz(r.TrangThai) + "). Đã lưu bản kê hiện tại." + tag
		} else {
			r.Loai, r.ChiTiet = "OK", "Đã lưu "+filepath.Base(pdf)+" ("+kieu+")"+tag
		}
		logEv("he", "Lấy mã vạch %s từ trang dự phòng pus (mã HQ %s)", tk.SoTK, hq)
		return r, true, ""
	}
	if notFound > 0 && notFound == len(cands) {
		return r, false, " Trang dự phòng pus: không tìm thấy tờ khai với mã HQ " + strings.Join(cands, ", ") + "."
	}
	if lastMsg != "" {
		return r, false, " Trang dự phòng pus báo: " + lastMsg
	}
	return r, false, ""
}
