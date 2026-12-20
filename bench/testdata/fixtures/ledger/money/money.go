// Package money reads amounts as whole cents.
package money

import (
	"fmt"
	"strconv"
	"strings"
)

// Parse reads an amount such as "12.34" or "-5.00" and returns it in cents.
func Parse(s string) (int64, error) {
	units, cents, ok := strings.Cut(strings.TrimSpace(s), ".")
	if !ok || len(cents) != 2 {
		return 0, fmt.Errorf("amount %q: expected two decimals", s)
	}
	u, err := strconv.ParseInt(units, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("amount %q: %w", s, err)
	}
	c, err := strconv.ParseUint(cents, 10, 8)
	if err != nil {
		return 0, fmt.Errorf("amount %q: %w", s, err)
	}
	if u < 0 {
		return u*100 - int64(c), nil
	}
	return u*100 + int64(c), nil
}
