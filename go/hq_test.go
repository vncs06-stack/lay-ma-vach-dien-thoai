package main

import "testing"

func TestFuzzyHQ(t *testing.T) {
	maHQ = map[string][]string{"HQHANAM": {"28NJ"}, "CKHONGAI": {"20CF"}}
	if k := fuzzyName("HQ HA NAM"); k != "HQHANAM" {
		t.Fatal(k)
	}
	if k := fuzzyName("hanam"); k != "HQHANAM" {
		t.Fatal(k)
	}
	if k := fuzzyName("CKHONGAI-X"); k != "CKHONGAI" {
		t.Fatal(k)
	}
	if k := fuzzyName("ABC"); k != "" {
		t.Fatal(k)
	}
	validCodes = map[string]bool{"28NJ": true, "28CD": true, "28PL": true, "01B1": true}
	w := widerHQ(ToKhai{KhoLuu: "28NJOZZ"}, []string{"28NJ"}, 10)
	if len(w) != 2 {
		t.Fatal(w)
	}
}
