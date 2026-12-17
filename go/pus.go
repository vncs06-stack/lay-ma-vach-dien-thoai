package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ---------- Trang dự phòng: pus.customs.gov.vn (Cổng HQ36a, không captcha) ----------
// CHƯA kiểm chứng trên trang thật (môi trường phát triển không vào được host này).
// Vì vậy đọc form và kết quả theo cách phòng thủ; không nhận ra thì báo "chưa đọc được trang dự phòng"
// và lưu HTML thô vào thư mục nhat_ky_trang để chỉnh lại.

var pusURL = envOr("MAVACH_PUS_URL", "https://pus.customs.gov.vn/faces/ContainerBarcode")

const pusName = "pus.customs.gov.vn"

var (
	errPusNet     = errors.New("không truy cập được pus.customs.gov.vn")
	errPusCaptcha = errors.New("trang pus yêu cầu captcha, không dùng được")
	errPusUnrec   = errors.New("chưa đọc được trang dự phòng pus")

	pusMu        sync.Mutex
	pusDownUntil time.Time
)

type pusForm struct {
	Action   string
	Hidden   [][2]string
	Fields   map[string]string // vai trò (mst, so, hq, ngay) -> tên ô
	Submit   [][2]string
	Captcha  bool
	NText    int
	BaseURL  *url.URL
	Cli      *http.Client
	RawHTML  string
	FinalURL string
}

var (
	reInputTag = regexp.MustCompile(`(?is)<input\b[^>]*>`)
	reFormTag  = regexp.MustCompile(`(?is)<form\b([^>]*)>(.*?)</form>`)
	reJSess    = regexp.MustCompile(`(?i);jsessionid=[^?#&"']*`)
)

func attrOf(tag, name string) string {
	re := regexp.MustCompile(`(?is)\b` + name + `\s*=\s*("([^"]*)"|'([^']*)'|([^\s>]+))`)
	m := re.FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	for _, g := range m[2:] {
		if g != "" {
			return html.UnescapeString(g)
		}
	}
	return ""
}

func plain(s string) string {
	return strings.TrimSpace(reSpace.ReplaceAllString(html.UnescapeString(reTag.ReplaceAllString(s, " ")), " "))
}

func newPusClient() *http.Client {
	jar, _ := cookiejar.New(nil) // phiên mới mỗi lần tra, không dùng lại jsessionid cũ
	return &http.Client{Jar: jar, Timeout: client.Timeout, Transport: client.Transport}
}

func pusGet(c *http.Client, u string) (string, *url.URL, int, error) {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36")
	req.Header.Set("Accept-Language", "vi,en;q=0.8")
	resp, err := c.Do(req)
	if err != nil {
		return "", nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 6<<20))
	return string(b), resp.Request.URL, resp.StatusCode, nil
}

// Lấy phiên mới và đọc form: các ô ẩn (ViewState...), 4 ô nhập, nút "Lấy thông tin".
func pusLoadForm() (*pusForm, error) {
	c := newPusClient()
	body, base, status, err := pusGet(c, pusURL)
	if err != nil || status >= 400 {
		return nil, fmt.Errorf("%w (%v, mã %d)", errPusNet, err, status)
	}
	f := &pusForm{BaseURL: base, Cli: c, RawHTML: body, Fields: map[string]string{}, FinalURL: reJSess.ReplaceAllString(base.String(), "")}
	low := strings.ToLower(html.UnescapeString(body))
	if strings.Contains(low, "captcha") || strings.Contains(low, "mã xác nhận") || strings.Contains(low, "mã bảo mật") {
		f.Captcha = true
	}
	var form, attrs string
	best := -1
	for _, m := range reFormTag.FindAllStringSubmatch(body, -1) {
		score := len(reInputTag.FindAllString(m[2], -1))
		if strings.Contains(strings.ToLower(html.UnescapeString(m[2])), "lấy thông tin") {
			score += 1000
		}
		if score > best {
			best, attrs, form = score, m[1], m[2]
		}
	}
	if best < 0 {
		return f, fmt.Errorf("%w: không thấy form nhập liệu", errPusUnrec)
	}
	f.Action = attrOf(attrs, "action")
	type tin struct{ name, label string }
	var texts []tin
	for _, loc := range reInputTag.FindAllStringIndex(form, -1) {
		tag := form[loc[0]:loc[1]]
		typ, name, val := strings.ToLower(attrOf(tag, "type")), attrOf(tag, "name"), attrOf(tag, "value")
		if name == "" {
			continue
		}
		low := strings.ToLower(name + " " + attrOf(tag, "id"))
		if strings.Contains(low, "captcha") {
			f.Captcha = true
		}
		switch typ {
		case "hidden":
			f.Hidden = append(f.Hidden, [2]string{name, val})
		case "submit", "button", "image":
			if strings.Contains(strings.ToLower(val), "lấy thông tin") || strings.Contains(strings.ToLower(val), "lay thong tin") {
				f.Submit = append(f.Submit, [2]string{name, val})
			}
		case "", "text", "date", "tel", "number", "search":
			if strings.Contains(strings.ToLower(tag), "disabled") {
				continue
			}
			label := ""
			if id := attrOf(tag, "id"); id != "" {
				if lm := regexp.MustCompile(`(?is)<label[^>]*\bfor\s*=\s*["']` + regexp.QuoteMeta(id) + `["'][^>]*>(.*?)</label>`).FindStringSubmatch(form); lm != nil {
					label = plain(lm[1])
				}
			}
			if label == "" {
				pre := plain(form[max(0, loc[0]-300):loc[0]])
				if len(pre) > 60 {
					pre = pre[len(pre)-60:]
				}
				label = pre
			}
			texts = append(texts, tin{name, strings.ToLower(label)})
			if val != "" {
				f.Hidden = append(f.Hidden, [2]string{name, val}) // giá trị mặc định (nếu có); sẽ bị ghi đè khi gửi
			}
		}
	}
	f.NText = len(texts)
	roles := []struct{ role, key string }{{"mst", "doanh nghiệp"}, {"so", "số tờ khai"}, {"hq", "hải quan"}, {"ngay", "ngày"}}
	for _, t := range texts {
		for _, r := range roles {
			if f.Fields[r.role] == "" && strings.Contains(t.label, r.key) {
				f.Fields[r.role] = t.name
				break
			}
		}
	}
	if len(f.Fields) < 4 && len(texts) >= 4 { // không đọc được nhãn: theo thứ tự trên form
		for i, r := range roles {
			f.Fields[r.role] = texts[i].name
		}
	}
	// nút gửi dạng liên kết/nút khác (Trinidad/ADF): lấy tham số trong onclick nếu có
	if len(f.Submit) == 0 {
		for _, m := range regexp.MustCompile(`(?is)<(?:a|button)\b([^>]*)>(.*?)</(?:a|button)>`).FindAllStringSubmatch(form, -1) {
			if !strings.Contains(strings.ToLower(plain(m[2])), "lấy thông tin") {
				continue
			}
			if n := attrOf(m[1], "name"); n != "" {
				f.Submit = append(f.Submit, [2]string{n, attrOf(m[1], "value")})
			}
			if oc := attrOf(m[1], "onclick"); oc != "" {
				for _, kv := range regexp.MustCompile(`'([\w.:\-]+)'\s*:\s*'([^']*)'`).FindAllStringSubmatch(oc, -1) {
					f.Submit = append(f.Submit, [2]string{kv[1], kv[2]})
				}
			}
		}
	}
	for _, r := range roles {
		if f.Fields[r.role] == "" {
			return f, fmt.Errorf("%w: form không có đủ 4 ô (thiếu %s)", errPusUnrec, r.role)
		}
	}
	return f, nil
}

func hideSess(u string) string { return reJSess.ReplaceAllString(u, "") }

type pusResult struct {
	Doc                *pdfDoc
	HTML               string
	TrangThai, Luong   string
	Msg                string // thông báo của trang khi không có bản kê
	NotFound, AlreadyQ bool
}

// Tra một tờ khai với một mã HQ. Chỉ gửi đúng 4 ô của tờ khai này.
func pusLookup(tk ToKhai, hq string) (*pusResult, error) {
	pusMu.Lock()
	down := time.Now().Before(pusDownUntil)
	pusMu.Unlock()
	if down {
		return nil, errPusNet
	}
	gate()
	f, err := pusLoadForm()
	if err != nil {
		if errors.Is(err, errPusNet) {
			pusMu.Lock()
			pusDownUntil = time.Now().Add(5 * time.Minute)
			pusMu.Unlock()
			logEv("loi", "Trang dự phòng pus: %v", err)
		} else {
			dumpPage("pus_form_"+tk.SoTK, f)
			logEv("loi", "Trang dự phòng pus: %v (đã lưu HTML vào thư mục nhat_ky_trang)", err)
		}
		return nil, err
	}
	if f.Captcha {
		logEv("loi", "Trang dự phòng pus có captcha — bỏ qua (công cụ không vượt captcha)")
		return nil, errPusCaptcha
	}
	ngay := tk.NgayISO
	if p := strings.Split(tk.NgayISO, "-"); len(p) == 3 {
		ngay = p[2] + "/" + p[1] + "/" + p[0]
	}
	vals := url.Values{}
	for _, h := range f.Hidden {
		vals.Set(h[0], h[1])
	}
	vals.Set(f.Fields["mst"], onlyDigits(tk.MST))
	vals.Set(f.Fields["so"], tk.SoTK)
	vals.Set(f.Fields["hq"], hq)
	vals.Set(f.Fields["ngay"], ngay)
	for _, s := range f.Submit {
		vals.Set(s[0], s[1])
	}
	act := f.BaseURL
	if f.Action != "" {
		if u, e := f.BaseURL.Parse(f.Action); e == nil {
			act = u
		}
	}
	var sent []string
	for k, v := range vals {
		x := v[0]
		if strings.Contains(strings.ToLower(k), "viewstate") || len(x) > 60 {
			x = fmt.Sprintf("<%d ký tự>", len(x))
		}
		sent = append(sent, k+"="+x)
	}
	sort.Strings(sent)
	req, _ := http.NewRequest("POST", act.String(), strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36")
	req.Header.Set("Referer", f.BaseURL.String())
	req.Header.Set("Origin", f.BaseURL.Scheme+"://"+f.BaseURL.Host)
	resp, err := f.Cli.Do(req)
	if err != nil {
		logEv("loi", "Trang dự phòng pus: gửi form lỗi: %v", err)
		return nil, fmt.Errorf("%w (%v)", errPusNet, err)
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 6<<20))
	resp.Body.Close()
	body := string(b)
	logEv("he", "Trang dự phòng pus: đã gửi [%s] tới %s → mã %d, %d byte, về %s", strings.Join(sent, " "), hideSess(act.String()), resp.StatusCode, len(body), hideSess(resp.Request.URL.String()))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%w (mã %d)", errPusNet, resp.StatusCode)
	}
	res, err := parsePus(body, resp.Request.URL, f.Cli, tk)
	if err != nil {
		dumpPage("pus_"+tk.SoTK, &pusForm{RawHTML: body})
		logEv("loi", "Trang dự phòng pus: %v (đã lưu HTML vào thư mục nhat_ky_trang)", err)
		return nil, err
	}
	return res, nil
}

// Lưu HTML thô để người làm công cụ chỉnh lại khi trang dự phòng đổi cách trả kết quả.
func dumpPage(name string, f *pusForm) {
	dir := filepath.Join(baseDir, "nhat_ky_trang")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, fmt.Sprintf("%s_%s.html", name, time.Now().Format("20060102_150405")))
	os.WriteFile(p, []byte(f.RawHTML), 0o644)
	ents, _ := os.ReadDir(dir)
	if len(ents) > 20 { // giữ 20 file mới nhất
		for _, e := range ents[:len(ents)-20] {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

var (
	reImgTag   = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	reItemHead = regexp.MustCompile(`(?:^|\s)([1-9])\.\s+([A-Za-zÀ-ỹ][^:\n]{1,48}):`)
)

// Tải các ảnh không nhúng sẵn (đường dẫn tương đối) và nhúng vào trang để dùng chung bộ đọc bảng.
func inlineImages(body string, base *url.URL, c *http.Client) string {
	n := 0
	return reImgTag.ReplaceAllStringFunc(body, func(tag string) string {
		src := attrOf(tag, "src")
		if src == "" || strings.HasPrefix(src, "data:") || n >= 40 {
			return tag
		}
		low := strings.ToLower(src)
		if strings.Contains(low, "logo") || strings.Contains(low, "banner") || strings.HasSuffix(low, ".gif") && strings.Contains(low, "icon") {
			return tag
		}
		u, err := base.Parse(src)
		if err != nil {
			return tag
		}
		n++
		resp, err := c.Get(u.String())
		if err != nil {
			return tag
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
		resp.Body.Close()
		t := imgType(b)
		if resp.StatusCode != 200 || t == "" {
			return tag
		}
		mime := map[string]string{"PNG": "png", "JPG": "jpeg", "GIF": "gif"}[t]
		return strings.Replace(tag, src, "data:image/"+mime+";base64,"+base64.StdEncoding.EncodeToString(b), 1)
	})
}

// Đọc kết quả của pus. Trả lỗi errPusUnrec nếu không chắc chắn đây là bản kê của đúng tờ khai.
func parsePus(body string, base *url.URL, c *http.Client, tk ToKhai) (*pusResult, error) {
	t := text(body)
	low := strings.ToLower(t)
	if strings.Contains(low, "captcha") || strings.Contains(low, "mã xác nhận") {
		return nil, errPusCaptcha
	}
	hasSo := strings.Contains(strings.ReplaceAll(t, " ", ""), tk.SoTK)
	hasList := strings.Contains(low, "danh sách container") || strings.Contains(low, "danh sách hàng hóa") || strings.Contains(low, "đủ điều kiện qua khu vực giám sát")
	// kết quả có bản kê: phải thấy đúng số tờ khai ở mục "Số tờ khai" và có ảnh mã vạch
	if hasSo && hasList && strings.Contains(low, "số tờ khai") && strings.Contains(low, "trạng thái tờ khai") {
		body = inlineImages(body, base, c)
		doc, err := pusDoc(body, t, tk)
		if err != nil {
			return nil, err
		}
		res := &pusResult{Doc: doc, HTML: body}
		for _, it := range doc.Items {
			l := strings.ToLower(it.label)
			if strings.Contains(l, "trạng thái tờ khai") {
				res.TrangThai = it.val
			}
			if strings.Contains(l, "luồng") {
				res.Luong = it.val
			}
		}
		return res, nil
	}
	// không có bản kê: lấy thông báo của trang
	msg := t
	if i := strings.Index(msg, "Lấy thông tin"); i >= 0 {
		msg = msg[i+len("Lấy thông tin"):]
	}
	for _, cut := range []string{"Sitemap", "Bản quyền"} {
		if i := strings.Index(msg, cut); i > 0 {
			msg = msg[:i]
		}
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 250 {
		msg = msg[:250]
	}
	l := strings.ToLower(msg)
	res := &pusResult{Msg: msg}
	switch {
	case strings.Contains(l, "giám sát xác nhận") || strings.Contains(l, "không có danh sách container chờ"):
		res.AlreadyQ = true
		return res, nil
	case strings.Contains(l, "không tồn tại") || strings.Contains(l, "không tìm thấy") || strings.Contains(l, "không có dữ liệu") || strings.Contains(l, "không có thông tin"):
		res.NotFound = true
		return res, nil
	}
	return nil, fmt.Errorf("%w: không nhận ra nội dung trả về (%.80s)", errPusUnrec, msg)
}

func pusDoc(body, t string, tk ToKhai) (*pdfDoc, error) {
	d := &pdfDoc{Source: pusName}
	// các mục "N. Nhãn: giá trị" theo thứ tự số
	start := strings.Index(t, "1. ")
	if i := strings.Index(t, "Chi cục hải quan giám sát"); i > 0 {
		start = strings.LastIndex(t[:i], "1.")
		if start < 0 {
			start = i
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("%w: không thấy các mục 1-9", errPusUnrec)
	}
	seg := t[start:]
	end := len(seg)
	for _, stop := range []string{" STT ", "SỐ HIỆU", "SỐ LƯỢNG HÀNG", "Ghi chú:"} {
		if i := strings.Index(seg, stop); i > 0 && i < end {
			end = i
		}
	}
	seg = seg[:end]
	locs := reItemHead.FindAllStringSubmatchIndex(seg, -1)
	byNum := map[string]item{}
	for k, m := range locs {
		num := seg[m[2]:m[3]]
		label := strings.TrimSpace(seg[m[2]:m[3]]) + ". " + strings.TrimSpace(seg[m[4]:m[5]]) + ":"
		vEnd := len(seg)
		if k+1 < len(locs) {
			vEnd = locs[k+1][0]
		}
		if _, dup := byNum[num]; !dup {
			byNum[num] = item{label: label, val: strings.TrimSpace(seg[m[1]:vEnd])}
		}
	}
	if len(byNum) < 3 {
		return nil, fmt.Errorf("%w: chỉ đọc được %d mục", errPusUnrec, len(byNum))
	}
	if so := strings.ReplaceAll(byNum["4"].val, " ", ""); so != "" && so != tk.SoTK {
		return nil, fmt.Errorf("%w: số tờ khai trong kết quả (%s) khác tờ khai đang tra (%s)", errPusUnrec, so, tk.SoTK)
	}
	for _, n := range []string{"1", "2"} {
		if it, ok := byNum[n]; ok {
			d.Items = append(d.Items, it)
		}
	}
	for _, n := range []string{"3", "4", "5"} {
		if it, ok := byNum[n]; ok {
			d.Items = append(d.Items, it)
		}
		r := map[string]string{"3": "6", "4": "7", "5": "8"}[n]
		if it, ok := byNum[r]; ok {
			it.pair = true
			d.Items = append(d.Items, it)
		}
	}
	if it, ok := byNum["9"]; ok {
		d.Items = append(d.Items, it)
	}
	// tiêu đề, cơ quan, ngày
	hasCont := strings.Contains(strings.ToUpper(t), "DANH SÁCH CONTAINER")
	if hasCont {
		d.Title = []string{"DANH SÁCH CONTAINER", "ĐỦ ĐIỀU KIỆN QUA KHU VỰC GIÁM SÁT HẢI QUAN"}
	} else {
		d.Title = []string{"DANH SÁCH HÀNG HÓA", "ĐỦ ĐIỀU KIỆN QUA KHU VỰC GIÁM SÁT HẢI QUAN"}
	}
	if m := regexp.MustCompile(`Tờ khai (?:không )?phải niêm phong|Tờ khai niêm phong`).FindString(t); m != "" {
		d.Title = append(d.Title, m)
	}
	if m := regexp.MustCompile(`Chi cục Hải quan khu vực [IVX\d]+`).FindString(t); m != "" {
		d.Cuc = m
	}
	if m := regexp.MustCompile(`Chi cục Hải quan khu vực [IVX\d]+\s+(Hải quan [^\d]{2,40}?)\s+Ngày \d`).FindStringSubmatch(t); m != nil {
		d.ChiCuc = strings.TrimSpace(m[1])
	}
	if m := regexp.MustCompile(`Ngày \d{1,2} tháng \d{1,2} năm \d{4}`).FindString(t); m != "" {
		d.NgayTren = m
	} else {
		n := time.Now()
		d.NgayTren = fmt.Sprintf("Ngày %d tháng %d năm %d", n.Day(), int(n.Month()), n.Year())
	}
	if m := regexp.MustCompile(`Kết xuất dữ liệu lúc:?\s*(\d{2}/\d{2}/\d{4}\s+\d{1,2}:\d{2}(?::\d{2})?\s*(?:AM|PM)?)`).FindStringSubmatch(t); m != nil {
		d.Footer = "Kết xuất dữ liệu lúc: " + m[1]
	} else {
		d.Footer = "Kết xuất dữ liệu lúc: " + time.Now().Format("02/01/2006 03:04 PM")
	}
	// bảng chứa mã vạch
	var bestGrid [][]gcell
	var bestHead []bool
	bestImgs := -1
	for _, m := range regexp.MustCompile(`(?is)<table\b[^>]*>.*?</table>`).FindAllString(body, -1) {
		tl := strings.ToLower(plain(m))
		if !(strings.Contains(tl, "container") || strings.Contains(tl, "mã vạch") || strings.Contains(tl, "số lượng hàng")) {
			continue
		}
		if strings.Contains(tl, "trạng thái tờ khai") { // bảng bao ngoài cả trang
			continue
		}
		g, h := parseGrid(m)
		imgs := 0
		for _, r := range g {
			for _, c := range r {
				imgs += len(c.imgs)
			}
		}
		if len(g) >= 2 && imgs > bestImgs {
			bestGrid, bestHead, bestImgs = g, h, imgs
		}
	}
	if len(bestGrid) > 0 {
		d.Grid, d.Head = bestGrid, bestHead
		// bảng thiếu dòng tiêu đề <th>: coi dòng đầu là tiêu đề
		any := false
		for _, h := range d.Head {
			any = any || h
		}
		if !any {
			d.Head[0] = true
		}
	}
	if bestImgs <= 0 {
		// hàng không container: mã vạch 128 ngoài bảng
		for _, tag := range reImgTag.FindAllString(body, -1) {
			if strings.Contains(strings.ToLower(tag), "barcode") {
				if m := reGridImg.FindStringSubmatch(tag); m != nil {
					d.HdrImg, _ = base64.StdEncoding.DecodeString(m[1])
				}
			}
		}
		if imgType(d.HdrImg) == "" {
			return nil, fmt.Errorf("%w: không thấy ảnh mã vạch trong kết quả", errPusUnrec)
		}
	}
	// ghi chú
	if i := strings.Index(body, "Ghi chú"); i >= 0 {
		seg := body[i:]
		if j := strings.Index(seg, "Kết xuất"); j > 0 {
			seg = seg[:j]
		}
		d.Notes = splitBR(seg)
	}
	return d, nil
}

// Kiểm tra form (không gửi dữ liệu tờ khai nào): nút "Thử trang pus" trên giao diện.
func pusSelfTest() map[string]any {
	f, err := pusLoadForm()
	out := map[string]any{"url": hideSess(pusURL)}
	if f != nil {
		out["captcha"] = f.Captcha
		out["textInputs"] = f.NText
		out["fields"] = f.Fields
		out["finalURL"] = f.FinalURL
	}
	switch {
	case err != nil && errors.Is(err, errPusNet):
		out["ok"], out["msg"] = false, "Không kết nối được tới "+pusName+": "+err.Error()
	case f != nil && f.Captcha:
		out["ok"], out["msg"] = false, "Trang pus có captcha — công cụ không vượt captcha nên không dùng được."
	case err != nil:
		out["ok"], out["msg"] = false, "Mở được trang nhưng chưa đọc được form: "+err.Error()
	default:
		out["ok"], out["msg"] = true, "Trang pus mở được, không thấy captcha, đọc được 4 ô nhập."
	}
	logEv("he", "Thử trang dự phòng pus: %v — %v", out["ok"], out["msg"])
	return out
}
