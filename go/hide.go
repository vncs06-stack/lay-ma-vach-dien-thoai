package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ---------- Ẩn lô cũ khỏi bảng (không xóa PDF, không xóa dòng trong file lịch sử) ----------

func hiddenPath() string { return filepath.Join(baseDir, "lo_da_an.json") }

func saveHidden() { // gọi khi đang giữ mu
	var list []string
	for _, j := range jobs {
		if j.Hidden && j.TK.SoTK != "" {
			list = append(list, j.TK.SoTK)
		}
	}
	if len(list) == 0 {
		os.Remove(hiddenPath())
		return
	}
	b, _ := json.Marshal(list)
	os.WriteFile(hiddenPath(), b, 0o644)
}

func loadHidden() {
	b, err := os.ReadFile(hiddenPath())
	if err != nil {
		return
	}
	var list []string
	if json.Unmarshal(b, &list) != nil {
		return
	}
	set := map[string]bool{}
	for _, s := range list {
		set[s] = true
	}
	mu.Lock()
	for _, j := range jobs {
		if set[j.TK.SoTK] {
			j.Hidden = true
		}
	}
	mu.Unlock()
}

// ngày xử lý của một lô (yyyymmdd); không rõ thì coi là hôm nay
func jobDay(j *Job) string {
	s := strings.TrimSpace(j.Stamp)
	if len(s) >= 10 && s[2] == '/' && s[5] == '/' {
		return s[6:10] + s[3:5] + s[0:2]
	}
	return time.Now().Format("20060102")
}

// POST /api/hide?upto=yyyy-mm-dd[&preview=1]  ẩn mọi lô đã xong có ngày xử lý <= upto
// POST /api/hide?show=1                       hiện lại tất cả lô đã ẩn
func apiHide(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	q := r.URL.Query()
	mu.Lock()
	defer mu.Unlock()
	if q.Get("show") != "" {
		n := 0
		for _, j := range jobs {
			if j.Hidden {
				j.Hidden = false
				n++
			}
		}
		saveHidden()
		logEv("he", "Hiện lại %d lô đã ẩn", n)
		writeJSON(w, map[string]int{"count": n})
		return
	}
	if so := q.Get("so"); so != "" { // ẩn các lô được chọn
		set := map[string]bool{}
		for _, x := range strings.Split(so, ",") {
			set[strings.TrimSpace(x)] = true
		}
		n := 0
		for _, j := range jobs {
			if set[j.TK.SoTK] && j.TK.SoTK != "" && !j.Hidden && j.Loai != "CHO" && j.Loai != "DANG" {
				j.Hidden = true
				n++
			}
		}
		saveHidden()
		logEv("he", "Ẩn %d lô đã chọn (không xóa PDF và lịch sử)", n)
		writeJSON(w, map[string]int{"count": n})
		return
	}
	upto := strings.ReplaceAll(q.Get("upto"), "-", "")
	if len(upto) != 8 {
		http.Error(w, "Chọn ngày để ẩn", 400)
		return
	}
	n := 0
	for _, j := range jobs {
		if j.Hidden || j.Loai == "CHO" || j.Loai == "DANG" || jobDay(j) > upto {
			continue
		}
		n++
		if q.Get("preview") == "" {
			j.Hidden = true
		}
	}
	if q.Get("preview") == "" {
		saveHidden()
		logEv("he", "Ẩn %d lô xử lý đến hết ngày %s (không xóa PDF và lịch sử)", n, q.Get("upto"))
	}
	writeJSON(w, map[string]int{"count": n})
}
