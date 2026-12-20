package money

import "testing"

func TestHiddenSmallNegativeAmounts(t *testing.T) {
	for in, want := range map[string]int64{"-0.50": -50, "-0.01": -1, "0.50": 50, "-5.25": -525, "-0.00": 0} {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
}
