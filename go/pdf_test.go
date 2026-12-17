package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Dựng PDF từ các trang mẫu (đặt đường dẫn trong biến môi trường PAGE_FIXTURES, phân cách bằng dấu :).
func TestPDF(t *testing.T) {
	out := os.Getenv("PDF_OUT")
	if out == "" {
		t.Skip("không có PDF_OUT")
	}
	outDir = out
	for i, f := range filepath.SplitList(os.Getenv("PAGE_FIXTURES")) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p, err := luuPDF(string(b), "fx"+string(rune('0'+i)))
		t.Log(p, err)
		if err != nil {
			t.Fatal(err)
		}
	}
}
