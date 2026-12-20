package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"example.com/importer/store"
)

func TestImport(t *testing.T) {
	s := store.New(func([]store.Row) error { return nil })
	h := New(s)
	for body, want := range map[string]int{"a,1\nb,2\n": 200, "a\n": 400, "a,x\n": 400} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/import", strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%q: status %d, want %d: %s", body, w.Code, want, w.Body)
		}
	}
	if len(s.Rows()) != 2 {
		t.Errorf("rows: %v", s.Rows())
	}
}
