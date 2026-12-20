// Package store keeps imported rows.
package store

import "sync"

// Row is one line of an import.
type Row struct {
	SKU      string
	Quantity int
}

// Store holds rows. Its methods may be called from several goroutines.
type Store struct {
	save func([]Row) error

	mu   sync.Mutex
	rows []Row
	done map[string]bool
}

// New returns an empty store. save makes rows durable before they are added;
// it may be slow, and it may fail, in which case nothing was saved.
func New(save func([]Row) error) *Store {
	return &Store{save: save, done: map[string]bool{}}
}

// Append saves rows and adds them.
func (s *Store) Append(rows []Row) error {
	if err := s.save(rows); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, rows...)
	return nil
}

// Rows returns a copy of everything imported.
func (s *Store) Rows() []Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Row(nil), s.rows...)
}

// Done reports whether the request with this key was finished.
func (s *Store) Done(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done[key]
}

// Finish records that the request with this key was finished.
func (s *Store) Finish(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done[key] = true
}
