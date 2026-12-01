package host

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPlatformAcquireReleasesDataLeaseWhenPortLeaseIsUnverified(t *testing.T) {
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// This key is used only for the IPC lease and is outside the TCP port range.
	port := 65536 + os.Getpid()
	blocker, err := platformListenInstance(platformInstanceEndpoint("port", strconv.Itoa(port)), M{"kind": "test"}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = blocker.Close() })
	leases, err := platformAcquire(data, port, func() {})
	for _, lease := range leases {
		_ = lease.Close()
	}
	if leases != nil || err == nil || !strings.Contains(err.Error(), "existing server could not be verified") {
		t.Fatalf("starting with an unverified port lease returned %v, %v", leases, err)
	}
	dataLease, err := platformListenPipe(platformInstanceEndpoint("data", data))
	if err != nil {
		t.Fatalf("data lease was kept after acquisition failed: %v", err)
	}
	_ = dataLease.Close()
}
