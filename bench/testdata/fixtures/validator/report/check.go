// Package report finds problems in settings and writes them out.
package report

import (
	"bufio"
	"io"
	"strings"
)

// Check returns the problems by line number.
func Check(r io.Reader) (map[int]string, error) {
	problems := map[int]string{}
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		name, _, ok := strings.Cut(sc.Text(), "=")
		switch {
		case !ok:
			problems[n] = "no value"
		case name == "":
			problems[n] = "empty name"
		case seen[name]:
			problems[n] = "repeated name"
		}
		seen[name] = true
	}
	return problems, sc.Err()
}
