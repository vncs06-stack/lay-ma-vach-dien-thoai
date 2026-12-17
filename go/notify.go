package main

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ---------- Thông báo Windows khi lô vừa thông quan và đã lấy mã vạch ----------

type notifyItem struct{ SoTK, PDF string }

var (
	notMu      sync.Mutex
	notPending []notifyItem
	notTimer   *time.Timer
)

func notifyOn() (bool, bool) {
	setMu.Lock()
	defer setMu.Unlock()
	return settings.Notify, settings.Sound
}

// Gom các lô thông quan trong vài giây thành một thông báo.
func notifyCleared(so, pdf string) {
	if on, _ := notifyOn(); !on {
		return
	}
	notMu.Lock()
	defer notMu.Unlock()
	notPending = append(notPending, notifyItem{so, pdf})
	if notTimer == nil {
		notTimer = time.AfterFunc(6*time.Second, flushNotify)
	}
}

func flushNotify() {
	notMu.Lock()
	items := notPending
	notPending, notTimer = nil, nil
	notMu.Unlock()
	if len(items) == 0 {
		return
	}
	title := "Lô vừa thông quan, đã lấy mã vạch"
	var body, pdf string
	if len(items) == 1 {
		body = "Tờ khai " + items[0].SoTK + " đã thông quan. Bấm để mở mã vạch."
		pdf = items[0].PDF
	} else {
		title = fmt.Sprintf("%d lô vừa thông quan", len(items))
		var ns []string
		for i, it := range items {
			if i == 4 {
				ns = append(ns, fmt.Sprintf("… (+%d)", len(items)-4))
				break
			}
			ns = append(ns, it.SoTK)
		}
		body = "Đã tự lấy mã vạch: " + strings.Join(ns, ", ")
	}
	sendToast(title, body, pdf)
}

func sendToast(title, body, pdf string) {
	_, snd := notifyOn()
	launch := fmt.Sprintf("http://127.0.0.1:%d/", port)
	pdfURL := ""
	if pdf != "" {
		u := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(pdf)}
		pdfURL = u.String()
	}
	if err := showToast(title, body, launch, pdfURL, snd); err != nil {
		logEv("loi", "Không hiện được thông báo Windows: %v", err)
		return
	}
	logEv("he", "Đã gửi thông báo: %s — %s", title, body)
}

func apiNotifyTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	sendToast("Thông báo hoạt động", "Khi lô chưa thông quan vừa thông quan, bạn sẽ thấy thông báo như thế này.", "")
	writeJSON(w, map[string]bool{"ok": true})
}
