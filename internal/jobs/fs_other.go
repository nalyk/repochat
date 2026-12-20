//go:build !linux

package jobs

// checkFilesystem has nothing to decide where nothing can run.
func checkFilesystem(string) error { return nil }
