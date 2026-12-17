package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/extrame/xls"
	"github.com/xuri/excelize/v2"
	"html"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed mahq.json
var embeddedMaHQ []byte

const overrideTxt = "MA_HAI_QUAN_THEM.txt"

var (
	siteURL   = envOr("MAVACH_SITE", "https://www.taichinhcong.com/")
	lookupURL = siteURL + "Home/MaVachKVGS"
	dvhqURL   = siteURL + "Ma_DVHQ_01072025.html"
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type ToKhai struct {
	File, SoTK, MST, TenDN, NgayDK, TenHQ, KhoLuu, LoaiHinh string
	NgayISO                                                 string
	SoKien, TrongLuong                                      string
	LaTKTQ                                                  bool
	MSTAlt                                                  []string // MST khác trong file (ủy thác, đại lý...) để thử khi MST chính bị từ chối
	MSTRole                                                 string
}

var (
	baseDir  string
	outDir   string
	maHQ     map[string][]string
	client   *http.Client
	reTag    = regexp.MustCompile(`(?s)<[^>]+>`)
	reScript = regexp.MustCompile(`(?is)<script.*?</script>|<style.*?</style>`)
	reSpace  = regexp.MustCompile(`\s+`)
)

func nz(s string) string {
	if strings.TrimSpace(s) == "" {
		return "?"
	}
	return s
}

// ---------- Đọc file Excel ----------

func docToKhai(path string) (ToKhai, error) {
	tk := ToKhai{File: filepath.Base(path)}
	isPDF := strings.EqualFold(filepath.Ext(path), ".pdf")
	rows, err := readRows(path)
	if err != nil {
		return tk, err
	}
	var pdfFull string
	if isPDF {
		for _, r := range rows {
			pdfFull += strings.Join(r, " ") + "\n"
		}
	}
	var cells [][]string
	for i, r := range rows {
		if i > 120 {
			break
		}
		var c []string
		for _, v := range r {
			if v = strings.TrimSpace(v); v != "" {
				c = append(c, v)
			}
		}
		cells = append(cells, c)
	}
	after := func(label string) string {
		for _, r := range cells {
			for i, v := range r {
				if v == label && i+1 < len(r) {
					return r[i+1]
				}
			}
		}
		return ""
	}
	for _, r := range cells {
		for _, v := range r {
			l := strings.ToLower(v)
			if strings.HasPrefix(l, "tờ khai hàng hóa") && strings.Contains(l, "thông quan") {
				tk.LaTKTQ = true
			}
		}
	}
	tk.SoTK = regexp.MustCompile(`\d{12}`).FindString(after("Số tờ khai"))
	tk.NgayDK = after("Ngày đăng ký")
	tk.TenHQ = strings.ToUpper(after("Tên cơ quan Hải quan tiếp nhận tờ khai"))
	tk.KhoLuu = after("Địa điểm lưu kho")
	tk.MST, tk.TenDN, tk.MSTAlt, tk.MSTRole = pickMST(cells, tk.SoTK)
	afterN := func(label string) string {
		for _, r := range cells {
			for i, v := range r {
				if v == label && i+1 < len(r) {
					out := r[i+1]
					if i+2 < len(r) {
						out += " " + r[i+2]
					}
					return out
				}
			}
		}
		return ""
	}
	tk.SoKien = afterN("Số lượng")
	tk.TrongLuong = afterN("Tổng trọng lượng hàng (Gross)")
	tk.LoaiHinh = strings.Join(strings.Fields(after("Mã loại hình")), " ")
	if isPDF {
		pdfFallback(&tk, pdfFull)
	}
	if iso, disp := parseNgay(tk.NgayDK); iso != "" {
		tk.NgayISO, tk.NgayDK = iso, disp
	}
	var miss []string
	if tk.SoTK == "" {
		miss = append(miss, "số tờ khai")
	}
	if tk.MST == "" {
		miss = append(miss, "mã số thuế (không thấy mã 10 hoặc 13 số trong mục Người xuất/nhập khẩu; gõ tay vào ô \"Mã số thuế\" rồi Tra lại)")
	}
	if tk.NgayISO == "" {
		miss = append(miss, "ngày đăng ký (không đọc được dạng ngày: "+tk.NgayDK+")")
	}
	if len(miss) > 0 {
		return tk, fmt.Errorf("thiếu %s", strings.Join(miss, ", "))
	}
	return tk, nil
}

// ---------- Mã hải quan ----------

var mhqMu sync.RWMutex

func loadMaHQ() {
	m := map[string][]string{}
	json.Unmarshal(embeddedMaHQ, &m)
	loadValidAndLearned()
	mhqMu.Lock()
	maHQ = m
	mhqMu.Unlock()
	applyOverride()
	go refreshMaHQ() // cập nhật bảng mới nhất từ taichinhcong ở nền, không làm chậm lô đầu tiên
}

func refreshMaHQ() {
	if body, err := get(dvhqURL); err == nil {
		if m := parseDVHQ(body); len(m) > 20 {
			mhqMu.Lock()
			for k, v := range m {
				for _, c := range v {
					if !contains(maHQ[k], c) {
						maHQ[k] = append(maHQ[k], c)
					}
				}
			}
			mhqMu.Unlock()
			applyOverride()
		}
	}
}

// File tự thêm: mỗi dòng TENVIETTAT=MA (vd HQHANAM=28NJ), ưu tiên cao nhất.
func applyOverride() {
	b, err := os.ReadFile(filepath.Join(baseDir, overrideTxt))
	if err != nil {
		os.WriteFile(filepath.Join(baseDir, overrideTxt), []byte("# Thêm mã hải quan nếu công cụ không tự tìm được. Mỗi dòng: TEN_VIET_TAT=MA (vd: HQHANAM=28NJ)\r\n"), 0o644)
		return
	}
	mhqMu.Lock()
	defer mhqMu.Unlock()
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(strings.TrimPrefix(ln, "\ufeff"))
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		if k, v, ok := strings.Cut(ln, "="); ok {
			var codes []string
			for _, c := range strings.Split(v, ",") {
				if c = strings.ToUpper(strings.TrimSpace(c)); c != "" {
					codes = append(codes, c)
				}
			}
			if len(codes) > 0 {
				name := strings.ToUpper(strings.TrimSpace(k))
				maHQ[name] = codes
				overridden[name] = true
			}
		}
	}
}

func parseDVHQ(s string) map[string][]string {
	out := map[string][]string{}
	reRow := regexp.MustCompile(`(?s)<tr.*?</tr>`)
	reCell := regexp.MustCompile(`(?s)<t[dh][^>]*>(.*?)</t[dh]>`)
	reCode := regexp.MustCompile(`^[0-9]{2}[A-Z0-9]{2}$`)
	reName := regexp.MustCompile(`^[A-Z][A-Z0-9]{2,}$`)
	for _, row := range reRow.FindAllString(s, -1) {
		var cells []string
		for _, m := range reCell.FindAllStringSubmatch(row, -1) {
			cells = append(cells, strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(m[1], ""))))
		}
		for i, c := range cells {
			if reCode.MatchString(c) {
				for j := i + 1; j < len(cells) && j <= i+2; j++ {
					if reName.MatchString(cells[j]) && !contains(out[cells[j]], c) {
						out[cells[j]] = append(out[cells[j]], c)
					}
				}
				break
			}
		}
	}
	return out
}

func contains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

// ---------- Tra cứu web ----------

// ---------- Gọi trang: giới hạn tốc độ, thử lại khi lỗi mạng ----------

var (
	gateMu   sync.Mutex
	gateLast time.Time
)

func envDur(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if ms, err := strconv.Atoi(v); err == nil {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return def
}

// Mỗi yêu cầu cách nhau tối thiểu ~0,7 giây để không bị trang chặn.
func gate() {
	gap := envDur("MAVACH_GAP_MS", 700*time.Millisecond)
	gateMu.Lock()
	defer gateMu.Unlock()
	if w := gap - time.Since(gateLast); w > 0 {
		time.Sleep(w)
	}
	gateLast = time.Now()
}

func backoff(i int, retryAfter string) time.Duration {
	base := envDur("MAVACH_RETRY_MS", 2*time.Second)
	d := base << uint(i) // 2s, 4s, 8s
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s > 0 && s <= 60 {
		d = time.Duration(s) * time.Second
	}
	return d + time.Duration(rand.Int63n(int64(base/2)+1))
}

// Gọi trang với tối đa 4 lần; lỗi mạng/5xx/429 thì chờ rồi thử lại.
func callSite(do func() (*http.Response, error)) (body string, status int, err error) {
	for i := 0; i < 4; i++ {
		gate()
		var resp *http.Response
		resp, err = do()
		ra := ""
		if err == nil {
			b, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
			resp.Body.Close()
			status, ra = resp.StatusCode, resp.Header.Get("Retry-After")
			if rerr == nil && status != 429 && status < 500 {
				return string(b), status, nil
			}
			if rerr != nil {
				err = rerr
			} else {
				err = fmt.Errorf("mã %d", status)
			}
		}
		if i < 3 {
			time.Sleep(backoff(i, ra))
		}
	}
	return "", status, err
}

func get(u string) (string, error) {
	b, st, err := callSite(func() (*http.Response, error) { return client.Get(u) })
	if err == nil && st >= 400 {
		err = fmt.Errorf("mã %d", st)
	}
	return b, err
}

// trả về (trang mã vạch, "", nil) khi thành công; ("", thông báo lỗi của trang, nil) khi trang từ chối.
func traCuu(tk ToKhai, hq string) (string, string, error) {
	form := url.Values{"maDoanhNghiep": {onlyDigits(tk.MST)}, "maHaiQuan": {hq}, "soToKhai": {tk.SoTK}, "ngayToKhai": {tk.NgayISO}}
	body, status, err := callSite(func() (*http.Response, error) { return client.PostForm(lookupURL, form) })
	if err != nil {
		if status >= 400 {
			return "", "", &SiteError{"mang", fmt.Sprintf("taichinhcong.com đang lỗi hoặc đang giới hạn truy cập (mã %d).", status)}
		}
		return "", "", &SiteError{"mang", "Không truy cập được taichinhcong.com (mất mạng, trang chậm hoặc đang lỗi)."}
	}
	if status >= 400 {
		return "", "", &SiteError{"mang", fmt.Sprintf("taichinhcong.com đang lỗi (mã %d).", status)}
	}
	if strings.Contains(body, "data:image") && strings.Contains(body, "Số tờ khai") {
		return body, "", nil
	}
	if !strings.Contains(body, "Kết quả tra cứu mã vạch") {
		return "", "", &SiteError{"cautruc", "Trang taichinhcong.com trả về nội dung lạ (không phải trang kết quả tra cứu). Có thể trang đã đổi cấu trúc hoặc đang bảo trì."}
	}
	t := text(body)
	if i := strings.Index(t, "Kết quả tra cứu mã vạch"); i >= 0 {
		t = t[i+len("Kết quả tra cứu mã vạch"):]
	}
	if i := strings.Index(t, "Vui lòng"); i > 0 {
		t = t[:i]
	}
	if len(t) > 250 {
		t = t[:250]
	}
	return "", strings.TrimSpace(t), nil
}

func text(s string) string {
	s = reScript.ReplaceAllString(s, " ")
	s = reTag.ReplaceAllString(s, " ")
	return strings.TrimSpace(reSpace.ReplaceAllString(html.UnescapeString(s), " "))
}

func field(t, pat string) string {
	if m := regexp.MustCompile(pat).FindStringSubmatch(t); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Đọc sheet đầu của file Excel: .xlsx/.xlsm (excelize) hoặc .xls cũ (extrame/xls).
func readRows(path string) ([][]string, error) {
	if strings.EqualFold(filepath.Ext(path), ".pdf") {
		return readPDFRows(path)
	}
	if strings.EqualFold(filepath.Ext(path), ".xml") {
		return readXMLRows(path)
	}
	if strings.EqualFold(filepath.Ext(path), ".xls") {
		return readXLSAny(path)
	}
	x, err := excelize.OpenFile(path)
	if err != nil {
		return nil, err
	}
	defer x.Close()
	sheets := x.GetSheetList()
	if len(sheets) == 0 {
		return nil, errors.New("file không có sheet")
	}
	return x.GetRows(sheets[0])
}

// File đuôi .xls nhưng bên trong có thể là .xlsx đổi tên, hoặc bảng HTML do phần mềm xuất ra.
func readXLSAny(path string) ([][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch {
	case len(b) >= 4 && b[0] == 'P' && b[1] == 'K':
		x, err := excelize.OpenReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer x.Close()
		sh := x.GetSheetList()
		if len(sh) == 0 {
			return nil, errors.New("file không có sheet")
		}
		return x.GetRows(sh[0])
	case len(b) >= 4 && b[0] == 0xD0 && b[1] == 0xCF:
		return readXLS(path)
	}
	head := strings.ToLower(string(b[:min(len(b), 2048)]))
	if strings.Contains(head, "<table") || strings.Contains(head, "<html") || strings.Contains(head, "<?xml") {
		return readHTMLTable(string(b)), nil
	}
	return readXLS(path)
}

func readHTMLTable(s string) [][]string {
	var rows [][]string
	reRow := regexp.MustCompile(`(?is)<tr.*?</tr>`)
	reCell := regexp.MustCompile(`(?is)<t[dh][^>]*>(.*?)</t[dh]>`)
	for _, row := range reRow.FindAllString(s, -1) {
		var r []string
		for _, m := range reCell.FindAllStringSubmatch(row, -1) {
			r = append(r, strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(m[1], ""))))
		}
		rows = append(rows, r)
	}
	return rows
}

func readXLSRow(sh *xls.WorkSheet, i int) (r []string) {
	defer func() { recover() }() // giữ phần đã đọc được
	row := sh.Row(i)
	if row == nil {
		return nil
	}
	last := row.LastCol()
	for j := 0; j <= last; j++ {
		r = append(r, readXLSCell(row, j))
	}
	return r
}

func readXLSCell(row *xls.Row, j int) (v string) {
	defer func() { recover() }()
	return row.Col(j)
}

func readXLS(path string) (rows [][]string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("không đọc được file .xls: %v", r)
		}
	}()
	wb, err := xls.Open(path, "utf-8")
	if err != nil {
		return nil, err
	}
	sh := wb.GetSheet(0)
	if sh == nil {
		return nil, errors.New("file không có sheet")
	}
	// Mỗi hàng/ô đọc riêng và tự bắt lỗi: một ô hỏng trong file .xls không làm hỏng cả file.
	for i := 0; i <= int(sh.MaxRow) && i < 200; i++ {
		rows = append(rows, readXLSRow(sh, i))
	}
	return rows, nil
}

// Đọc ngày đăng ký ở nhiều dạng: dd/mm/yyyy [hh:mm:ss], dd-mm-yyyy, yyyy-mm-dd, yyyy/mm/dd, số ngày của Excel.
// Trả về (yyyy-mm-dd, dd/mm/yyyy hh:mm:ss) hoặc rỗng nếu không đọc được / ngày không có thật.
func parseNgay(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", s
	}
	layouts := []string{"02/01/2006 15:04:05", "02/01/2006 15:04", "02/01/2006", "2/1/2006 15:04:05", "2/1/2006",
		"02-01-2006 15:04:05", "02-01-2006", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02", "2006/01/02 15:04:05", "2006/01/02", "02.01.2006"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil && t.Year() >= 2000 && t.Year() <= 2100 {
			disp := t.Format("02/01/2006")
			if strings.Contains(l, "15:04:05") {
				disp = t.Format("02/01/2006 15:04:05")
			}
			return t.Format("2006-01-02"), disp
		}
	}
	// ngày dạng số của Excel (vd 46359.5)
	var f float64
	if _, err := fmt.Sscanf(s, "%f", &f); err == nil && f > 36526 && f < 73050 && regexp.MustCompile(`^\d+(\.\d+)?$`).MatchString(s) {
		t := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(f * 24 * float64(time.Hour)))
		return t.Format("2006-01-02"), t.Format("02/01/2006")
	}
	// có dd/mm/yyyy nằm trong chuỗi dài hơn
	if m := regexp.MustCompile(`(\d{1,2})/(\d{1,2})/(\d{4})`).FindStringSubmatch(s); m != nil {
		if t, err := time.Parse("2/1/2006", m[1]+"/"+m[2]+"/"+m[3]); err == nil {
			return t.Format("2006-01-02"), t.Format("02/01/2006")
		}
	}
	return "", s
}

var (
	reLuongXanh = regexp.MustCompile(`(?is)id="lblLuong"[^>]*>\s*Xanh\s*<`)
	reChuaNiem  = regexp.MustCompile(`(?is)Tờ khai chưa được kiểm tra điều kiện niêm phong`)
)

// Tờ khai luồng Xanh mà trang còn ghi "Tờ khai chưa được kiểm tra điều kiện niêm phong": chưa chuẩn,
// phải đợi trang chuyển sang "Tờ khai không phải niêm phong" rồi mới lưu PDF chính thức.
func chuaChuanNiemPhong(page string) bool {
	return reLuongXanh.MatchString(page) && reChuaNiem.MatchString(page)
}
