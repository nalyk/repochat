package money

import "testing"

func TestParse(t *testing.T) {
	for in, want := range map[string]int64{"12.34": 1234, "0.05": 5, "-5.25": -525} {
		if got, err := Parse(in); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "12", "1.2", "x.00"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) was accepted", in)
		}
	}
}
