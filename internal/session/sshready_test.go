package session

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/mockssh"
)

const brokenLaunch = "installing openssh\n/.launch: line 48: ssh: command not found\x1b[0m\r\n"

func shortSSHWait(t *testing.T, limit time.Duration) {
	t.Helper()
	old := sshReadyTimeout
	sshReadyTimeout = limit
	t.Cleanup(func() { sshReadyTimeout = old })
}

// answers returns one line per prompt and calls check before each.
type answers struct {
	lines []string
	check func(prompt int)
	asked int
}

func (a *answers) Read(p []byte) (int, error) {
	if len(a.lines) == 0 {
		return 0, io.EOF
	}
	a.asked++
	a.check(a.asked)
	n := copy(p, a.lines[0]+"\n")
	a.lines = a.lines[1:]
	return n, nil
}

func noSpeedRecorded(t *testing.T) {
	t.Helper()
	if hosts, err := LoadHosts(); err != nil || len(hosts) != 0 {
		t.Fatalf("SSH failure recorded as a download speed: %+v, %v", hosts, err)
	}
}

// Vast can report a host running although its SSH installation is broken. The
// next host is offered only after the first one is verifiably gone, and only
// rented if the user agrees.
func TestLiveSessionOffersNextHostWithoutSSH(t *testing.T) {
	shortSSHWait(t, 300*time.Millisecond)
	for _, tc := range []struct {
		name   string
		fault  mockssh.Fault
		answer string
	}{
		{"closed, accept", mockssh.Closes, "y"},
		{"silent, accept", mockssh.Silent, "y"},
		{"closed, decline", mockssh.Closes, "n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &liveSession{fault: tc.fault, faults: -1, replacement: true, logs: brokenLaunch}
			prompts := &answers{lines: []string{"y", tc.answer}, check: func(prompt int) {
				s.set(func() {
					if prompt == 2 && (s.deletes != 1 || !s.gone || s.inventories < 2) {
						t.Errorf("offered another host before verified deletion: deletes=%d inventories=%d", s.deletes, s.inventories)
					}
				})
			}}
			s.stdin = prompts
			startLive(t, s)
			if tc.answer == "y" {
				s.ready(t)
				if s.creates != 2 || s.deletes != 1 || s.contract != 56 {
					t.Fatalf("creates=%d deletes=%d contract=%d", s.creates, s.deletes, s.contract)
				}
				close(s.interrupt)
			}
			err := s.result(t)
			if tc.answer == "n" && (err == nil || !strings.Contains(err.Error(), "cancelled") || s.creates != 1 || s.deletes != 1) {
				t.Fatalf("creates=%d deletes=%d err=%v", s.creates, s.deletes, err)
			}
			out := s.out.String()
			for _, want := range []string{"waiting for SSH, up to", "ssh: not ready after", "SSH not ready within 300ms", "last container log: /.launch: line 48: ssh: command not found\n", "retry 2/3"} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q\n%s", want, out)
				}
			}
			if strings.Count(out, "rent this GPU?") != 2 || prompts.asked != 2 || !s.gone {
				t.Fatalf("prompts=%d gone=%t\n%s", prompts.asked, s.gone, out)
			}
			if st, err := Load(); err != nil || st != nil {
				t.Fatalf("lease left behind: %+v, %v", st, err)
			}
			noSpeedRecorded(t)
		})
	}
}

func TestLiveSessionConnectsAfterSlowSSHStart(t *testing.T) {
	for name, fault := range map[string]mockssh.Fault{"closed": mockssh.Closes, "key not installed yet": mockssh.RejectsKey} {
		t.Run(name, func(t *testing.T) {
			s := startLive(t, &liveSession{fault: fault, faults: 1, replacement: true})
			s.ready(t)
			if out := s.out.String(); s.creates != 1 || s.deletes != 0 || !strings.Contains(out, "ssh: connected") {
				t.Fatalf("creates=%d deletes=%d\n%s", s.creates, s.deletes, out)
			}
			close(s.interrupt)
			if err := s.result(t); err == nil || s.deletes != 1 {
				t.Fatalf("deletes=%d err=%v", s.deletes, err)
			}
		})
	}
}

// The full three-minute limit applies here, so only the stop can end the wait.
func TestLiveSessionStopsAtOnceWhileWaitingForSSH(t *testing.T) {
	for name, fault := range map[string]mockssh.Fault{"closed": mockssh.Closes, "silent": mockssh.Silent} {
		for _, stop := range []string{"interrupt", "down"} {
			t.Run(name+" "+stop, func(t *testing.T) {
				s := startLive(t, &liveSession{fault: fault, faults: -1, replacement: true, timeout: 10 * time.Minute})
				s.waitFor(t, "SSH wait", func() bool { return strings.Contains(s.out.String(), "waiting for SSH, up to 3m0s") })
				started := time.Now()
				if stop == "down" {
					other := *s.rt
					if err := other.Down(false); err != nil {
						t.Errorf("down: %v", err)
					}
				} else {
					close(s.interrupt)
				}
				err := s.result(t)
				if err == nil || time.Since(started) > 8*time.Second || s.creates != 1 || s.deletes != 1 || !s.gone || strings.Contains(s.out.String(), "retry 2/3") {
					t.Fatalf("after %s: creates=%d deletes=%d err=%v\n%s", time.Since(started), s.creates, s.deletes, err, s.out.String())
				}
				if st, err := Load(); err != nil || st != nil {
					t.Fatalf("lease left behind: %+v, %v", st, err)
				}
				noSpeedRecorded(t)
			})
		}
	}
}

func TestLiveSessionKeepsLeaseWhenHostWithoutSSHCannotBeDeleted(t *testing.T) {
	shortSSHWait(t, 300*time.Millisecond)
	s := &liveSession{fault: mockssh.Closes, faults: -1, replacement: true, deleteFails: true}
	prompts := &answers{lines: []string{"y", "y"}, check: func(int) {}}
	s.stdin = prompts
	startLive(t, s)
	if err := s.result(t); err == nil || s.creates != 1 || s.deletes == 0 || prompts.asked != 1 || strings.Count(s.out.String(), "rent this GPU?") != 1 || !strings.Contains(s.out.String(), "charges may continue") {
		t.Fatalf("creates=%d deletes=%d prompts=%d err=%v\n%s", s.creates, s.deletes, prompts.asked, err, s.out.String())
	}
	if st, err := Load(); err != nil || st == nil || st.InstanceID != 55 || !st.Deleting {
		t.Fatalf("lease lost: %+v, %v", st, err)
	}
	noSpeedRecorded(t)
}

// Another host would not fix these, so even --yes must not rent one.
func TestLiveSessionNeverReplacesHostForOtherSSHErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		s     *liveSession
		limit time.Duration
		want  string
	}{
		{"key rejected", &liveSession{fault: mockssh.RejectsKey, faults: -1}, 300 * time.Millisecond, "did not accept this computer's SSH key"},
		{"wrong host key", &liveSession{pin: "SHA256:different"}, 3 * time.Minute, "fingerprint mismatch"},
		{"no common algorithm", &liveSession{fault: mockssh.NoAlgorithm, faults: -1}, 3 * time.Minute, "no common algorithm"},
		{"overall timeout first", &liveSession{fault: mockssh.Closes, faults: -1, timeout: 1500 * time.Millisecond}, 3 * time.Minute, "startup timeout reached while waiting for SSH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shortSSHWait(t, tc.limit)
			s := tc.s
			s.replacement = true
			startLive(t, s)
			err := s.result(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, new(sshUnavailableError)) || s.creates != 1 || s.deletes != 1 || !s.gone || strings.Contains(s.out.String(), "retry 2/3") {
				t.Fatalf("creates=%d deletes=%d err=%v\n%s", s.creates, s.deletes, err, s.out.String())
			}
			if env, err := os.ReadFile(s.env); err != nil || string(env) != "KEEP=1\n" {
				t.Fatalf("endpoint file %q, %v", env, err)
			}
			noSpeedRecorded(t)
		})
	}
}
