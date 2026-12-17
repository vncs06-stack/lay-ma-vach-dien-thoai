package main

import (
	"os"
	"testing"
)

func TestPrintOriginal(t *testing.T) {
	f := os.Getenv("PAGE_FIX")
	if f == "" {
		t.Skip()
	}
	b, _ := os.ReadFile(f)
	p, how, err := printOriginal(string(b))
	if err != nil {
		t.Fatal(err)
	}
	t.Log(how)
	bb, _ := os.ReadFile(p)
	os.WriteFile(os.Getenv("PDF_OUT"), bb, 0o644)
}

func TestCLIAndFail(t *testing.T) {
	d := t.TempDir()
	b, _ := os.ReadFile(os.Getenv("PAGE_FIX"))
	h := d + "/a.html"
	os.WriteFile(h, []byte(printableHTML(string(b))), 0o644)
	br := findBrowsers()[0].Path
	for _, hl := range []string{"--headless=new", "--headless"} {
		out := d + "/x" + hl[len(hl)-1:] + ".pdf"
		err := printCLI(br, d+"/prof"+hl[len(hl)-1:], hl, fileURL(h), out)
		if err == nil {
			err = validPDF(out)
		}
		t.Log("CLI", hl, err)
	}
	// trình duyệt hỏng -> lỗi rõ ràng
	t.Setenv("MAVACH_BROWSER", "/bin/false")
	if e := printCLI("/bin/false", d+"/pf", "--headless=new", "file:///x", d+"/y.pdf"); e == nil {
		t.Fatal("phải lỗi")
	} else {
		t.Log(e)
	}
	if e := printCDP("/bin/false", d+"/pg", "--headless=new", "file:///x", d+"/z.pdf"); e == nil {
		t.Fatal("phải lỗi")
	} else {
		t.Log(e)
	}
}
