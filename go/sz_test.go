package main

import (
	"fmt"
	"os"
	"testing"
)

func TestReal7z(t *testing.T) {
	p := os.Getenv("REAL_7Z")
	if p == "" {
		t.Skip()
	}
	b, _ := os.ReadFile(p)
	res := &intakeResult{}
	var out []inItem
	var bud int64
	expandItem(inItem{Name: "TKTQ (1).7z", Data: b}, 0, res, &out, &bud)
	for _, o := range out {
		fmt.Println("OK ", o.Name, len(o.Data))
	}
	for _, s := range res.Skipped {
		fmt.Println("SKIP", s.Name, s.Reason)
	}
	fmt.Println(res.Zips)
}
