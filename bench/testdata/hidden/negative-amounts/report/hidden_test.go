package report

import "testing"

func TestHiddenSmallNegativeAmounts(t *testing.T) {
	for in, want := range map[int64]string{-50: "-0.50", -1: "-0.01", 50: "0.50", -525: "-5.25", 0: "0.00"} {
		if got := Amount(in); got != want {
			t.Errorf("Amount(%d) = %q, want %q", in, got, want)
		}
	}
}
