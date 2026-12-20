// Package report writes amounts for people.
package report

import "fmt"

// Amount writes cents with two decimals.
func Amount(cents int64) string {
	units, rest := cents/100, cents%100
	if rest < 0 {
		rest = -rest
	}
	return fmt.Sprintf("%d.%02d", units, rest)
}
