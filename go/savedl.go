package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var saveMu sync.Mutex

func defaultSaveDir() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		h = baseDir
	}
	return filepath.Join(h, "Downloads", "MaVach_TaiVe")
}

func fixedSaveDir(s Settings) string {
	if s.SaveFixed != "" {
		return s.SaveFixed
	}
	return defaultSaveDir()
}

// Chọn thư mục tải về mặc định (một lần).
func apiSetSaveDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if !saveMu.TryLock() {
		writeJSON(w, map[string]any{"ok": false, "msg": "Đang mở hộp chọn thư mục, hãy chọn xong trước."})
		return
	}
	defer saveMu.Unlock()
	s, _ := getSettings()
	dir, cancelled, err := pickFolder(fixedSaveDir(s), "Chọn thư mục tải về mặc định")
	if cancelled {
		writeJSON(w, map[string]any{"ok": false, "msg": "Đã hủy."})
		return
	}
	if err != nil || dir == "" {
		writeJSON(w, map[string]any{"ok": false, "msg": "Không mở được hộp chọn thư mục."})
		return
	}
	setMu.Lock()
	settings.SaveFixed = dir
	b, _ := json.MarshalIndent(settings, "", "  ")
	os.WriteFile(settingsPath(), b, 0o644)
	setMu.Unlock()
	writeJSON(w, map[string]any{"ok": true, "msg": "Thư mục tải về mặc định: " + dir, "dir": dir})
}

func rememberSaveDir(d string) {
	setMu.Lock()
	settings.SaveDir = d
	rec := []string{d}
	for _, x := range settings.SaveRecent {
		if !strings.EqualFold(x, d) && len(rec) < 6 {
			rec = append(rec, x)
		}
	}
	settings.SaveRecent = rec
	b, _ := json.MarshalIndent(settings, "", "  ")
	os.WriteFile(settingsPath(), b, 0o644)
	setMu.Unlock()
}

func copyFileAtomic(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst+".tmp", b, 0o644); err != nil {
		return err
	}
	return os.Rename(dst+".tmp", dst)
}

func uniqueFile(p string) string {
	if !fileExists(p) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 2; i < 1000; i++ {
		c := fmt.Sprintf("%s_%d%s", base, i, ext)
		if !fileExists(c) {
			return c
		}
	}
	return p
}

// Lưu các PDF đã chọn vào một thư mục do người dùng chọn bằng hộp thoại của Windows (phía app, không qua trình duyệt).
// Không chọn được hộp thoại thì lưu vào Downloads\MaVach_TaiVe. zip=1: gộp thành một file .zip.
func apiSaveTo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	var have, missing []string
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
		if fileExists(filepath.Join(outDir, so+".pdf")) {
			have = append(have, so)
		} else {
			missing = append(missing, so)
		}
	}
	total := len(have) + len(missing)
	if total == 0 {
		http.Error(w, "chưa chọn tờ khai nào", 400)
		return
	}
	if len(have) == 0 {
		writeJSON(w, map[string]any{"ok": false, "msg": "Các lô đã chọn chưa có file PDF", "saved": 0, "total": total, "missing": missing})
		return
	}
	if !saveMu.TryLock() {
		writeJSON(w, map[string]any{"ok": false, "msg": "Đang mở hộp chọn thư mục, hãy chọn xong hoặc đóng hộp thoại đó trước.", "saved": 0, "total": total})
		return
	}
	defer saveMu.Unlock()
	zipMode := r.URL.Query().Get("zip") == "1"
	kind := r.URL.Query().Get("kind")
	setMu.Lock()
	start := settings.SaveKinds[kind]
	if start == "" {
		start = settings.SaveDir
	}
	setMu.Unlock()
	desc := fmt.Sprintf("Chọn thư mục để lưu %d file PDF mã vạch", len(have))
	if zipMode {
		desc = "Chọn thư mục để lưu file .zip chứa " + fmt.Sprint(len(have)) + " PDF mã vạch"
	}
	note := ""
	var dir string
	q := r.URL.Query()
	if q.Get("dir") != "" { // thư mục chọn từ danh sách gần đây hoặc dán đường dẫn
		dir = filepath.Clean(strings.Trim(strings.TrimSpace(q.Get("dir")), "\""))
		if !filepath.IsAbs(dir) {
			writeJSON(w, map[string]any{"ok": false, "msg": "Đường dẫn thư mục không hợp lệ (cần dạng đầy đủ, ví dụ D:\\MaVach)"})
			return
		}
	} else {
		d2, cancelled, err := pickFolder(start, desc)
		if cancelled {
			writeJSON(w, map[string]any{"ok": false, "cancel": true, "msg": "Đã hủy, chưa lưu file nào."})
			return
		}
		dir = d2
		if err != nil || dir == "" {
			dir = defaultSaveDir()
			note = " (không mở được hộp chọn thư mục nên lưu vào thư mục mặc định)"
			logEv("he", "Không mở được hộp chọn thư mục (%v), lưu vào %s", err, dir)
		}
	}
	base := dir
	if sub := cleanSub(r.URL.Query().Get("sub")); sub != "" { // thư mục con do người dùng chủ động bật
		dir = filepath.Join(dir, sub)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeJSON(w, map[string]any{"ok": false, "msg": "Không tạo được thư mục " + dir + ": " + err.Error(), "saved": 0, "total": total, "missing": append(missing, have...)})
		return
	}
	saved := 0
	var failed []string
	file := ""
	if zipMode {
		file = uniqueFile(filepath.Join(dir, "MaVach_"+time.Now().Format("2006-01-02")+".zip"))
		f, err := os.Create(file)
		if err == nil {
			zw := zip.NewWriter(f)
			for _, so := range have {
				b, e := os.ReadFile(filepath.Join(outDir, so+".pdf"))
				if e == nil {
					var fw interface{ Write([]byte) (int, error) }
					fw, e = zw.Create(so + ".pdf")
					if e == nil {
						_, e = fw.Write(b)
					}
				}
				if e != nil {
					failed = append(failed, so)
				} else {
					saved++
				}
			}
			if e := zw.Close(); e != nil {
				err = e
			}
			if e := f.Close(); e != nil && err == nil {
				err = e
			}
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "msg": "Không ghi được file zip vào " + dir + ": " + err.Error(), "saved": 0, "total": total})
			return
		}
	} else {
		for _, so := range have {
			if e := copyFileAtomic(filepath.Join(outDir, so+".pdf"), filepath.Join(dir, so+".pdf")); e != nil {
				failed = append(failed, so)
			} else {
				saved++
			}
		}
	}
	rememberSaveDir(base)
	setMu.Lock()
	if settings.SaveKinds == nil {
		settings.SaveKinds = map[string]string{}
	}
	if kind != "" {
		settings.SaveKinds[kind] = base
	}
	b0, _ := json.MarshalIndent(settings, "", "  ")
	os.WriteFile(settingsPath(), b0, 0o644)
	setMu.Unlock()
	missing = append(missing, failed...)
	logEv("he", "Đã lưu %d/%d file PDF vào %s", saved, total, dir)
	msg := fmt.Sprintf("Đã lưu %d/%d file PDF vào %s%s", saved, total, dir, note)
	if file != "" {
		msg += " (file " + filepath.Base(file) + ")"
	}
	if len(missing) > 0 {
		msg += ". Thiếu: " + strings.Join(missing, ", ")
	}
	if base != dir {
		rel, _ := filepath.Rel(base, dir)
		msg += " (thư mục con " + rel + ")"
	}
	if saved > 0 {
		openPath(dir)
	}
	writeJSON(w, map[string]any{"ok": saved > 0, "msg": msg, "dir": dir, "base": base, "saved": saved, "total": total, "missing": missing, "file": file})
}

func dnFolder(so string) string {
	name := ""
	mu.Lock()
	for _, j := range jobs {
		if j.TK.SoTK == so && j.TK.TenDN != "" {
			name = j.TK.TenDN
		}
	}
	mu.Unlock()
	name = strings.TrimSpace(sanitize(name))
	if r := []rune(name); len(r) > 50 {
		name = string(r[:50])
	}
	name = strings.Trim(name, " .")
	if name == "" {
		name = "Khong_ro_doanh_nghiep"
	}
	return name
}

// Ghim / bỏ ghim thư mục hay dùng (add=, remove=).
func apiSavePin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	setMu.Lock()
	if v := r.URL.Query().Get("add"); v != "" && filepath.IsAbs(v) {
		dup := false
		for _, x := range settings.SavePinned {
			dup = dup || strings.EqualFold(x, v)
		}
		if !dup && len(settings.SavePinned) < 8 {
			settings.SavePinned = append(settings.SavePinned, filepath.Clean(v))
		}
	}
	if v := r.URL.Query().Get("remove"); v != "" {
		var keep []string
		for _, x := range settings.SavePinned {
			if !strings.EqualFold(x, v) {
				keep = append(keep, x)
			}
		}
		settings.SavePinned = keep
	}
	b, _ := json.MarshalIndent(settings, "", "  ")
	os.WriteFile(settingsPath(), b, 0o644)
	setMu.Unlock()
	writeJSON(w, map[string]bool{"ok": true})
}

// Các đích thường dùng có sẵn trên máy.
func quickDirs() map[string]string {
	h, _ := os.UserHomeDir()
	out := map[string]string{}
	for k, names := range map[string][]string{"desktop": {"Desktop", "OneDrive\\Desktop"}, "downloads": {"Downloads", "Tải xuống"}, "documents": {"Documents", "OneDrive\\Documents", "Tài liệu"}} {
		for _, n := range names {
			p := filepath.Join(h, filepath.FromSlash(strings.ReplaceAll(n, "\\", "/")))
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				out[k] = p
				break
			}
		}
	}
	return out
}

// Tên thư mục con: {ngay} = ngày hôm nay; bỏ ký tự cấm, không cho đi lên thư mục cha.
func cleanSub(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "{ngay}", time.Now().Format("2006-01-02"))
	var parts []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		p = strings.Trim(sanitize(strings.TrimSpace(p)), " .")
		if p != "" && p != ".." {
			parts = append(parts, p)
		}
	}
	if len(parts) > 3 {
		parts = parts[:3]
	}
	return filepath.Join(parts...)
}
