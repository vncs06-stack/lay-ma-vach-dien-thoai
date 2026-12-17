//go:build js

package main

// Bản chạy trong trình duyệt điện thoại (WebAssembly). Giao diện là web/app.js; Go chỉ lo:
// đọc file tờ khai (Excel/PDF/zip/7z), tra taichinhcong qua trạm chuyển tiếp, vẽ PDF mã vạch.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall/js"
	"time"
)

type mItem struct {
	Name string `json:"name"`
	TK   ToKhai `json:"tk"`
	Err  string `json:"err"`
}

type mIntake struct {
	Items   []mItem    `json:"items"`
	Skipped []skipInfo `json:"skipped"`
	Zips    []skipInfo `json:"zips"`
}

var (
	pagesMu sync.Mutex
	pages   = map[string]string{}
)

func jsBytes(v js.Value) []byte {
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func jsPromise(fn func() (any, error)) js.Value {
	h := js.FuncOf(func(this js.Value, a []js.Value) any {
		resolve, reject := a[0], a[1]
		go func() {
			defer func() {
				if r := recover(); r != nil {
					reject.Invoke(js.Global().Get("Error").New(fmt.Sprint("lỗi trong app: ", r)))
				}
			}()
			v, err := fn()
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(h)
}

func mobileIntake(files []inItem) mIntake {
	res := intakeResult{}
	var excel []inItem
	var budget int64
	for _, it := range files {
		expandItem(it, 0, &res, &excel, &budget)
	}
	out := mIntake{Items: []mItem{}, Skipped: res.Skipped, Zips: res.Zips}
	if out.Skipped == nil {
		out.Skipped = []skipInfo{}
	}
	if out.Zips == nil {
		out.Zips = []skipInfo{}
	}
	seen := map[string]string{}
	for i, it := range excel {
		base := path.Base(strings.ReplaceAll(it.Name, "\\", "/"))
		p := filepath.Join(doneDir, fmt.Sprintf("%d_%s", i, sanitize(base)))
		var tk ToKhai
		var err error
		if werr := os.WriteFile(p, it.Data, 0o644); werr != nil {
			err = werr
		} else {
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("không đọc được file (%v)", r)
					}
				}()
				tk, err = docToKhai(p)
			}()
			os.Remove(p)
		}
		tk.File = base
		if err != nil && strings.Contains(err.Error(), "bản kê mã vạch") {
			out.Skipped = append(out.Skipped, skipInfo{it.Name, "đây là bản kê mã vạch (kết quả), không phải tờ khai"})
			continue
		}
		if err != nil && strings.Contains(err.Error(), "Thông báo nộp phí") {
			out.Skipped = append(out.Skipped, skipInfo{it.Name, "đây là Thông báo nộp phí (mẫu 01/TBNP), không phải tờ khai, không nhận"})
			continue
		}
		if strings.Contains(it.Name, " › ") { // trong zip/7z: chỉ nhận tờ khai thông quan (TKTQ)
			if err != nil {
				out.Skipped = append(out.Skipped, skipInfo{it.Name, "không phải tờ khai thông quan (TKTQ) đọc được, bỏ qua: " + friendlyReadErr(err)})
				continue
			}
			if !tk.LaTKTQ {
				out.Skipped = append(out.Skipped, skipInfo{it.Name, "không phải tờ khai thông quan (TKTQ), bỏ qua"})
				continue
			}
		}
		if err == nil && tk.SoTK != "" {
			if prev, ok := seen[tk.SoTK]; ok {
				out.Skipped = append(out.Skipped, skipInfo{it.Name, "trùng số tờ khai " + tk.SoTK + " với file " + prev + " (cùng một lô, chỉ lấy một lần)"})
				continue
			}
			seen[tk.SoTK] = it.Name
		}
		m := mItem{Name: it.Name, TK: tk}
		if err != nil {
			m.Err = "Không đọc được file tờ khai: " + friendlyReadErr(err)
		}
		out.Items = append(out.Items, m)
	}
	return out
}

// Tra một lô. Đầu vào: JSON {tk, maHQ, soGoc, trangThai}. Đầu ra: {job, pdf (Uint8Array|null), page}.
func mobileProcess(in string) (any, error) {
	var j Job
	if err := json.Unmarshal([]byte(in), &j); err != nil {
		return nil, err
	}
	if j.TK.SoTK == "" || j.TK.MST == "" || j.TK.NgayISO == "" {
		var miss []string
		if j.TK.SoTK == "" {
			miss = append(miss, "số tờ khai")
		}
		if j.TK.MST == "" {
			miss = append(miss, "mã số thuế")
		}
		if j.TK.NgayISO == "" {
			miss = append(miss, "ngày tờ khai")
		}
		j.Loai, j.ChiTiet = "LOI", "Thiếu "+strings.Join(miss, ", ")+". Bấm Sửa để nhập rồi Tra lại."
		b, _ := json.Marshal(j)
		return map[string]any{"job": string(b)}, nil
	}
	j.Path = "-"
	r := process(j)
	r.Stamp = time.Now().Format("02/01/2006 15:04")
	out := map[string]any{}
	if r.PDF != "" {
		if b, err := os.ReadFile(r.PDF); err == nil {
			u := js.Global().Get("Uint8Array").New(len(b))
			js.CopyBytesToJS(u, b)
			out["pdf"] = u
		}
		os.Remove(r.PDF)
		r.PDF = r.TK.SoTK + ".pdf"
	}
	pagesMu.Lock()
	if p, ok := pages[r.TK.SoTK]; ok {
		out["page"] = p
		delete(pages, r.TK.SoTK)
	}
	pagesMu.Unlock()
	b, _ := json.Marshal(r)
	out["job"] = string(b)
	return out, nil
}

func main() {
	baseDir = "/mv"
	outDir = "/mv/out"
	doneDir = "/mv/in"
	os.MkdirAll(outDir, 0o755)
	os.MkdirAll(doneDir, 0o755)
	settings.PdfKieu = "tuve"
	settings.Pus = false
	settings.AutoOn = false
	settings.Notify = false
	client = &http.Client{Timeout: 60 * time.Second}
	pageHook = func(so, page string) {
		pagesMu.Lock()
		pages[so] = printableHTML(page)
		pagesMu.Unlock()
	}
	mv := js.Global().Get("Object").New()
	mv.Set("version", version+"-m")
	mv.Set("init", js.FuncOf(func(this js.Value, a []js.Value) any {
		siteURL = a[0].String()
		lookupURL = siteURL + "Home/MaVachKVGS"
		dvhqURL = siteURL + "Ma_DVHQ_01072025.html"
		var learnedJS, overJS string
		if len(a) > 1 && a[1].Truthy() {
			learnedJS = a[1].String()
		}
		if len(a) > 2 && a[2].Truthy() {
			overJS = a[2].String()
		}
		// thao tác file trong WebAssembly phải chạy ngoài hàm gọi từ JS (nếu không sẽ treo)
		return jsPromise(func() (any, error) {
			if learnedJS != "" {
				os.WriteFile(learnedPath(), []byte(learnedJS), 0o644)
			}
			if overJS != "" {
				os.WriteFile(filepath.Join(baseDir, overrideTxt), []byte(overJS), 0o644)
			}
			loadMaHQ()
			return nil, nil
		})
	}))
	mv.Set("intake", js.FuncOf(func(this js.Value, a []js.Value) any {
		arr := a[0]
		var items []inItem
		for i := 0; i < arr.Length(); i++ {
			f := arr.Index(i)
			items = append(items, inItem{Name: f.Get("name").String(), Data: jsBytes(f.Get("data"))})
		}
		return jsPromise(func() (any, error) {
			b, err := json.Marshal(mobileIntake(items))
			return string(b), err
		})
	}))
	mv.Set("process", js.FuncOf(func(this js.Value, a []js.Value) any {
		in := a[0].String()
		return jsPromise(func() (any, error) { return mobileProcess(in) })
	}))
	mv.Set("learned", js.FuncOf(func(this js.Value, a []js.Value) any {
		validMu.RLock()
		b, _ := json.Marshal(learned)
		validMu.RUnlock()
		return string(b)
	}))
	mv.Set("siteCheck", js.FuncOf(func(this js.Value, a []js.Value) any {
		return jsPromise(func() (any, error) {
			checkSite()
			b, _ := json.Marshal(getSite())
			return string(b), nil
		})
	}))
	mv.Set("hqList", js.FuncOf(func(this js.Value, a []js.Value) any {
		mhqMu.RLock()
		b, _ := json.Marshal(maHQ)
		mhqMu.RUnlock()
		return string(b)
	}))
	js.Global().Set("MV", mv)
	if cb := js.Global().Get("onMVReady"); cb.Type() == js.TypeFunction {
		cb.Invoke()
	}
	select {}
}
