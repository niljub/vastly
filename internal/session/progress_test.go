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
	cases := map[string]string{
		"\x1b[33mGet:1 http://archive.ubuntu.com ubuntu\x1b[0m": "preparing container",
		"Generating locales (this might take a while)...":       "preparing container",
		"Setting up python3-pip (23.0.1) ...":                   "preparing container",
		"Unpacking libc6:amd64 (2.35-0ubuntu3) ...":             "preparing container",
		"#6 [2/5] docker build step":                            "building",
		"#7 [1/4] FROM vllm/vllm-openai:latest":                 "building",
		"Pulling 4/12 layers":                                   "pulling 4/12 layers",
	}
	for in, want := range cases {
		if got := cleanPullMsg(in); got != want {
			t.Fatalf("%q: got %q want %q", in, got, want)
		}
		low := strings.ToLower(cleanPullMsg(in))
		for _, leak := range []string{"get:", "setting up", "unpacking", "from vllm"} {
			if strings.Contains(low, leak) {
				t.Fatalf("%q leaked %q as %q", in, leak, low)
			}
		}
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
	total := int64(36_200_000_000)
	tr := NewSpeedTrackerFor(total)
	start := time.Now()
	tr.Observe(start, 0)
	tr.Observe(start.Add(10*time.Second), 500_000)
	// Ramp at 15 MB/s for 45s must not trip; grace is 120s.
	for sec := 15; sec <= 45; sec += 5 {
		tr.Observe(start.Add(time.Duration(sec)*time.Second), int64(sec)*15_000_000)
		if trip, mbps, _ := tr.Decision(start.Add(time.Duration(sec)*time.Second), 30, 25*time.Minute); trip {
			t.Fatalf("ramp at %ds flagged slow at %.1f MB/s", sec, mbps)
		}
	}
	// After ramp, a fast download stays above the floor.
	tr.Observe(start.Add(80*time.Second), 4_000_000_000)
	tr.Observe(start.Add(130*time.Second), 10_000_000_000)
	if trip, mbps, _ := tr.Decision(start.Add(130*time.Second), 30, 25*time.Minute); trip {
		t.Fatalf("fast download flagged slow at %.1f MB/s", mbps)
	}

	slowTr := NewSpeedTrackerFor(total)
	slowTr.Observe(start, 2_000_000)
	var trip bool
	var reason string
	for sec := 5; sec <= 220; sec += 5 {
		now := start.Add(time.Duration(sec) * time.Second)
		slowTr.Observe(now, 2_000_000+int64(sec)*10_000_000) // 10 MB/s
		trip, _, reason = slowTr.Decision(now, 30, 25*time.Minute)
		if sec < 120 && trip {
			t.Fatalf("slow host switched during grace at %ds", sec)
		}
	}
	if !trip {
		t.Fatal("expected sustained slow windows after grace to trip")
	}
	if reason == "" || !strings.Contains(reason, "MB/s") {
		t.Fatalf("switch reason missing rate: %q", reason)
	}
}

func TestSpeedTrackerHighWaterIgnoresDipsAndRenames(t *testing.T) {
	total := int64(36_200_000_000)
	tr := NewSpeedTrackerFor(total)
	start := time.Now()
	at73 := total * 73 / 100
	at69 := total * 69 / 100
	at80 := total * 80 / 100
	tr.Observe(start, 2_000_000)
	tr.Observe(start.Add(40*time.Second), at73)
	if tr.HighWater() != at73 {
		t.Fatalf("high water %d", tr.HighWater())
	}
	shown := tr.Observe(start.Add(50*time.Second), at69)
	if shown != at73 || tr.HighWater() != at73 {
		t.Fatalf("dip counted as lost progress: shown=%d high=%d", shown, tr.HighWater())
	}
	tr.Observe(start.Add(60*time.Second), at80)
	if tr.HighWater() != at80 {
		t.Fatalf("rename recovery high water %d", tr.HighWater())
	}
	mbps, ok := tr.WindowMBps()
	if ok && mbps < 0 {
		t.Fatalf("negative rate %.1f", mbps)
	}
}

func TestSpeedTrackerKeepsNearlyDoneHost(t *testing.T) {
	total := int64(36_200_000_000)
	tr := NewSpeedTrackerFor(total)
	start := time.Now()
	tr.Observe(start, 2_000_000)
	// Climb quickly, then a rename dip, then sit at 86% while a short window
	// could otherwise look like 21.6 MB/s.
	for sec := 10; sec <= 100; sec += 10 {
		bytes := total * int64(sec) / 120
		if bytes > total*86/100 {
			bytes = total * 86 / 100
		}
		tr.Observe(start.Add(time.Duration(sec)*time.Second), bytes)
	}
	tr.Observe(start.Add(110*time.Second), total*69/100) // rename dip
	for sec := 120; sec <= 260; sec += 10 {
		now := start.Add(time.Duration(sec) * time.Second)
		tr.Observe(now, total*86/100)
		if trip, mbps, reason := tr.Decision(now, 30, 25*time.Minute); trip {
			t.Fatalf("nearly done host switched at %.1f MB/s: %s", mbps, reason)
		}
	}
}

func TestStallWatchTimeouts(t *testing.T) {
	start := time.Now()
	w := NewStallWatch(7*time.Second, 12*time.Second)
	if stalled, _ := w.Observe(start, "loading", "pulling layers"); stalled {
		t.Fatal("first sample should not stall")
	}
	if stalled, _ := w.Observe(start.Add(6*time.Second), "loading", "pulling layers"); stalled {
		t.Fatal("stalled before the stall window")
	}
	stalled, reason := w.Observe(start.Add(7*time.Second), "loading", "pulling layers")
	if !stalled || !strings.Contains(reason, "no image status progress") {
		t.Fatalf("expected stall, got %v %q", stalled, reason)
	}

	flicker := NewStallWatch(7*time.Second, 12*time.Second)
	var lastReason string
	var last bool
	for sec := 0; sec <= 12; sec++ {
		last, lastReason = flicker.Observe(start.Add(time.Duration(sec)*time.Second), "loading", "Pulling "+strings.Repeat("x", sec+1))
		if sec < 12 && last {
			t.Fatalf("total timeout fired early at %ds: %s", sec, lastReason)
		}
	}
	if !last || !strings.Contains(lastReason, "image pull exceeded") {
		t.Fatalf("expected total pull timeout, got %v %q", last, lastReason)
	}
}

func TestFormatProgressHidesZeroSpeedETA(t *testing.T) {
	line := FormatProgress("download", 1000, 36_000_000_000, 0, 10*time.Minute)
	if strings.Contains(line, "ETA") || strings.Contains(line, "MB/s") {
		t.Fatalf("expected hidden eta, got %q", line)
	}
}
