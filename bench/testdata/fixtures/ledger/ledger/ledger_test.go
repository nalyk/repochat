package ledger

import (
	"errors"
	"strings"
	"testing"
)

func TestReadAndTotal(t *testing.T) {
	entries, err := Read(strings.NewReader("coffee,3.50\n\nrefund,-1.25\n"))
	if err != nil || len(entries) != 2 || Total(entries) != 225 {
		t.Fatalf("got %v, %v", entries, err)
	}
	if _, err := Read(strings.NewReader(strings.Repeat("a,1.00\n", maxEntries+1))); !errors.Is(err, ErrTooMany) {
		t.Fatalf("got %v, want ErrTooMany", err)
	}
}
