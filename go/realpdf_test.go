package main

import (
	"fmt"
	"os"
	"testing"
)

func TestRealPDF(t *testing.T) {
	f := os.Getenv("REAL_PDF")
	if f == "" {
		t.Skip()
	}
	r, err := extractPDF(f)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range r.Rows {
		if i < 45 {
			fmt.Printf("%d %q\n", i, row)
		}
	}
	tk, err := docToKhai(f)
	fmt.Printf("%+v\nerr=%v\n", tk, err)
}
