package scheduler

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.json")
	if err := os.WriteFile(path, []byte(`{"retries": 5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBCONF_RETRIES", "7")
	if p, err := Load(path); err != nil || p != (Plan{true, 7}) {
		t.Errorf("got %+v, %v", p, err)
	}
}
