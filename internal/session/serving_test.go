package session

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/launch"
	"github.com/niljub/vastly/internal/mockssh"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// liveSession is a mock rental that can reach readiness. Faults are changed
// under mu while up is running.
type liveSession struct {
	mu                       sync.Mutex
	label                    string
	creates, deletes         int
	beats, checks            int
	gone, deleteFails        bool
	warmupFails              bool
	noWatchdog               bool
	watchdogDrops            int // checks that lose the connection
	watchdogChecks           int
	lateErrors               int // detail failures after the model answered a completion
	answered                 bool
	rate                     float64
	detailErrors, beatErrors int // failures left, negative means permanent
	beatHangs                bool
	hung                     int
	detailStatus             int
	wrongID                  bool
	fault                    mockssh.Fault // before SSH is ready on the first host
	faults                   int
	replacement              bool          // offer 9 is a second, working host
	contract                 int           // 55, or 56 for the replacement
	pin                      string        // expected fingerprint, if not the real one
	logs                     string        // container logs
	timeout                  time.Duration // whole startup
	stdin                    io.Reader     // answers prompts instead of --yes
	inventories              int           // complete lists since the last delete

	dir, env  string
	host      *mockssh.Host
	rt        *Runtime
	out       *syncBuffer
	interrupt chan struct{}
	done      chan error
}

func (s *liveSession) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func takeFailure(left *int) bool {
	if *left > 0 {
		*left--
		return true
	}
	return *left < 0
}

func startLive(t *testing.T, s *liveSession) *liveSession {
	t.Helper()
	s.dir = t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", s.dir)
	s.env, s.rate, s.contract = filepath.Join(s.dir, ".env"), 0.42, 55
	if err := os.WriteFile(s.env, []byte("KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := heartbeatEvery
	heartbeatEvery = 30 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = old })

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer vk-") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"Qwen/Qwen2.5-Coder-7B-Instruct"}]}`)
			return
		}
		if s.warmupFails {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.set(func() { s.answered = true })
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"pong"}}]}`)
	}))
	t.Cleanup(model.Close)
	host, err := mockssh.Start(strings.TrimPrefix(model.URL, "http://"), func(command string) int {
		s.mu.Lock()
		defer s.mu.Unlock()
		if command == launch.WatchdogCheck {
			s.watchdogChecks++
			if takeFailure(&s.watchdogDrops) {
				go s.host.Drop()
				return -1
			}
			if s.noWatchdog {
				return 1
			}
			return 0
		}
		if !strings.Contains(command, "vastly-heartbeat") {
			return 1
		}
		if s.beatHangs {
			s.hung++
			return -1
		}
		if takeFailure(&s.beatErrors) {
			return 1
		}
		s.beats++
		return 0
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	s.host = host
	host.Fail(s.fault, s.faults)
	t.Setenv("VASTLY_SSH_HOST_FINGERPRINT", cmp.Or(s.pin, host.Fingerprint))

	row := func() vast.Instance {
		return vast.Instance{ID: int64(s.contract), Label: s.label, ActualStatus: "running", DPHTotal: s.rate, SSHHost: "127.0.0.1", SSHPort: host.Port}
	}
	offers := []vast.Offer{p0Offer(7, 0.42)}
	if s.replacement {
		offers = append(offers, p0Offer(9, 0.50))
	}
	mux := p0Mux(t, offers)
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !s.gone {
			t.Error("rented a replacement before the first host was deleted")
		}
		s.creates++
		s.label, s.contract, s.gone = req.Label, 56, false
		s.host.Fail(0, 0)
		_, _ = io.WriteString(w, `{"success":true,"new_contract":56}`)
	})
	mux.HandleFunc("/api/v0/instances/request_logs/55/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result_url": "http://" + r.Host + "/logs"})
	})
	mux.HandleFunc("/logs", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s.logs) })
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.creates++
		s.label = req.Label
		_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		rows := []vast.Instance{}
		if s.label != "" && !s.gone {
			rows = append(rows, row())
		}
		s.inventories++
		_, _ = w.Write([]byte(vasttest.Inventory(rows)))
	})
	detail := func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r.Method == http.MethodDelete {
			s.deletes++
			s.inventories = 0
			if s.deleteFails {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			s.gone = true
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		if takeFailure(&s.detailErrors) || (s.answered && takeFailure(&s.lateErrors)) {
			w.WriteHeader(cmp.Or(s.detailStatus, http.StatusBadGateway))
			return
		}
		if s.wrongID {
			_, _ = io.WriteString(w, `{"instances":{"id":56,"label":"vastly-other","actual_status":"running"}}`)
			return
		}
		if s.gone {
			_, _ = io.WriteString(w, vasttest.NoInstance)
			return
		}
		s.checks++
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": row()})
	}
	mux.HandleFunc("/api/v0/instances/55/", detail)
	mux.HandleFunc("/api/v0/instances/56/", detail)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	s.out, s.interrupt, s.done = &syncBuffer{}, make(chan struct{}), make(chan error, 1)
	s.rt = &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: s.out, Stderr: s.out, Stdin: s.stdin, Interrupt: s.interrupt}
	opt := upOptions(s.dir)
	opt.Timeout, opt.Hold, opt.Yes = cmp.Or(s.timeout, 20*time.Second), true, s.stdin == nil
	go func() { s.done <- s.rt.Up(opt) }()
	return s
}

func (s *liveSession) waitFor(t *testing.T, what string, reached func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		ok := reached()
		s.mu.Unlock()
		if ok {
			return
		}
		select {
		case err := <-s.done:
			t.Fatalf("session ended before %s: %v\n%s", what, err, s.out.String())
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatalf("no %s\n%s", what, s.out.String())
}

func (s *liveSession) ready(t *testing.T) {
	t.Helper()
	s.waitFor(t, "readiness", func() bool { return strings.Contains(s.out.String(), "endpoint ready") })
	if env, err := os.ReadFile(s.env); err != nil || !strings.Contains(string(env), "OPENAI_BASE_URL=") {
		t.Fatalf("endpoint not written: %q, %v", env, err)
	}
	if _, err := CurrentEndpoint(); err != nil {
		t.Fatalf("live endpoint unavailable: %v", err)
	}
}

// survives requires further complete heartbeat and contract checks.
func (s *liveSession) survives(t *testing.T) {
	t.Helper()
	var beats, checks int
	s.set(func() { beats, checks = s.beats, s.checks })
	s.waitFor(t, "further checks", func() bool { return s.beats >= beats+3 && s.checks >= checks+3 })
}

func (s *liveSession) result(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("session did not end\n%s", s.out.String())
		return nil
	}
}

// A served session always ends with one verified deletion, no lease record and
// only its own endpoint settings removed, whatever ended it.
func TestLiveSessionEndsWithVerifiedCleanup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		end     func(*testing.T, *liveSession)
		want    string
		deletes int
	}{
		{"interrupt", func(_ *testing.T, s *liveSession) { close(s.interrupt) }, "interrupted", 1},
		{"down from another terminal", func(t *testing.T, s *liveSession) {
			other := *s.rt
			if err := other.Down(false); err != nil {
				t.Errorf("down: %v", err)
			}
		}, "interrupted", 1},
		{"interrupt during a heartbeat", func(t *testing.T, s *liveSession) {
			s.set(func() { s.beatHangs = true })
			s.waitFor(t, "heartbeat in flight", func() bool { return s.hung > 0 })
			close(s.interrupt)
		}, "interrupted", 1},
		{"tunnel lost", func(_ *testing.T, s *liveSession) { s.host.Close() }, "tunnel lost", 1},
		{"heartbeat keeps failing", func(_ *testing.T, s *liveSession) { s.set(func() { s.beatErrors = -1 }) }, "heartbeat failed", 1},
		{"heartbeat hangs", func(_ *testing.T, s *liveSession) { s.set(func() { s.beatHangs = true }) }, "", 1},
		{"provider keeps failing", func(_ *testing.T, s *liveSession) { s.set(func() { s.detailErrors = -1 }) }, "cannot verify running rental", 1},
		{"rate raised", func(_ *testing.T, s *liveSession) { s.set(func() { s.rate = 0.9 }) }, "above-quote rate", 1},
		{"instance vanished", func(_ *testing.T, s *liveSession) { s.set(func() { s.gone = true }) }, "cannot verify running rental", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startLive(t, &liveSession{})
			s.ready(t)
			s.survives(t)
			tc.end(t, s)
			err := s.result(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v\n%s", err, s.out.String())
			}
			if s.creates != 1 || s.deletes != tc.deletes || !s.gone {
				t.Fatalf("creates=%d deletes=%d gone=%t", s.creates, s.deletes, s.gone)
			}
			if st, err := Load(); err != nil || st != nil {
				t.Fatalf("lease left behind: %+v, %v", st, err)
			}
			if env, err := os.ReadFile(s.env); err != nil || string(env) != "KEEP=1\n" {
				t.Fatalf("endpoint file %q, %v", env, err)
			}
			if _, err := CurrentEndpoint(); err == nil {
				t.Fatal("ended session still offers an endpoint")
			}
		})
	}
}

// The rental, its lease and its endpoint survive an outage shorter than the
// grace period, including a full loss of the SSH connection.
func TestLiveSessionRecoversFromOutage(t *testing.T) {
	for name, fault := range map[string]func(*liveSession){
		"heartbeat":  func(s *liveSession) { s.beatErrors = 4 },
		"provider":   func(s *liveSession) { s.detailErrors = 4 },
		"rate limit": func(s *liveSession) { s.detailStatus, s.detailErrors = http.StatusTooManyRequests, 4 },
		"connection": func(s *liveSession) { s.host.Drop(); s.beatErrors = 2 },
		"everything": func(s *liveSession) { s.host.Drop(); s.beatErrors, s.detailErrors = 2, 2 },
	} {
		t.Run(name, func(t *testing.T) {
			s := startLive(t, &liveSession{})
			s.ready(t)
			before, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			s.set(func() { fault(s) })
			s.waitFor(t, "fault", func() bool { return s.beatErrors == 0 && s.detailErrors == 0 })
			s.survives(t)
			ep, err := CurrentEndpoint()
			if err != nil || ep != before.endpoint() {
				t.Fatalf("endpoint changed: %+v, %v", ep, err)
			}
			if err := WaitModelsOnceContext(t.Context(), ep.BaseURL, ep.APIKey, ep.Model); err != nil {
				t.Fatalf("endpoint does not answer after recovery: %v", err)
			}
			if after, err := Load(); err != nil || after == nil || *after != *before {
				t.Fatalf("lease changed: %+v, %v", after, err)
			}
			s.set(func() {
				if s.creates != 1 || s.deletes != 0 {
					t.Errorf("creates=%d deletes=%d", s.creates, s.deletes)
				}
			})
			close(s.interrupt)
			if err := s.result(t); err == nil || s.deletes != 1 {
				t.Fatalf("deletes=%d err=%v", s.deletes, err)
			}
		})
	}
}

// An outage must not delay a stop request or hide a definitive reason to stop.
func TestLiveSessionStopsAtOnceDuringOutage(t *testing.T) {
	old := transientGrace
	transientGrace = 2 * time.Minute
	defer func() { transientGrace = old }()
	for _, tc := range []struct {
		name string
		stop func(*testing.T, *liveSession)
		want string
	}{
		{"interrupt", func(_ *testing.T, s *liveSession) { close(s.interrupt) }, "interrupted"},
		{"down", func(t *testing.T, s *liveSession) {
			other := *s.rt
			if err := other.Down(false); err != nil {
				t.Errorf("down: %v", err)
			}
		}, "interrupted"},
		{"price", func(_ *testing.T, s *liveSession) { s.set(func() { s.rate = 0.9 }) }, "above-quote rate"},
		{"identity", func(_ *testing.T, s *liveSession) { s.set(func() { s.wrongID = true }) }, "wrong instance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startLive(t, &liveSession{})
			s.ready(t)
			s.set(func() { s.beatErrors = -1 })
			s.waitFor(t, "outage", func() bool { return strings.Contains(s.out.String(), "keeping the lease") })
			started := time.Now()
			tc.stop(t, s)
			err := s.result(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) || s.deletes != 1 || time.Since(started) > 12*time.Second {
				t.Fatalf("after %s: deletes=%d err=%v", time.Since(started), s.deletes, err)
			}
		})
	}
}

// If the deletion fails, the lease must outlive the process and block up.
func TestLiveSessionKeepsLeaseWhenDeletionFails(t *testing.T) {
	s := startLive(t, &liveSession{deleteFails: true})
	s.ready(t)
	close(s.interrupt)
	if err := s.result(t); err == nil || !strings.Contains(s.out.String(), "charges may continue") {
		t.Fatalf("err=%v\n%s", err, s.out.String())
	}
	if st, err := Load(); err != nil || st == nil || st.InstanceID != 55 || !st.Deleting {
		t.Fatalf("lease lost: %+v, %v", st, err)
	}
	next := &Runtime{Vast: s.rt.Vast, Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := next.Up(upOptions(s.dir)); err == nil || s.creates != 1 {
		t.Fatalf("creates=%d err=%v", s.creates, err)
	}
	s.set(func() { s.deleteFails = false })
	if err := next.Down(false); err != nil || !s.gone {
		t.Fatalf("recovery failed: %v", err)
	}
	if env, err := os.ReadFile(s.env); err != nil || string(env) != "KEEP=1\n" {
		t.Fatalf("endpoint file %q, %v", env, err)
	}
}

// The last check before readiness must not throw away a loaded rental.
func TestLiveSessionSurvivesFailuresBeforeReady(t *testing.T) {
	for name, status := range map[string]int{"unavailable": http.StatusBadGateway, "rate limit": http.StatusTooManyRequests} {
		t.Run(name, func(t *testing.T) {
			s := startLive(t, &liveSession{lateErrors: 2, detailStatus: status})
			s.ready(t)
			close(s.interrupt)
			if err := s.result(t); err == nil || s.creates != 1 || s.deletes != 1 || s.lateErrors != 0 {
				t.Fatalf("creates=%d deletes=%d late=%d err=%v", s.creates, s.deletes, s.lateErrors, err)
			}
		})
	}
}

// Without a watchdog nothing stops the rental if this computer fails, so it
// must never become ready.
func TestLiveSessionRequiresWatchdog(t *testing.T) {
	s := startLive(t, &liveSession{noWatchdog: true})
	err := s.result(t)
	env, readErr := os.ReadFile(s.env)
	if err == nil || !strings.Contains(err.Error(), "watchdog is not running") || s.watchdogChecks != 1 || s.creates != 1 || s.deletes != 1 || !s.gone || readErr != nil || string(env) != "KEEP=1\n" || strings.Contains(s.out.String(), "endpoint ready") {
		t.Fatalf("checks=%d creates=%d deletes=%d env=%q err=%v\n%s", s.watchdogChecks, s.creates, s.deletes, env, err, s.out.String())
	}
	if st, err := Load(); err != nil || st != nil {
		t.Fatalf("lease left behind: %+v, %v", st, err)
	}
}

// A lost connection says nothing about the watchdog, so the check is repeated.
func TestLiveSessionRepeatsWatchdogCheckAfterOutage(t *testing.T) {
	s := startLive(t, &liveSession{watchdogDrops: 2})
	s.ready(t)
	s.set(func() {
		if s.watchdogChecks != 3 || s.creates != 1 || s.deletes != 0 {
			t.Errorf("checks=%d creates=%d deletes=%d", s.watchdogChecks, s.creates, s.deletes)
		}
	})
	close(s.interrupt)
	if err := s.result(t); err == nil || s.deletes != 1 {
		t.Fatalf("deletes=%d err=%v", s.deletes, err)
	}
}

func TestWarmupFailureNeverPublishesEndpoint(t *testing.T) {
	s := startLive(t, &liveSession{warmupFails: true})
	err := s.result(t)
	env, readErr := os.ReadFile(s.env)
	if err == nil || !strings.Contains(err.Error(), "completion") || s.deletes != 1 || !s.gone || readErr != nil || string(env) != "KEEP=1\n" || strings.Contains(s.out.String(), "endpoint ready") {
		t.Fatalf("deletes=%d env=%q err=%v\n%s", s.deletes, env, err, s.out.String())
	}
	if st, err := Load(); err != nil || st != nil {
		t.Fatalf("lease left behind: %+v, %v", st, err)
	}
}
