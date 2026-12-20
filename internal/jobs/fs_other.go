//go:build !linux

package jobs

import "time"

// bootClock does not matter where nothing can run: the wall clock decides.
func bootClock() (string, time.Duration, error) { return "", 0, nil }

// checkFilesystem has nothing to decide where nothing can run.
func checkFilesystem(string) error { return nil }
