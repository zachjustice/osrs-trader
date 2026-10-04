package main

import (
	"os"
	"testing"
)

// TestMain keeps the launcher's own tests offline. A QA session starts the
// production `flip web`, whose scheduler fetches market data as soon as it
// starts; a developer running the launcher by hand wants that (it is what
// makes Recommendations available), but this suite must never reach the
// real Wiki API, so an unset FLIP_API_BASE becomes a closed local port and
// the tick simply fails.
func TestMain(m *testing.M) {
	if os.Getenv("FLIP_API_BASE") == "" {
		os.Setenv("FLIP_API_BASE", "http://127.0.0.1:1")
	}
	os.Exit(m.Run())
}
