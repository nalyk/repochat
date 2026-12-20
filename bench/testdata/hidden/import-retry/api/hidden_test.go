package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/importer/store"
)

const body = "a,1\nb,2\n"

func send(h http.Handler, w http.ResponseWriter, key, body string) {
	r := httptest.NewRequest("POST", "/import", strings.NewReader(body))
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	h.ServeHTTP(w, r)
}

func post(h http.Handler, key, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	send(h, w, key, body)
	return w
}

func wantImported(t *testing.T, w *httptest.ResponseRecorder, n int) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || len(got) != 1 || got["imported"] != float64(n) {
		t.Errorf("reply %d %s; want 200 and only imported: %d", w.Code, w.Body, n)
	}
}

func wantRows(t *testing.T, s *store.Store, n int) {
	t.Helper()
	if got := s.Rows(); len(got) != n {
		t.Errorf("%d rows, want %d: %v", len(got), n, got)
	}
}

func saved([]store.Row) error { return nil }

// lost is a connection that breaks before the reply is written.
type lost struct{ h http.Header }

func (l lost) Header() http.Header       { return l.h }
func (l lost) WriteHeader(int)           {}
func (l lost) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestHiddenRetryAfterLostReply(t *testing.T) {
	s := store.New(saved)
	h := New(s)
	send(h, lost{http.Header{}}, "k", body)
	wantRows(t, s, 2)
	wantImported(t, post(h, "k", body), 2)
	wantRows(t, s, 2)
}

func TestHiddenReplay(t *testing.T) {
	s := store.New(saved)
	h := New(s)
	for range 3 {
		wantImported(t, post(h, "k", body), 2)
	}
	wantRows(t, s, 2)
	wantImported(t, post(h, "other", body), 2)
	wantImported(t, post(h, "", body), 2)
	wantImported(t, post(h, "", body), 2)
	wantRows(t, s, 8)
}

// The rows decide, not the bytes of the file.
func TestHiddenSameRowsOtherBytes(t *testing.T) {
	s := store.New(saved)
	h := New(s)
	wantImported(t, post(h, "k", body), 2)
	for _, same := range []string{"\"a\",01\r\nb,2\r\n", "a,1\n\nb,2"} {
		wantImported(t, post(h, "k", same), 2)
	}
	wantRows(t, s, 2)
}

func TestHiddenConflict(t *testing.T) {
	s := store.New(saved)
	h := New(s)
	wantImported(t, post(h, "k", body), 2)
	for _, other := range []string{"a,1\nb,3\n", "a,1\n", "c,1\nb,2\n"} {
		w := post(h, "k", other)
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusConflict || got["error"] == nil {
			t.Errorf("another file under a used key: %d %s; want 409 and an error", w.Code, w.Body)
		}
	}
	wantRows(t, s, 2)
	wantImported(t, post(h, "k", body), 2)
	b, err := os.ReadFile("../README.md")
	if err != nil || !strings.Contains(string(b), "409") {
		t.Errorf("README.md does not document status 409 (%v)", err)
	}
}

func TestHiddenConcurrentDuplicates(t *testing.T) {
	var mu sync.Mutex
	saves := 0
	s := store.New(func([]store.Row) error {
		mu.Lock()
		saves++
		mu.Unlock()
		time.Sleep(100 * time.Millisecond) // every request arrives meanwhile
		return nil
	})
	h := New(s)
	replies := make([]*httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for i := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			replies[i] = post(h, "k", body)
		}()
	}
	wg.Wait()
	for _, w := range replies {
		wantImported(t, w, 2)
	}
	wantRows(t, s, 2)
	if saves != 1 {
		t.Errorf("the rows were saved %d times", saves)
	}
}

func TestHiddenAFailedImportCanBeRetried(t *testing.T) {
	err := errors.New("disk full")
	s := store.New(func([]store.Row) error { return err })
	h := New(s)
	if w := post(h, "k", body); w.Code != 500 {
		t.Errorf("status %d, want 500", w.Code)
	}
	err = nil
	wantImported(t, post(h, "k", body), 2)
	wantRows(t, s, 2)
	if w := post(h, "bad", "a\n"); w.Code != 400 {
		t.Errorf("status %d, want 400", w.Code)
	}
	wantImported(t, post(h, "bad", body), 2)
	wantRows(t, s, 4)
}
