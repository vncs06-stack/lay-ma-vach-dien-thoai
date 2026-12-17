package main

import (
	"os"
	"testing"
)

func TestRead(t *testing.T) {
	for _, f := range []string{os.Getenv("TKF"), "t/samples/ToKhaiHQ7X_QDTQ_309241928240.xlsx"} {
		tk, err := docToKhai(f)
		t.Logf("%s: %+v %v cands=%v", f, tk, err, maHQPlan(tk))
	}
}
