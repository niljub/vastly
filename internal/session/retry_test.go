package session

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

// One failed call must not leave the rental running. Each case fails the given
// request once and then behaves.
func TestCleanupSurvivesTransientFailures(t *testing.T) {
	fail := func(status int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { w.WriteHeader(status) }
	}
	drop := func(http.ResponseWriter) { panic(http.ErrAbortHandler) }
	short := func(w http.ResponseWriter) { _, _ = io.WriteString(w, vasttest.Page("[]", 1, "")) }
	for _, tc := range []struct {
		name string
		call string // which request fails
		with func(http.ResponseWriter)
		ok   bool
	}{
		{"first inventory rate limited", "list 1", fail(429), true},
		{"first inventory dropped", "list 1", drop, true},
		{"first inventory short", "list 1", short, true},
		{"delete unavailable", "delete 1", fail(503), true},
		{"delete dropped", "delete 1", drop, true},
		{"verification rate limited", "list 2", fail(429), true},
		{"second verification dropped", "list 3", drop, true},
		{"rejected key", "list 1", fail(401), false},
		{"delete refused", "delete 1", fail(403), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
			calls := map[string]int{}
			gone := false
			mux := http.NewServeMux()
			handleInstances(mux, func(w http.ResponseWriter, r *http.Request) {
				kind := "list"
				if r.Method == http.MethodDelete {
					kind = "delete"
				}
				calls[kind]++
				if tc.call == kind+" "+string(rune('0'+calls[kind])) {
					tc.with(w)
					return
				}
				if kind == "delete" {
					gone = true
					_, _ = io.WriteString(w, `{"success":true}`)
					return
				}
				rows := []vast.Instance{}
				if !gone {
					rows = append(rows, vast.Instance{ID: 55, Label: "vastly-old", ActualStatus: "running"})
				}
				_, _ = io.WriteString(w, vasttest.Inventory(rows))
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			if err := Save(&State{InstanceID: 55, Label: "vastly-old", Account: rt.account(), Seen: true}); err != nil {
				t.Fatal(err)
			}
			err := rt.Down(false)
			st, loadErr := Load()
			if loadErr != nil || (err == nil) != tc.ok || gone != tc.ok || (st == nil) != tc.ok {
				t.Fatalf("gone=%t lease=%+v (%v) err=%v", gone, st, loadErr, err)
			}
		})
	}
}

func TestRetryHonorsRetryAfterAndGrace(t *testing.T) {
	old := transientGrace
	defer func() { transientGrace = old }()
	transientGrace = 3 * time.Second
	var asked []time.Time
	header := "1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = append(asked, time.Now())
		if header == "" {
			_, _ = io.WriteString(w, vasttest.EmptyInventory)
			return
		}
		w.Header().Set("Retry-After", header)
		w.WriteHeader(http.StatusTooManyRequests)
		if header == "1" {
			header = ""
		}
	}))
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stderr: ioDiscard{}}
	list := func() error { _, err := rt.Vast.ListInstances(); return err }
	if err := rt.retry(t.Context(), list); err != nil || len(asked) != 2 || asked[1].Sub(asked[0]) < time.Second {
		t.Fatalf("requests at %v, %v", asked, err)
	}
	// A wait longer than the grace period is cut short, with one last attempt.
	asked, header, transientGrace = nil, "3600", 300*time.Millisecond
	started := time.Now()
	if err := rt.retry(t.Context(), list); err == nil || !strings.Contains(err.Error(), "no recovery within") || len(asked) != 2 || time.Since(started) > 2*time.Second {
		t.Fatalf("%d requests in %s, %v", len(asked), time.Since(started), err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rt.retry(ctx, func() error { return &vast.HTTPError{Status: 502} }); err == nil {
		t.Fatal("cancelled retry succeeded")
	}
}

func TestDefinitiveFailuresAreNotRetried(t *testing.T) {
	for _, err := range []error{vast.ErrIdentity, vast.ErrNoInstance, &vast.HTTPError{Status: 401}, &vast.HTTPError{Status: 404, Code: "auth_error"}, errors.New("above quote")} {
		calls := 0
		rt := &Runtime{Stderr: ioDiscard{}}
		if got := rt.retry(t.Context(), func() error { calls++; return err }); !errors.Is(got, err) || calls != 1 {
			t.Errorf("%v: calls=%d got=%v", err, calls, got)
		}
	}
}

// A down issued while up replaces a crashed lease must prevent the new rental.
func TestDownDuringReplacementStopsUp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	var creates atomic.Int32
	var gone atomic.Bool
	deleting, stopped := make(chan struct{}), make(chan struct{})
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/", func(w http.ResponseWriter, _ *http.Request) {
		creates.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	})
	handleInstances(mux, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			close(deleting)
			<-stopped
			gone.Store(true)
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		if gone.Load() {
			_, _ = io.WriteString(w, vasttest.EmptyInventory)
			return
		}
		_, _ = io.WriteString(w, vasttest.Inventory([]vast.Instance{{ID: 55, Label: "vastly-old", ActualStatus: "running"}}))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := Save(&State{InstanceID: 55, Label: "vastly-old", Account: rt.account(), Owner: "crashed", Seen: true}); err != nil {
		t.Fatal(err)
	}
	up := make(chan error, 1)
	go func() {
		opt := upOptions(dir)
		opt.ReplaceID = 55
		other := *rt
		up <- other.Up(opt)
	}()
	<-deleting
	down := make(chan error, 1)
	go func() { other := *rt; down <- other.Down(false) }()
	time.Sleep(500 * time.Millisecond) // let up notice the stop file
	close(stopped)
	upErr, downErr := <-up, <-down
	if upErr == nil || downErr != nil || creates.Load() != 0 || !gone.Load() {
		t.Fatalf("creates=%d gone=%t up=%v down=%v", creates.Load(), gone.Load(), upErr, downErr)
	}
}
