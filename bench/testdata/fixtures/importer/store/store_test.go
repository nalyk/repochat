package store

import (
	"errors"
	"testing"
)

func TestAppend(t *testing.T) {
	fail := errors.New("disk full")
	var err error
	s := New(func([]Row) error { return err })
	if s.Append([]Row{{"a", 1}}) != nil || len(s.Rows()) != 1 {
		t.Fatalf("rows: %v", s.Rows())
	}
	err = fail
	if s.Append([]Row{{"b", 1}}) != fail || len(s.Rows()) != 1 {
		t.Fatalf("a failed save added rows: %v", s.Rows())
	}
}
