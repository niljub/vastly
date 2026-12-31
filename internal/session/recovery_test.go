package session

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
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
			_, _ = fmt.Fprint(w, vasttest.NoInstance)
			return
		}
		if reads.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		_, _ = fmt.Fprint(w, vasttest.Inventory(`[]`))
	}))
	defer srv.Close()
	rt := Runtime{Vast: vast.New(srv.URL, "fixture")}
	if err := Save(&State{Account: rt.account(), Owner: "old-owner", InstanceID: 55, Label: "vastly-old", Ready: true}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Down(false); err != nil {
		t.Fatal(err)
	}
	if st, err := Load(); err != nil || st != nil || reads.Load() < 4 {
		t.Fatal("missing verified recovery")
	}
}
