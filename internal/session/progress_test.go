package session

import (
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
	if got := pullPhase("loading", "Pulling image"); got != "image: Pulling image" {
		t.Fatal(got)
	}
}
