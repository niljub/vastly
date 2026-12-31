package session

import (
	"testing"
	"time"
)

func TestHostMemorySkipAndExpiry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	if err := SaveHostMeasure(11, 22, 2.0); err != nil {
		t.Fatal(err)
	}
	machines, hosts, measured := SlowHostIDs(30)
	if !machines[11] || !hosts[22] || measured[11] != 2.0 {
		t.Fatalf("machines=%v hosts=%v measured=%v", machines, hosts, measured)
	}
	if err := SaveHostMeasure(33, 44, 0); err != nil {
		t.Fatal(err)
	}
	machines, hosts, _ = SlowHostIDs(30)
	if !machines[33] || !hosts[44] {
		t.Fatalf("stalled host not remembered: machines=%v hosts=%v", machines, hosts)
	}
	if err := ClearHosts(); err != nil {
		t.Fatal(err)
	}
	machines, _, _ = SlowHostIDs(30)
	if machines[11] {
		t.Fatal("cleared host still present")
	}
}

func TestSlowDownload(t *testing.T) {
	slow, mbps := SlowDownload(80*time.Second, 80_000_000, 36_000_000_000, 30, 25*time.Minute)
	if !slow || mbps >= 30 {
		t.Fatalf("slow=%v mbps=%v", slow, mbps)
	}
	slow, _ = SlowDownload(20*time.Second, 80_000_000, 36_000_000_000, 30, 25*time.Minute)
	if slow {
		t.Fatal("should wait for the measurement window")
	}
}
