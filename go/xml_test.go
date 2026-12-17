package main

import (
	"os"
	"path/filepath"
	"testing"
)

// XML mẫu TỰ DỰNG (chưa phải file thật).
func TestXMLRead(t *testing.T) {
	x := `<?xml version="1.0" encoding="UTF-8"?><DToKhai><SOTK>108888224540</SOTK><NGAY_DK>2026-12-04T10:36:51</NGAY_DK><MA_HQ>28PC</MA_HQ><TEN_HQ>HQNINHBINH</TEN_HQ><MA_DV>2700667339</MA_DV><TEN_DV>CTY A</TEN_DV><SO_KIEN>156</SO_KIEN><TR_LUONG>995</TR_LUONG><MA_LH>A11</MA_LH></DToKhai>`
	p := filepath.Join(t.TempDir(), "a.xml")
	os.WriteFile(p, []byte(x), 0644)
	tk, err := docToKhai(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", tk)
	if tk.SoTK != "108888224540" || tk.MST != "2700667339" || !tk.LaTKTQ {
		t.Fatalf("sai: %+v", tk)
	}
}

func TestXMLEcusEncrypted(t *testing.T) {
	p := "/mnt/project-files/ma-vach/samples/ToKhai_108930730050.xml"
	if _, err := os.Stat(p); err != nil {
		t.Skip()
	}
	_, err := docToKhai(p)
	if err == nil {
		t.Fatal("phải báo lỗi")
	}
	t.Log(err)
}
