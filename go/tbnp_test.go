package main

import (
	"os"
	"strings"
	"testing"
)

func TestTBNP(t *testing.T) {
	p := os.Getenv("REAL_TBNP")
	if p == "" {
		t.Skip()
	}
	_, err := readPDFRows(p)
	if err == nil || !strings.Contains(err.Error(), "Thông báo nộp phí") {
		t.Fatal(err)
	}
}
