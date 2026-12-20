// Package ledger reads lists of named amounts.
package ledger

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"example.com/ledger/money"
)

const maxEntries = 1000

// ErrTooMany is returned for an input with more entries than a ledger holds.
var ErrTooMany = errors.New("too many entries")

// Entry is one line of a ledger.
type Entry struct {
	Name  string
	Cents int64
}

// Read reads "name,amount" lines. Blank lines are skipped.
func Read(r io.Reader) ([]Entry, error) {
	var out []Entry
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if len(out) == maxEntries {
			return nil, ErrTooMany
		}
		name, amount, ok := strings.Cut(line, ",")
		if !ok {
			return nil, fmt.Errorf("line %d: expected name,amount", n)
		}
		cents, err := money.Parse(amount)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		out = append(out, Entry{Name: name, Cents: cents})
	}
	return out, sc.Err()
}

// Total adds up the entries.
func Total(entries []Entry) int64 {
	var sum int64
	for _, e := range entries {
		sum += e.Cents
	}
	return sum
}
