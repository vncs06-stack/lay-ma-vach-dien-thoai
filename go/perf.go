package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"strings"
	"sync"
)

// Nén gzip các phản hồi JSON (không đụng PDF/zip tải về).
type gzWriter struct {
	http.ResponseWriter
	gz   *gzip.Writer
	init bool
}

func (g *gzWriter) Write(b []byte) (int, error) {
	if !g.init {
		g.init = true
		h := g.Header()
		if strings.Contains(h.Get("Content-Type"), "json") && h.Get("Content-Encoding") == "" && h.Get("Content-Length") == "" {
			h.Set("Content-Encoding", "gzip")
			h.Del("Content-Length")
			h.Add("Vary", "Accept-Encoding")
			g.gz = gzip.NewWriter(g.ResponseWriter)
		}
	}
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzWriter) Flush() {
	if g.gz != nil {
		g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func gzipMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		g := &gzWriter{ResponseWriter: w}
		next.ServeHTTP(g, r)
		if g.gz != nil {
			g.gz.Close()
		}
	})
}

// Trả JSON kèm mã băm; nếu client gửi ?h=<mã băm cũ> mà dữ liệu không đổi thì chỉ trả {"same":true} (rất nhỏ).
func writeJSONSame(w http.ResponseWriter, r *http.Request, v any) {
	b, _ := json.Marshal(v)
	hh := fnv.New64a()
	hh.Write(b)
	sum := fmt.Sprintf("%x", hh.Sum64())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Hash", sum)
	if r.URL.Query().Get("h") == sum {
		w.Write([]byte(`{"same":true}`))
		return
	}
	w.Write(b)
}

// Lịch sử Excel: chỉ đọc lại khi file đổi (hoặc đổi bộ lọc), không mở file mỗi lần giao diện hỏi.
var (
	histCacheMu  sync.Mutex
	histCacheKey string
	histCacheVal any
)

func histFileKey() string {
	st, err := os.Stat(histPath)
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d|%d", st.ModTime().UnixNano(), st.Size())
}
