// Package api serves imports over HTTP.
package api

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"example.com/importer/store"
)

const maxBody = 1 << 20

// New returns the handler for POST /import.
func New(s *store.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /import", func(w http.ResponseWriter, r *http.Request) { handleImport(s, w, r) })
	return mux
}

func handleImport(s *store.Store, w http.ResponseWriter, r *http.Request) {
	rows, err := parse(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || !s.Done(key) {
		if err := s.Append(rows); err != nil {
			reply(w, http.StatusInternalServerError, map[string]any{"error": "the rows could not be saved"})
			return
		}
	}
	if err := reply(w, http.StatusOK, map[string]any{"imported": len(rows)}); err != nil {
		return // the client did not get the reply
	}
	if key != "" {
		s.Finish(key)
	}
}

func parse(r io.Reader) ([]store.Row, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = 2
	var rows []store.Row
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(rec[1])
		if err != nil {
			return nil, fmt.Errorf("quantity %q is not a number", rec[1])
		}
		rows = append(rows, store.Row{SKU: rec[0], Quantity: n})
	}
}

func reply(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}
