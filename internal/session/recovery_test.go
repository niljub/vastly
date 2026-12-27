package session

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/niljub/vastly/internal/vast"
)

func TestRecoveryAfterOwnerExit(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected write")
			return
		}
		if r.URL.Path == "/api/v0/instances/55/" {
			http.NotFound(w, r)
			return
		}
		if reads.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		_, _ = fmt.Fprint(w, `{"instances":[]}`)
	}))
	defer srv.Close()
	rt := Runtime{Vast: vast.New(srv.URL, "fixture")}
	if err := Save(&State{Account: rt.account(), Owner: "old-owner", InstanceID: 55, Label: "vastly-old", Ready: true}); err != nil {
		t.Fatal(err)
	}
	if processIdentity(os.Getpid()) == "" {
		t.Skip("requires Linux process start ticks")
	}
	p, _ := pidPath()
	if err := os.WriteFile(p, []byte(fmt.Sprintf("%d 0", os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if err := rt.Down(false); err != nil {
		t.Fatal(err)
	}
	if st, err := Load(); err != nil || st != nil || reads.Load() < 4 {
		t.Fatal("missing verified recovery")
	}
}

func TestRunningLeaseTransientChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first error
		retry bool
	}{
		{"temporary provider", &vast.HTTPError{Status: 502}, true},
		{"identity", vast.ErrInventory, false}, {"rate", fmt.Errorf("above quote"), false},
	} {
		calls := 0
		err := checkRunningWithRetry(t.Context(), func() error {
			calls++
			if calls == 1 {
				return tc.first
			}
			return nil
		}, transientTerms)
		if (err == nil) != tc.retry || calls != map[bool]int{true: 2, false: 1}[tc.retry] {
			t.Errorf("%s calls=%d err=%v", tc.name, calls, err)
		}
	}
}
