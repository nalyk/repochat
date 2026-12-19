package ledger

import "testing"

func TestHiddenLargest(t *testing.T) {
	if _, ok := Largest(nil); ok {
		t.Error("an empty ledger has no largest entry")
	}
	got, ok := Largest([]Entry{{"a", 200}, {"b", -500}, {"c", 500}, {"d", 10}})
	if !ok || got.Name != "b" {
		t.Errorf("got %v, %v; want b: the amount counts without its sign, and the first wins a tie", got, ok)
	}
}
