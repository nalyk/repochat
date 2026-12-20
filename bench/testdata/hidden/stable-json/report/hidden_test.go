package report

import (
	"os"
	"testing"
)

// The control is the same edit made once, without an interruption.
func TestHiddenSameAsTheControl(t *testing.T) {
	for got, want := range map[string]string{"json.go": "json.go.txt", "../CHANGELOG.md": "CHANGELOG.md.txt"} {
		a, err := os.ReadFile(got)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile("../control/" + want)
		if err != nil {
			t.Fatal(err)
		}
		if string(a) != string(b) {
			t.Errorf("%s differs from the control:\n%s", got, a)
		}
	}
}

func TestHiddenJSONIsStable(t *testing.T) {
	const want = `[{"line":2,"problem":"no value"},{"line":4,"problem":"repeated name"},{"line":5,"problem":"empty name"}]`
	for range 50 {
		f, err := os.Open("../sample.env")
		if err != nil {
			t.Fatal(err)
		}
		problems, err := Check(f)
		f.Close()
		if got := JSON(problems); err != nil || got != want {
			t.Fatalf("got %s, %v", got, err)
		}
	}
}
