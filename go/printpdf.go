package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// In PDF "gốc": mở đúng trang kết quả (đã lưu thành file HTML) bằng Edge, nếu không được thì Chrome,
// rồi in ra PDF bằng chính trình duyệt, giống hệt bấm in trên web.
// Thứ tự phương án: với từng trình duyệt: (1) DevTools Page.printToPDF (--headless=new, rồi --headless cũ),
// (2) dòng lệnh --print-to-pdf (--headless=new, rồi --headless cũ). Hỏng hết thì người gọi rơi về PDF tự vẽ.

var (
	printMu     sync.Mutex
	goodBrowser string
	printScale  = time.Duration(1) // trình duyệt + kiểu đã in được lần trước, thử trước cho nhanh
)

type browserInfo struct{ Name, Path string }

func findBrowsers() []browserInfo {
	var out []browserInfo
	seen := map[string]bool{}
	add := func(name, p string) {
		if p == "" || seen[strings.ToLower(p)] || !fileExists(p) {
			return
		}
		seen[strings.ToLower(p)] = true
		out = append(out, browserInfo{name, p})
	}
	if v := os.Getenv("MAVACH_BROWSER"); v != "" {
		add("trình duyệt chỉ định", v)
	}
	if runtime.GOOS == "windows" {
		var roots []string
		for _, e := range []string{"ProgramFiles(x86)", "ProgramFiles", "ProgramW6432", "LocalAppData"} {
			if v := os.Getenv(e); v != "" {
				roots = append(roots, v)
			}
		}
		roots = append(roots, `C:\Program Files (x86)`, `C:\Program Files`)
		for _, r := range roots {
			add("Edge", filepath.Join(r, `Microsoft\Edge\Application\msedge.exe`))
		}
		for _, k := range []string{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`, `HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`} {
			add("Edge", regDefault(k))
		}
		for _, r := range roots {
			add("Chrome", filepath.Join(r, `Google\Chrome\Application\chrome.exe`))
		}
		for _, k := range []string{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\chrome.exe`, `HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\chrome.exe`} {
			add("Chrome", regDefault(k))
		}
		for _, k := range []string{`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\brave.exe`, `HKCU\SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\brave.exe`} {
			add("Brave", regDefault(k))
		}
		for _, r := range roots {
			add("Edge Beta", filepath.Join(r, `Microsoft\Edge Beta\Application\msedge.exe`))
			add("Chrome Beta", filepath.Join(r, `Google\Chrome Beta\Application\chrome.exe`))
			add("Chromium", filepath.Join(r, `Chromium\Application\chrome.exe`))
			add("Brave", filepath.Join(r, `BraveSoftware\Brave-Browser\Application\brave.exe`))
		}
	} else {
		for _, n := range []string{"microsoft-edge", "msedge", "google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"} {
			if p, err := exec.LookPath(n); err == nil {
				nm := "Chrome"
				if strings.Contains(n, "edge") {
					nm = "Edge"
				}
				add(nm, p)
			}
		}
	}
	return out
}

var reRegVal = regexp.MustCompile(`(?m)REG_SZ\s+(.+?)\s*$`)

func regDefault(key string) string {
	c := exec.Command("reg", "query", key, "/ve")
	hideWindow(c)
	b, err := c.Output()
	if err != nil {
		return ""
	}
	if m := reRegVal.FindSubmatch(b); m != nil {
		return strings.Trim(strings.TrimSpace(string(m[1])), `"`)
	}
	return ""
}

// Làm sạch HTML để in: bỏ script/CSS ngoài (không cần mạng, không bị treo), giữ nguyên bố cục và ảnh.
var (
	reScriptP = regexp.MustCompile(`(?is)<script\b.*?</script>|<script\b[^>]*/>`)
	reExtLink = regexp.MustCompile(`(?is)<link\b[^>]*rel=["']?(?:stylesheet|preload|prefetch|canonical)[^>]*>`)
	reHead    = regexp.MustCompile(`(?i)<head[^>]*>`)
)

func printableHTML(page string) string {
	p := reScriptP.ReplaceAllString(page, "")
	p = reExtLink.ReplaceAllString(p, "")
	extra := `<meta charset="utf-8"><style>@media print{#printpagebutton,#downloadPDF,#btnQuayLai{display:none!important}}body{-webkit-print-color-adjust:exact;print-color-adjust:exact}</style>`
	if loc := reHead.FindStringIndex(p); loc != nil {
		p = p[:loc[1]] + extra + p[loc[1]:]
	} else {
		p = "<!DOCTYPE html><html><head>" + extra + "</head><body>" + p + "</body></html>"
	}
	return p
}

func fileURL(p string) string {
	a, _ := filepath.Abs(p)
	s := filepath.ToSlash(a)
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	return "file://" + (&url.URL{Path: s}).EscapedPath()
}

// Kiểm tra file PDF do trình duyệt in ra có hợp lệ không.
func validPDF(p string) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if len(b) < 3000 {
		return fmt.Errorf("file quá nhỏ (%d byte)", len(b))
	}
	if !bytes.HasPrefix(b, []byte("%PDF-")) {
		return fmt.Errorf("không phải PDF")
	}
	tail := b[max(0, len(b)-2048):]
	if !bytes.Contains(tail, []byte("%%EOF")) {
		return fmt.Errorf("PDF bị cắt (thiếu %%%%EOF)")
	}
	pages := regexp.MustCompile(`/Type\s*/Page[^s]`).FindAll(b, -1)
	if len(pages) < 1 || len(pages) > 40 {
		return fmt.Errorf("số trang bất thường (%d)", len(pages))
	}
	return nil
}

func waitFile(p string, d time.Duration, done <-chan struct{}) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			time.Sleep(400 * time.Millisecond)
			return true
		}
		select {
		case <-done:
			time.Sleep(500 * time.Millisecond)
			if st, err := os.Stat(p); err == nil && st.Size() > 0 {
				return true
			}
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return false
}

func baseArgs(prof string, headless string) []string {
	return []string{headless, "--user-data-dir=" + prof, "--no-first-run", "--no-default-browser-check", "--disable-gpu",
		"--disable-extensions", "--disable-background-networking", "--disable-sync", "--disable-component-update",
		"--mute-audio", "--hide-scrollbars", "--no-sandbox", "--disable-dev-shm-usage",
		"--renderer-process-limit=1", "--disable-software-rasterizer", "--js-flags=--max-old-space-size=256"}
}

// Phương án CLI: --print-to-pdf
func printCLI(br, prof, headless, page, out string) error {
	args := append(baseArgs(prof, headless), "--print-to-pdf="+out, "--no-pdf-header-footer", "--print-to-pdf-no-header", "--run-all-compositor-stages-before-draw", "--virtual-time-budget=8000", page)
	c := exec.Command(br, args...)
	hideWindow(c)
	c.WaitDelay = 3 * time.Second
	var eb bytes.Buffer
	c.Stderr = &eb
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	ok := waitFile(out, 45*time.Second*printScale, done)
	select {
	case <-done:
	default:
		killTree(c)
		select {
		case <-done:
		case <-time.After(6 * time.Second):
		}
	}
	if !ok {
		return fmt.Errorf("không ra file (trình duyệt thoát sớm hoặc không in)%s", tailMsg(eb.String()))
	}
	return nil
}

func tailMsg(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) > 200 {
		s = s[len(s)-200:]
	}
	return " [" + strings.Join(strings.Fields(s), " ") + "]"
}

// ---- WebSocket tối thiểu cho DevTools ----
type wsConn struct {
	c net.Conn
	r *bufio.Reader
}

func wsDial(hostport, path string) (*wsConn, error) {
	c, err := net.DialTimeout("tcp", hostport, 5*time.Second)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	rand.Read(key)
	k := base64.StdEncoding.EncodeToString(key)
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, hostport, k)
	r := bufio.NewReader(c)
	c.SetDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(r, nil)
	c.SetDeadline(time.Time{})
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != 101 {
		c.Close()
		return nil, fmt.Errorf("websocket: %s", resp.Status)
	}
	return &wsConn{c, r}, nil
}

func (w *wsConn) send(b []byte) error {
	var h []byte
	h = append(h, 0x81)
	n := len(b)
	switch {
	case n < 126:
		h = append(h, byte(n)|0x80)
	case n < 65536:
		h = append(h, 126|0x80, byte(n>>8), byte(n))
	default:
		h = append(h, 127|0x80)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	mask := make([]byte, 4)
	rand.Read(mask)
	h = append(h, mask...)
	m := make([]byte, n)
	for i := range b {
		m[i] = b[i] ^ mask[i%4]
	}
	w.c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, err := w.c.Write(append(h, m...))
	return err
}

func (w *wsConn) recv(timeout time.Duration) ([]byte, error) {
	var msg []byte
	for {
		w.c.SetReadDeadline(time.Now().Add(timeout))
		var h [2]byte
		if _, err := io.ReadFull(w.r, h[:]); err != nil {
			return nil, err
		}
		op := h[0] & 0x0f
		fin := h[0]&0x80 != 0
		n := uint64(h[1] & 0x7f)
		if n == 126 {
			var e [2]byte
			if _, err := io.ReadFull(w.r, e[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(e[:]))
		} else if n == 127 {
			var e [8]byte
			if _, err := io.ReadFull(w.r, e[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(e[:])
		}
		if n > 200<<20 {
			return nil, fmt.Errorf("khung quá lớn")
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(w.r, buf); err != nil {
			return nil, err
		}
		switch op {
		case 8:
			return nil, io.EOF
		case 9, 10:
			continue
		}
		msg = append(msg, buf...)
		if fin {
			return msg, nil
		}
	}
}

type cdp struct {
	ws *wsConn
	id int
}

// gọi lệnh và chờ kết quả (bỏ qua sự kiện khác); sessionID rỗng = cấp trình duyệt
func (c *cdp) call(sess, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	c.id++
	id := c.id
	m := map[string]any{"id": id, "method": method, "params": params}
	if sess != "" {
		m["sessionId"] = sess
	}
	b, _ := json.Marshal(m)
	if err := c.ws.send(b); err != nil {
		return nil, err
	}
	end := time.Now().Add(timeout)
	for {
		left := time.Until(end)
		if left <= 0 {
			return nil, fmt.Errorf("%s: quá thời gian", method)
		}
		raw, err := c.ws.recv(left)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", method, err)
		}
		var r struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &r) != nil || r.ID != id {
			continue
		}
		if r.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, r.Error.Message)
		}
		return r.Result, nil
	}
}

// Phiên DevTools: một trình duyệt ẩn, in được nhiều trang (mỗi trang một tab tạm).
type cdpSess struct {
	cmd  *exec.Cmd
	done chan struct{}
	ws   *wsConn
	d    *cdp
	prof string
	eb   *bytes.Buffer
}

func (c *cdpSess) close() {
	if c.d != nil {
		c.d.call("", "Browser.close", map[string]any{}, 2*time.Second)
	}
	if c.ws != nil {
		c.ws.c.Close()
	}
	select {
	case <-c.done:
	case <-time.After(1500 * time.Millisecond):
		c.cmd.Process.Kill()
		<-c.done
	}
}

func cdpStart(br, prof, headless string) (*cdpSess, error) {
	args := append(baseArgs(prof, headless), "--remote-debugging-port=0", "--remote-allow-origins=*", "about:blank")
	c := exec.Command(br, args...)
	hideWindow(c)
	c.WaitDelay = 3 * time.Second
	eb := &bytes.Buffer{}
	c.Stderr = eb
	if err := c.Start(); err != nil {
		return nil, err
	}
	s := &cdpSess{cmd: c, done: make(chan struct{}), prof: prof, eb: eb}
	go func() { c.Wait(); close(s.done) }()
	fail := func(err error) (*cdpSess, error) {
		select {
		case <-s.done:
		default:
			killTree(c)
			select {
			case <-s.done:
			case <-time.After(6 * time.Second):
			}
		}
		return nil, err
	}
	var port, wspath string
	for i := 0; i < 120*int(printScale) && port == ""; i++ {
		if b, err := os.ReadFile(filepath.Join(prof, "DevToolsActivePort")); err == nil {
			ls := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(ls) >= 2 {
				port, wspath = strings.TrimSpace(ls[0]), strings.TrimSpace(ls[1])
			}
		}
		if port == "" {
			select {
			case <-s.done:
				return nil, fmt.Errorf("trình duyệt thoát ngay khi mở%s", tailMsg(eb.String()))
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if port == "" {
		return fail(fmt.Errorf("không thấy cổng DevTools%s", tailMsg(eb.String())))
	}
	ws, err := wsDial("127.0.0.1:"+port, wspath)
	if err != nil {
		return fail(fmt.Errorf("nối DevTools: %v", err))
	}
	s.ws, s.d = ws, &cdp{ws: ws}
	return s, nil
}

// In một trang (URL file) ra out bằng tab tạm.
func (c *cdpSess) print(page, out string) error {
	d := c.d
	r, err := d.call("", "Target.createTarget", map[string]any{"url": "about:blank"}, 15*time.Second)
	if err != nil {
		return err
	}
	var tg struct{ TargetID string }
	json.Unmarshal(r, &tg)
	defer d.call("", "Target.closeTarget", map[string]any{"targetId": tg.TargetID}, 3*time.Second)
	r, err = d.call("", "Target.attachToTarget", map[string]any{"targetId": tg.TargetID, "flatten": true}, 15*time.Second)
	if err != nil {
		return err
	}
	var at struct{ SessionID string }
	json.Unmarshal(r, &at)
	s := at.SessionID
	if _, err = d.call(s, "Page.enable", map[string]any{}, 10*time.Second); err != nil {
		return err
	}
	if _, err = d.call(s, "Page.navigate", map[string]any{"url": page}, 30*time.Second); err != nil {
		return err
	}
	ready := false
	for i := 0; i < 60*int(printScale); i++ {
		r, err := d.call(s, "Runtime.evaluate", map[string]any{"expression": `document.readyState==="complete"&&(!document.fonts||document.fonts.status!=="loading")&&Array.prototype.every.call(document.images,function(i){return i.complete})`, "returnByValue": true}, 10*time.Second)
		if err == nil {
			var v struct {
				Result struct{ Value bool }
			}
			json.Unmarshal(r, &v)
			if v.Result.Value {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		return fmt.Errorf("trang không tải xong")
	}
	foot := `<div style="width:100%;font-size:10px;font-family:Times New Roman,serif;text-align:right;padding-right:10mm"><span class="pageNumber"></span>/<span class="totalPages"></span></div>`
	r, err = d.call(s, "Page.printToPDF", map[string]any{
		"printBackground": true, "preferCSSPageSize": true, "displayHeaderFooter": true,
		"headerTemplate": `<span></span>`, "footerTemplate": foot,
		"paperWidth": 8.27, "paperHeight": 11.69,
	}, 60*time.Second*printScale)
	if err != nil {
		return err
	}
	var pr struct{ Data string }
	json.Unmarshal(r, &pr)
	b, err := base64.StdEncoding.DecodeString(pr.Data)
	if err != nil || len(b) == 0 {
		return fmt.Errorf("printToPDF trả dữ liệu rỗng")
	}
	return os.WriteFile(out, b, 0o644)
}

// Phương án DevTools một lần (mở trình duyệt, in, đóng).
func printCDP(br, prof, headless, page, out string) error {
	c, err := cdpStart(br, prof, headless)
	if err != nil {
		return err
	}
	defer c.close()
	return c.print(page, out)
}

// Trình duyệt ẩn dùng chung: giữ mở để các lần in sau không phải khởi động lại (nhanh hơn nhiều trên Windows).
var (
	shared     *cdpSess
	sharedKey  string
	sharedLast time.Time
	sharedTmp  string
)

func closeShared() {
	if shared != nil {
		shared.close()
		shared = nil
	}
	if sharedTmp != "" {
		os.RemoveAll(sharedTmp)
		sharedTmp = ""
	}
}

func sharedAlive() bool {
	if shared == nil {
		return false
	}
	select {
	case <-shared.done:
		return false
	default:
		return true
	}
}

// Gọi khi đang giữ printMu.
func printShared(br, headless, page, out string) error {
	key := br + "|" + headless
	if sharedAlive() && sharedKey != key {
		closeShared()
	}
	if !sharedAlive() {
		closeShared()
		tmp, err := os.MkdirTemp("", "LayMaVach_br")
		if err != nil {
			return err
		}
		sharedTmp = tmp
		s, err := cdpStart(br, filepath.Join(tmp, "prof"), headless)
		if err != nil {
			os.RemoveAll(tmp)
			sharedTmp = ""
			return err
		}
		shared, sharedKey = s, key
		go func(me *cdpSess) { // tự đóng khi rảnh 60 giây
			for {
				time.Sleep(10 * time.Second)
				printMu.Lock()
				if shared != me {
					printMu.Unlock()
					return
				}
				if time.Since(sharedLast) > 60*time.Second {
					closeShared()
					printMu.Unlock()
					return
				}
				printMu.Unlock()
			}
		}(s)
	}
	err := shared.print(page, out)
	sharedLast = time.Now()
	if err != nil {
		closeShared() // trình duyệt dùng chung có vấn đề: bỏ, lần sau mở lại
	}
	return err
}

// In bản gốc. Trả về đường dẫn tạm của PDF hợp lệ và mô tả phương án đã dùng.
func printOriginal(page string) (pdfPath, how string, err error) {
	return printOriginalP(page, nil)
}

// tổng thời gian tối đa cho một lần in (mọi vòng, mọi phương án) để không bao giờ treo vô hạn
const printBudget = 4 * time.Minute

var printDeadline time.Time

func printLeft() bool { return time.Now().Before(printDeadline) }

var printProg func(string) // báo tiến trình (chỉ đặt/dùng khi giữ printMu)

func progress(f string, a ...any) {
	if printProg != nil {
		printProg(fmt.Sprintf(f, a...))
	}
}

func printOriginalP(page string, prog func(string)) (pdfPath, how string, err error) {
	waited := time.Now()
	if prog != nil {
		prog("Đang chờ lượt in…")
	}
	printMu.Lock()
	defer printMu.Unlock()
	printProg = prog
	defer func() { printProg = nil }()
	bud := printBudget
	if v, e := strconv.Atoi(os.Getenv("MAVACH_PRINT_BUDGET")); e == nil && v > 0 {
		bud = time.Duration(v) * time.Second
	}
	printDeadline = time.Now().Add(bud)
	defer func() { printScale = 1 }()
	if time.Since(waited) > 20*time.Second {
		logEv("pdf", "Chờ lượt in %.0f giây (có lần in khác đang chạy)", time.Since(waited).Seconds())
	}
	var errs []string
	for round := 1; round <= 3 && printLeft(); round++ {
		printScale = time.Duration(round)
		p, h, e := printRound(page)
		if e == nil {
			return p, h, nil
		}
		errs = append(errs, fmt.Sprintf("lần %d: %v", round, e))
		if strings.Contains(e.Error(), "không tìm thấy Edge hoặc Chrome") {
			return "", "", e
		}
		logEv("pdf", "In PDF gốc lần %d thất bại, thử lại với thời gian chờ dài hơn", round)
		time.Sleep(time.Duration(round) * 2 * time.Second)
	}
	if !printLeft() {
		errs = append(errs, "hết thời gian tối đa 4 phút cho một lần in")
	}
	closeShared() // lần in thất bại: bỏ trình duyệt dùng chung, lần sau mở mới
	return "", "", fmt.Errorf("%s", strings.Join(errs, " || "))
}

func printRound(page string) (pdfPath, how string, err error) {
	brs := findBrowsers()
	if len(brs) == 0 {
		logEv("pdf", "In PDF gốc: không tìm thấy Edge hoặc Chrome trên máy")
		return "", "", fmt.Errorf("không tìm thấy Edge hoặc Chrome")
	}
	tmp, e := os.MkdirTemp("", "LayMaVach_in")
	if e != nil {
		return "", "", e
	}
	defer os.RemoveAll(tmp)
	htmlP := filepath.Join(tmp, "ketqua.html")
	if e := os.WriteFile(htmlP, []byte(printableHTML(page)), 0o644); e != nil {
		return "", "", e
	}
	pu := fileURL(htmlP)
	type try struct{ name, mode string }
	modes := []try{{"DevTools dùng chung --headless=new", "sh-new"}, {"DevTools dùng chung --headless", "sh-old"}, {"DevTools --headless=new", "cdp-new"}, {"DevTools --headless", "cdp-old"}, {"dòng lệnh --headless=new", "cli-new"}, {"dòng lệnh --headless", "cli-old"}}
	if os.Getenv("MAVACH_NOSHARE") != "" {
		modes = modes[2:]
	}
	var fails []string
	n := 0
	for _, b := range brs {
		ms := modes
		for i, m := range modes { // đưa phương án từng thành công lên đầu
			if goodBrowser == b.Path+"|"+m.mode {
				ms = append([]try{m}, append(append([]try{}, modes[:i]...), modes[i+1:]...)...)
				break
			}
		}
		for _, m := range ms {
			if !printLeft() {
				fails = append(fails, "hết thời gian")
				break
			}
			n++
			progress("Đang in PDF gốc: %s – %s…", b.Name, m.name)
			prof := filepath.Join(tmp, fmt.Sprintf("p%d", n))
			out := filepath.Join(tmp, fmt.Sprintf("o%d.pdf", n))
			hl := "--headless=new"
			if strings.HasSuffix(m.mode, "old") {
				hl = "--headless"
			}
			var e error
			if strings.HasPrefix(m.mode, "sh") {
				e = printShared(b.Path, hl, pu, out)
			} else if strings.HasPrefix(m.mode, "cdp") {
				e = printCDP(b.Path, prof, hl, pu, out)
			} else {
				e = printCLI(b.Path, prof, hl, pu, out)
			}
			if e == nil {
				e = validPDF(out)
			}
			if e != nil {
				msg := fmt.Sprintf("%s – %s: %v", b.Name, m.name, e)
				fails = append(fails, msg)
				logEv("pdf", "In PDF gốc thất bại: %s", msg)
				continue
			}
			final := filepath.Join(os.TempDir(), fmt.Sprintf("LayMaVach_goc_%d.pdf", time.Now().UnixNano()))
			if bb, e := os.ReadFile(out); e == nil && os.WriteFile(final, bb, 0o644) == nil {
				goodBrowser = b.Path + "|" + m.mode
				how = fmt.Sprintf("%s (%s) – %s", b.Name, filepath.Base(b.Path), m.name)
				logEv("pdf", "In PDF gốc thành công bằng %s", how)
				return final, how, nil
			}
		}
	}
	return "", "", fmt.Errorf("mọi phương án đều hỏng: %s", strings.Join(fails, " | "))
}

// PrintErr: không in được PDF gốc (đã giữ lại trang kết quả để in lại sau).
type PrintErr struct{ Msg string }

func (e *PrintErr) Error() string { return e.Msg }

func holdDir() string { return filepath.Join(baseDir, "trang_cho_in") }
func holdPath(so string) string {
	return filepath.Join(holdDir(), filepath.Base(so)+".html")
}

func shortWhy(e error) string {
	s := e.Error()
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return s
}

// Ghi file PDF vào thư mục kết quả từ file tạm.
func putPDF(tmp, soTK string) (string, error) {
	b, err := os.ReadFile(tmp)
	if err != nil {
		return "", err
	}
	os.MkdirAll(outDir, 0o755)
	dst := filepath.Join(outDir, soTK+".pdf")
	if err := os.WriteFile(dst+".tmp", b, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(dst+".tmp", dst); err != nil {
		return "", err
	}
	return dst, nil
}

// Lưu PDF cuối cùng. Mặc định "goc": CHỈ in từ trang web bằng Edge/Chrome, không tự vẽ thay thế.
// Chỉ khi người dùng tự bật "goc+tuve" mới dùng bản tự vẽ làm dự phòng, và "tuve" là chỉ tự vẽ.
var pageHook func(soTK, page string)

func savePDF(page string, doc *pdfDoc, soTK string) (string, string, error) {
	if pageHook != nil {
		pageHook(soTK, page)
	}
	s, _ := getSettings()
	if s.PdfKieu == "tuve" {
		p, err := renderPDF(doc, soTK)
		return p, "PDF tự vẽ", err
	}
	tmp, how, err := printOriginal(page)
	if err == nil {
		defer os.Remove(tmp)
		dst, e := putPDF(tmp, soTK)
		if e != nil {
			return "", "", e
		}
		os.Remove(holdPath(soTK))
		return dst, "PDF gốc, " + how, nil
	}
	logEv("pdf", "Không in được PDF gốc của %s: %v", soTK, err)
	if s.PdfKieu == "goc+tuve" && doc != nil {
		p, e := renderPDF(doc, soTK)
		return p, "PDF tự vẽ (dự phòng vì chưa in được PDF gốc)", e
	}
	os.MkdirAll(holdDir(), 0o755)
	os.WriteFile(holdPath(soTK), []byte(page), 0o644)
	return "", "", &PrintErr{"Chưa in được PDF gốc: " + shortWhy(err)}
}

func luuPDFKieu(page, soTK string) (string, string, error) {
	doc, perr := parseTCC(page)
	if perr != nil {
		return "", "", perr
	}
	return savePDF(page, doc, soTK)
}

var reprintMu sync.Mutex
var reprintBusy = map[int]bool{}

// In lại PDF gốc cho lô đã giữ trang kết quả. id=0: tất cả các lô đang chờ in.
func reprintJobs(id int) int {
	mu.Lock()
	var todo []*Job
	for _, j := range jobs {
		if j.ChoIn && j.Loai == "LOI" && (id == 0 || j.ID == id) && !reprintBusy[j.ID] {
			reprintBusy[j.ID] = true
			j.ChiTiet = "Đang chờ in lại PDF gốc…"
			todo = append(todo, j)
		}
	}
	mu.Unlock()
	if len(todo) == 0 {
		return 0
	}
	reprintMu.Lock()
	defer reprintMu.Unlock()
	n := 0
	for _, j := range todo {
		n += reprintOne(j)
	}
	return n
}

func reprintOne(j *Job) (n int) {
	defer func() {
		mu.Lock()
		delete(reprintBusy, j.ID)
		mu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil {
			mu.Lock()
			j.ChiTiet = fmt.Sprint("In lại PDF gốc gặp lỗi: ", r, " — bấm \"In lại PDF gốc\" để thử lại.")
			mu.Unlock()
			n = 0
		}
	}()
	{
		mu.Lock()
		so := j.TK.SoTK
		j.ChiTiet = "Đang in lại PDF gốc…"
		mu.Unlock()
		b, err := os.ReadFile(holdPath(so))
		if err != nil {
			mu.Lock()
			j.ChoIn = false
			j.ChiTiet = "Không còn trang đã lưu để in lại. Bấm \"Kiểm tra lại\" để lấy lại từ web."
			mu.Unlock()
			return 0
		}
		tmp, how, err := printOriginalP(string(b), func(s string) {
			mu.Lock()
			j.ChiTiet = s
			mu.Unlock()
		})
		if err != nil {
			mu.Lock()
			j.ChiTiet = "Chưa in được PDF gốc: " + shortWhy(err) + " — trang kết quả đã được giữ, bấm \"In lại PDF gốc\" để thử lại."
			mu.Unlock()
			return 0
		}
		dst, e := putPDF(tmp, so)
		os.Remove(tmp)
		if e != nil {
			mu.Lock()
			j.ChiTiet = "In được PDF gốc nhưng không lưu được: " + e.Error()
			mu.Unlock()
			return 0
		}
		os.Remove(holdPath(so))
		mu.Lock()
		j.PDF, j.ChoIn = dst, false
		if strings.EqualFold(strings.TrimSpace(j.TrangThai), "Thông quan") {
			j.Loai, j.ChiTiet = "OK", "Đã in lại PDF gốc: "+filepath.Base(dst)+" ("+how+")"
		} else {
			j.Loai, j.ChiTiet = "CHUA_TKTQ", "Chưa thông quan (trạng thái: "+nz(j.TrangThai)+"). Đã in lại PDF gốc ("+how+")."
		}
		cp := *j
		mu.Unlock()
		logEv("ok", "%s: đã in lại PDF gốc bằng %s", so, how)
		saveHistory(cp)
		savePending()
		return 1
	}
}

func apiReprint(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	id, _ := strconv.Atoi(r.URL.Query().Get("id"))
	go reprintJobs(id)
	writeJSON(w, map[string]bool{"ok": true})
}

// Nút "Thử in PDF gốc": in một trang mẫu nhỏ và báo từng phương án.
func pdfSelfTest() map[string]any {
	page := `<html><head><title>test</title></head><body><h2>Thử in PDF gốc – LayMaVach</h2><p>Tiếng Việt: Hải quan, Thắng Lợi.</p><table border=1><tr><td>1</td><td>2</td></tr></table>` + strings.Repeat("<p>dòng</p>", 5) + `</body></html>`
	brs := findBrowsers()
	names := []string{}
	for _, b := range brs {
		names = append(names, b.Name+": "+b.Path)
	}
	out := map[string]any{"browsers": names}
	t0 := time.Now()
	p, how, err := printOriginal(page)
	if err != nil {
		out["ok"] = false
		out["msg"] = "Không in được PDF gốc: " + err.Error() + ". App sẽ dùng bản tự vẽ. Gửi nhat_ky.log cho người hỗ trợ."
		return out
	}
	os.Remove(p)
	out["ok"] = true
	out["msg"] = fmt.Sprintf("In PDF gốc được bằng %s (%.1f giây).", how, time.Since(t0).Seconds())
	return out
}

// Sau khi mở lại app: lô lỗi mà còn giữ trang kết quả thì cho in lại.
func markHeld() {
	mu.Lock()
	defer mu.Unlock()
	for _, j := range jobs {
		if j.Loai == "LOI" && j.TK.SoTK != "" && fileExists(holdPath(j.TK.SoTK)) {
			j.ChoIn = true
		}
	}
}

// Số lô xử lý song song: việc gọi trang vẫn xếp hàng cách nhau (gate), song song chủ yếu để in PDF chồng lên lúc chờ trang.
func numWorkers() int {
	if v := os.Getenv("MAVACH_WORKERS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 8 {
			return n
		}
	}
	return 3
}

// Thoát app: tắt ngay trình duyệt ẩn dùng chung (không chờ khóa).
func killShared() {
	if s := shared; s != nil && s.cmd != nil && s.cmd.Process != nil {
		s.cmd.Process.Kill()
	}
	if sharedTmp != "" {
		os.RemoveAll(sharedTmp)
	}
}
