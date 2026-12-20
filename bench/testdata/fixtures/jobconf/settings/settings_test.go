package settings

import "testing"

func TestResolve(t *testing.T) {
	five, seven := 5, 7
	if got := Resolve(Layer{Retries: &five}, Layer{Retries: &seven}); got != (Values{true, 7}) {
		t.Errorf("got %+v", got)
	}
}
