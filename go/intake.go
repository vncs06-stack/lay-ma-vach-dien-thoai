package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"github.com/bodgit/sevenzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// Nhận file từ giao diện (kéo thả/chọn) hoặc từ thư mục theo dõi.
// Hỗ trợ: .xlsx, .xlsm, .xls (cũ), .7z, .zip (kể cả thư mục con và zip lồng một cấp).

const (
	maxZipEntries = 3000
	maxEntrySize  = 80 << 20
	maxZipTotal   = 400 << 20
)

type inItem struct {
	Name string // tên hiển thị (có thể có đường dẫn trong zip)
	Data []byte
}

type intakeResult struct {
	Received int        `json:"received"`
	Added    int        `json:"added"`
	Names    []string   `json:"names"`
	Updated  []skipInfo `json:"updated"`
	Skipped  []skipInfo `json:"skipped"`
	Zips     []skipInfo `json:"zips"`
}

func extOf(n string) string { return strings.ToLower(filepath.Ext(n)) }

func isExcelExt(e string) bool { return e == ".xlsx" || e == ".xlsm" || e == ".xls" || e == ".pdf" || e == ".xml" } // .pdf: tờ khai in ra PDF

// Mở rộng một file đã nhận thành danh sách file Excel (giải nén zip trong bộ nhớ).
func expandItem(it inItem, depth int, res *intakeResult, out *[]inItem, budget *int64) {
	base := path.Base(strings.ReplaceAll(it.Name, "\\", "/"))
	ext := extOf(base)
	switch {
	case strings.HasPrefix(base, "~$"):
		res.Skipped = append(res.Skipped, skipInfo{it.Name, "file tạm của Excel (đang mở file gốc)"})
	case isExcelExt(ext):
		*out = append(*out, it)
	case ext == ".zip" || ext == ".7z":
		kind := strings.TrimPrefix(ext, ".")
		if depth > 1 {
			res.Skipped = append(res.Skipped, skipInfo{it.Name, kind + " lồng quá sâu (chỉ nhận lồng một cấp)"})
			return
		}
		type ent struct {
			name string
			size uint64
			open func() (io.ReadCloser, error)
		}
		var ents []ent
		if ext == ".zip" {
			zr, err := zip.NewReader(bytes.NewReader(it.Data), int64(len(it.Data)))
			if err != nil {
				res.Skipped = append(res.Skipped, skipInfo{it.Name, "không mở được file zip (hỏng hoặc có mật khẩu): " + err.Error()})
				return
			}
			for _, zf := range zr.File {
				if !zf.FileInfo().IsDir() {
					zf := zf
					ents = append(ents, ent{zf.Name, zf.UncompressedSize64, zf.Open})
				}
			}
		} else {
			sr, err := sevenzip.NewReader(bytes.NewReader(it.Data), int64(len(it.Data)))
			if err != nil {
				res.Skipped = append(res.Skipped, skipInfo{it.Name, "không mở được file 7z (hỏng hoặc có mật khẩu): " + err.Error()})
				return
			}
			for _, f := range sr.File {
				if !f.FileInfo().IsDir() {
					f := f
					ents = append(ents, ent{f.Name, f.UncompressedSize, f.Open})
				}
			}
		}
		if len(ents) > maxZipEntries {
			res.Skipped = append(res.Skipped, skipInfo{it.Name, fmt.Sprintf("%s có quá nhiều file (%d)", kind, len(ents))})
			return
		}
		found := 0
		for _, zf := range ents {
			n := strings.ReplaceAll(zf.name, "\\", "/")
			b := path.Base(n)
			if strings.HasPrefix(n, "__MACOSX/") || strings.HasPrefix(b, "._") || b == ".DS_Store" || b == "Thumbs.db" {
				continue
			}
			disp := base + " › " + n
			e := extOf(b)
			if !isExcelExt(e) && e != ".zip" && e != ".7z" {
				res.Skipped = append(res.Skipped, skipInfo{disp, "không phải file Excel/PDF/nén (" + nz2(e) + ")"})
				continue
			}
			if zf.size > maxEntrySize {
				res.Skipped = append(res.Skipped, skipInfo{disp, "file quá lớn"})
				continue
			}
			rc, err := zf.open()
			if err != nil {
				res.Skipped = append(res.Skipped, skipInfo{disp, "không giải nén được (có mật khẩu?): " + err.Error()})
				continue
			}
			data, err := io.ReadAll(io.LimitReader(rc, maxEntrySize+1))
			rc.Close()
			if err != nil || int64(len(data)) > maxEntrySize {
				res.Skipped = append(res.Skipped, skipInfo{disp, "không đọc được nội dung file"})
				continue
			}
			*budget += int64(len(data))
			if *budget > maxZipTotal {
				res.Skipped = append(res.Skipped, skipInfo{disp, "vượt giới hạn dung lượng giải nén"})
				continue
			}
			before := len(*out)
			expandItem(inItem{Name: disp, Data: data}, depth+1, res, out, budget)
			found += len(*out) - before
		}
		res.Zips = append(res.Zips, skipInfo{it.Name, fmt.Sprintf("giải nén được %d file tờ khai", found)})
	case ext == ".rar":
		res.Skipped = append(res.Skipped, skipInfo{it.Name, "file .rar chưa đọc được (định dạng RAR đóng, chưa có thư viện đọc). Hãy giải nén hoặc nén lại thành .zip hoặc .7z rồi thả vào"})
	default:
		res.Skipped = append(res.Skipped, skipInfo{it.Name, "không đọc được loại file này (" + nz2(ext) + "). Chỉ nhận .xlsx, .xlsm, .xls, .xml, .pdf (tờ khai) và file nén .zip, .7z"})
	}
}

func nz2(e string) string {
	if e == "" {
		return "không có đuôi"
	}
	return e
}

// Xử lý toàn bộ file đã nhận: giải nén, lưu vào DA_XU_LY, phát hiện trùng lô, đưa vào hàng đợi.
func intake(items []inItem) intakeResult {
	res := intakeResult{Received: len(items), Names: []string{}, Updated: []skipInfo{}, Skipped: []skipInfo{}, Zips: []skipInfo{}}
	var excel []inItem
	var budget int64
	for _, it := range items {
		expandItem(it, 0, &res, &excel, &budget)
	}
	seen := map[string]string{}
	// ghi file + đọc tờ khai song song (đọc Excel là phần chậm nhất), rồi xếp lô tuần tự để giữ thứ tự
	type parsed struct {
		dst string
		tk  ToKhai
		err error
		wr  error
	}
	pr := make([]parsed, len(excel))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	taken := map[string]bool{}
	for i := range excel { // chọn tên file tuần tự để song song không đặt trùng tên
		d := uniquePath(filepath.Join(doneDir, safeName(excel[i].Name)))
		for n := 2; taken[strings.ToLower(d)]; n++ {
			e := filepath.Ext(d)
			d = fmt.Sprintf("%s_%d%s", strings.TrimSuffix(d, e), n, e)
		}
		taken[strings.ToLower(d)] = true
		pr[i].dst = d
	}
	for i := range excel {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					pr[i].err = fmt.Errorf("không đọc được file (%v)", r)
				}
			}()
			dst := pr[i].dst
			if err := os.WriteFile(dst, excel[i].Data, 0o644); err != nil {
				pr[i].wr = err
				return
			}
			pr[i].tk, pr[i].err = docToKhai(dst)
		}(i)
	}
	wg.Wait()
	for i, it := range excel {
		base := path.Base(strings.ReplaceAll(it.Name, "\\", "/"))
		p := pr[i]
		if p.wr != nil {
			res.Skipped = append(res.Skipped, skipInfo{it.Name, "không lưu được file: " + p.wr.Error()})
			continue
		}
		if p.err != nil && strings.Contains(p.err.Error(), "bản kê mã vạch") {
			res.Skipped = append(res.Skipped, skipInfo{it.Name, "đây là bản kê mã vạch (kết quả), không phải tờ khai"})
			os.Remove(p.dst)
			continue
		}
		if p.err != nil && strings.Contains(p.err.Error(), "Thông báo nộp phí") {
			res.Skipped = append(res.Skipped, skipInfo{it.Name, "đây là Thông báo nộp phí (mẫu 01/TBNP), không phải tờ khai, không nhận"})
			os.Remove(p.dst)
			continue
		}
		if strings.Contains(it.Name, " › ") { // file nằm trong zip/7z: chỉ nhận tờ khai thông quan (TKTQ)
			if p.err != nil {
				res.Skipped = append(res.Skipped, skipInfo{it.Name, "không phải tờ khai thông quan (TKTQ) đọc được, bỏ qua: " + friendlyReadErr(p.err)})
				os.Remove(p.dst)
				continue
			}
			if !p.tk.LaTKTQ {
				res.Skipped = append(res.Skipped, skipInfo{it.Name, "không phải tờ khai thông quan (TKTQ), bỏ qua"})
				os.Remove(p.dst)
				continue
			}
		}
		if tk := p.tk; p.err == nil && tk.SoTK != "" {
			if prev, ok := seen[tk.SoTK]; ok {
				res.Skipped = append(res.Skipped, skipInfo{it.Name, "trùng số tờ khai " + tk.SoTK + " với file " + prev + " (cùng một lô, chỉ lấy một lần)"})
				os.Remove(p.dst)
				continue
			}
			seen[tk.SoTK] = it.Name
			mu.Lock()
			exist := false
			for _, o := range jobs {
				if o.TK.SoTK == tk.SoTK {
					exist = true
				}
			}
			mu.Unlock()
			if exist {
				res.Updated = append(res.Updated, skipInfo{it.Name, "lô " + tk.SoTK + " đã có trong danh sách, được tra lại và cập nhật"})
			}
		}
		addJobQuiet(p.dst, base)
		res.Added++
		res.Names = append(res.Names, it.Name)
	}
	savePending()
	logEv("nhan", "Nhận %d file: xử lý %d file Excel, bỏ qua %d", res.Received, res.Added, len(res.Skipped))
	for _, s := range res.Skipped {
		logEv("nhan", "Bỏ qua %s: %s", s.Name, s.Reason)
	}
	return res
}

func sanitize(n string) string {
	r := strings.NewReplacer("<", "_", ">", "_", ":", "_", "\"", "_", "/", "_", "\\", "_", "|", "_", "?", "_", "*", "_")
	n = r.Replace(n)
	if n == "" || n == "." {
		n = "file.xlsx"
	}
	return n
}

// Đọc thư mục theo dõi (kể cả thư mục con): mọi file được nhận rồi chuyển đi để không xử lý lại.
func scanInDir() {
	var files []string
	filepath.WalkDir(inDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.HasPrefix(d.Name(), "~$") && !strings.HasPrefix(d.Name(), ".") {
			files = append(files, p)
		}
		return nil
	})
	if len(files) == 0 {
		return
	}
	// chờ file chép xong: kích thước ổn định
	sizes := map[string]int64{}
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			sizes[f] = st.Size()
		}
	}
	sleep2()
	var items []inItem
	var used []string
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil || st.Size() != sizes[f] {
			continue // đang chép dở, vòng sau xử lý
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(inDir, f)
		items = append(items, inItem{Name: filepath.ToSlash(rel), Data: b})
		used = append(used, f)
	}
	if len(items) == 0 {
		return
	}
	res := intake(items)
	setLastRecv(res, len(items))
	// các file đã nhận được cất sang DA_XU_LY/Goc để thư mục thả file trống
	arch := filepath.Join(doneDir, "Goc")
	os.MkdirAll(arch, 0o755)
	for _, f := range used {
		os.Rename(f, uniquePath(filepath.Join(arch, sanitize(filepath.Base(f)))))
	}
	// dọn thư mục con rỗng
	ents, _ := os.ReadDir(inDir)
	for _, e := range ents {
		if e.IsDir() {
			os.Remove(filepath.Join(inDir, e.Name()))
		}
	}
}

// Tên file lưu trên đĩa: bỏ ký tự cấm, rút gọn để không vượt giới hạn đường dẫn Windows, tránh tên dành riêng (CON, NUL...).
func safeName(display string) string {
	s := strings.ReplaceAll(display, " › ", "__")
	s = sanitize(strings.ReplaceAll(s, "\\", "/"))
	ext := filepath.Ext(s)
	stem := strings.TrimSuffix(s, ext)
	if r := []rune(stem); len(r) > 80 {
		stem = string(r[len(r)-80:])
	}
	stem = strings.Trim(stem, " .")
	if stem == "" {
		stem = "file"
	}
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "LPT1", "LPT2", "LPT3":
		stem = "_" + stem
	}
	return stem + ext
}
