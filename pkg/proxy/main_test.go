package proxy

import (
	"os"
	"testing"
)

// TestMain keeps the package's tests and benchmarks off the network: the DNS
// pre-resolution that every NewServer/UpdateConfig starts would otherwise
// look up the made-up hosts in test configs and log the failures.
func TestMain(m *testing.M) {
	lookupHost = func(string) ([]string, error) { return nil, nil }
	os.Exit(m.Run())
}
