package session

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestFormatProgress(t *testing.T) {
	line := FormatProgress("download", 15_200_000_000, 36_200_000_000, 85_300_000, 4*time.Minute)
	for _, want := range []string{"download", "42%", "15.2/36.2 GB", "85.3 MB/s", "ETA 4m"} {
		if !strings.Contains(line, want) {
			t.Fatalf("%q missing %q", line, want)
		}
	}
}

func TestPullPhase(t *testing.T) {
	if got := pullPhase("loading", "Pulling image"); got != "image: pulling" {
		t.Fatal(got)
	}
	if got := cleanPullMsg("Get:1 http://archive.ubuntu.com apt package list\nmore"); got != "preparing container" {
		t.Fatal(got)
	}
}

func TestCleanPullMsgStripsNoise(t *testing.T) {
	if got := cleanPullMsg("\x1b[33mGet:1 http://archive.ubuntu.com ubuntu\x1b[0m"); got != "preparing container" {
		t.Fatal(got)
	}
	if got := cleanPullMsg("Generating locales (this might take a while)..."); got != "preparing container" {
		t.Fatal(got)
	}
	if got := cleanPullMsg("#6 [2/5] docker build step"); got != "building" {
		t.Fatal(got)
	}
	if got := cleanPullMsg("Pulling 4/12 layers"); got != "pulling 4/12 layers" {
		t.Fatal(got)
	}
}

func TestParseByteCountAndAllocated(t *testing.T) {
	n, err := ParseByteCount("warning\n12345\n")
	if err != nil || n != 12345 {
		t.Fatalf("%d %v", n, err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/shard.gguf", make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := AllocatedBytes(dir)
	if err != nil || got <= 0 {
		t.Fatalf("allocated=%d err=%v", got, err)
	}
}

func TestSpeedTrackerIgnoresRampAndRequiresSustainedSlow(t *testing.T) {
	tr := NewSpeedTracker()
	start := time.Now()
	tr.Observe(start, 0)
	tr.Observe(start.Add(10*time.Second), 500_000)
	// After data flows, 40s window at ~50 MB/s should not look slow.
	tr.Observe(start.Add(20*time.Second), 500_000_000)
	tr.Observe(start.Add(50*time.Second), 2_000_000_000)
	if slow, mbps := tr.Slow(30, 25*time.Minute, 10_000_000_000); slow {
		t.Fatalf("ramp then fast download flagged slow at %.1f MB/s", mbps)
	}
	slowTr := NewSpeedTracker()
	slowTr.Observe(start, 2_000_000)
	slowTr.Observe(start.Add(30*time.Second), 20_000_000)
	slowTr.Observe(start.Add(60*time.Second), 40_000_000)
	var slow bool
	for i := 0; i < 3; i++ {
		slow, _ = slowTr.Slow(30, 25*time.Minute, 10_000_000_000)
	}
	if !slow {
		t.Fatal("expected sustained slow window to trip")
	}
}

func TestFormatProgressHidesZeroSpeedETA(t *testing.T) {
	line := FormatProgress("download", 1000, 36_000_000_000, 0, 10*time.Minute)
	if strings.Contains(line, "ETA") || strings.Contains(line, "MB/s") {
		t.Fatalf("expected hidden eta, got %q", line)
	}
}
