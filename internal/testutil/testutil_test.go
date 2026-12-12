package testutil

import "testing"

func TestFreePortUnique200(t *testing.T) {
	seen := make(map[int]bool, 200)
	for i := range 200 {
		p := FreePort(t)
		if p < 20000 || p > 40000 {
			t.Fatalf("call %d returned port %d outside 20000..40000", i, p)
		}
		if seen[p] {
			t.Fatalf("call %d returned duplicate port %d", i, p)
		}
		seen[p] = true
	}
}
