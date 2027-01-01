package picker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"
)

func TestSessionCost(t *testing.T) {
	cheap := Row{Hourly: 0.1, ETA: 6 * time.Minute, Download: DownloadCost(.1, 10_000_000_000)}
	free := Row{Hourly: .5, ETA: 6 * time.Minute, Download: 0}
	if cheap.SessionCost(6*time.Minute) != 1.02 || cheap.SessionCost(time.Minute) <= free.SessionCost(time.Minute) || cheap.SessionCost(5*time.Hour) >= free.SessionCost(5*time.Hour) {
		t.Fatal("duration or transfer ignored")
	}
	for _, n := range []float64{DownloadCost(0, 0), DownloadCost(-1, 1), DownloadCost(math.Inf(1), 1), DownloadCost(math.MaxFloat64, 100), (Row{Hourly: 1}).SessionCost(time.Hour), (Row{Hourly: 1, ETA: time.Minute, Download: math.NaN()}).SessionCost(time.Hour)} {
		if !math.IsNaN(n) || money(n) != "unknown" {
			t.Fatalf("expected unknown, got %v", n)
		}
	}
}

func TestKeysAndResize(t *testing.T) {
	tab := table{rows: []Row{
		{ID: 3, Hourly: .1, Download: math.NaN(), Total: math.NaN()},
		{ID: 2, Hourly: .1, Download: 1, ETA: time.Minute, Total: 2},
		{ID: 1, Hourly: .5, Download: 0, ETA: time.Hour, Total: 1},
	}}
	tab.order('t')
	if tab.rows[0].ID != 1 || !tab.fits(120, 12) || tab.fits(40, 5) {
		t.Fatal("initial view")
	}
	for _, tc := range []struct {
		k                     byte
		first, last, selected int64
	}{
		{'k', 1, 3, 1}, {'j', 1, 3, 2}, {'h', 2, 1, 2}, {'h', 1, 3, 2}, {'e', 2, 3, 2}, {'e', 1, 3, 2}, {'d', 1, 3, 2}, {'d', 2, 3, 2}, {'t', 1, 3, 2}, {'t', 2, 3, 2},
	} {
		id, err := tab.key(tc.k)
		if err != nil || id != 0 || tab.rows[0].ID != tc.first || tab.rows[2].ID != tc.last || tab.rows[tab.cursor].ID != tc.selected {
			t.Fatalf("%c: %+v", tc.k, tab)
		}
	}
	if !strings.Contains(tab.screen(120, 12), "Total $") || !strings.Contains(tab.screen(40, 5), "Offer 2") {
		t.Fatal("resize lost selection")
	}
	if id, err := tab.key('\r'); err != nil || id != 2 {
		t.Fatal(id, err)
	}
	for _, k := range []byte{27, 3, 4, 'q'} {
		if id, err := tab.key(k); id != 0 || !errors.Is(err, errCancelled) {
			t.Fatal(id, err)
		}
	}
}

func TestFragmentedKeys(t *testing.T) {
	for sequence, want := range map[string]string{
		"\x1b[A\x1b[B\ry\n":                   "kj\ry\n",
		"\x1bOB\x1bOA":                        "jk",
		"\x1b[C\x1b[D\x1bOH\x1b[6~\x1b[1;5Cj": "j",
		"\x1b[\x03":                           "\x03",
	} {
		var decoder keyDecoder
		var got strings.Builder
		for _, b := range []byte(sequence) {
			if k := decoder.feed(b); k != 0 {
				got.WriteByte(k)
			}
		}
		if got.String() != want {
			t.Errorf("%q decoded as %q, want %q", sequence, got.String(), want)
		}
	}
}

func TestFallbackAndCancellation(t *testing.T) {
	var out bytes.Buffer
	r, w := io.Pipe()
	defer w.Close()
	if New("auto", r, &out) != nil || New("off", r, &out) != nil {
		t.Fatal("redirected input must retain the old prompt")
	}
	selectOffer := New("plain", r, &out)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	id, err := selectOffer(ctx, bufio.NewReader(r), []Row{{ID: 1}}, 32, time.Hour)
	if id != 0 || !errors.Is(err, context.DeadlineExceeded) || strings.Contains(out.String(), "\x1b") {
		t.Fatal(id, err, out.String())
	}
}
