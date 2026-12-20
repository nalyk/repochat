package report

import (
	"strings"
	"testing"
)

func TestJSON(t *testing.T) {
	problems, err := Check(strings.NewReader("A=1\nB\n"))
	if got := JSON(problems); err != nil || got != `[{"line":2,"problem":"no value"}]` {
		t.Errorf("got %s, %v", got, err)
	}
}
