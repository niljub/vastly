package session

import (
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
)

// Replies documented at docs.vast.ai/api-reference/instances/create-instance.
func TestDocumentedCreateReplies(t *testing.T) {
	const ask404 = `"error":"invalid_args","msg":"error 404/3603: no_such_ask Instance type by id 1234567 is not available."`
	const ask410 = `"error":"no_such_ask","msg":"error 410/3907: no_such_ask Instance type 1234567 is no longer available."`
	const args400 = `"error":"invalid_args","msg":"error 400/3467: Invalid args: 'id' is required and must be a valid offer ID"`
	for _, tc := range []struct {
		name, reply string
		status      int
		next, kept  bool
	}{
		{"unavailable 404", `{"success":false,` + ask404 + `}`, 404, true, false},
		{"unavailable 410", `{"success":false,` + ask410 + `}`, 410, true, false},
		{"invalid request 400", `{"success":false,` + args400 + `}`, 400, false, false},
		{"rate limit 429", `{"detail":"API requests too frequent endpoint threshold=4.5"}`, 429, false, false},
		{"404 claiming success", `{"success":true,` + ask404 + `}`, 404, false, true},
		{"404 with contract", `{"success":false,"new_contract":77,` + ask404 + `}`, 404, false, true},
		{"404 with unreadable contract", `{"success":false,"new_contract":"77",` + ask404 + `}`, 404, false, true},
		{"404 without provider code", `<html>not found</html>`, 404, false, true},
		{"400 without provider code", `{"msg":"bad gateway"}`, 400, false, true},
		{"conflict 409", `{"success":false,` + ask410 + `}`, 409, false, true},
		{"proxy failure 502", `{"success":false,` + ask410 + `}`, 502, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			first, second := 0, 0
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, _ *http.Request) {
				first++
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			})
			mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, _ *http.Request) {
				second++
				w.WriteHeader(http.StatusUnauthorized) // Definitive refusal ends the test.
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					t.Error("unverified instance deleted")
				}
				if r.URL.Path != "/api/v0/instances/" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, `{"instances":[]}`)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			opt := UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.2, Timeout: 5 * time.Second, EnvPath: filepath.Join(dir, ".env")}
			err := rt.Up(opt)
			if err == nil || first != 1 || (second == 1) != tc.next {
				t.Fatalf("creates %d/%d: %v", first, second, err)
			}
			if st, loadErr := Load(); loadErr != nil || (st != nil) != tc.kept {
				t.Fatalf("lease %+v (%v) after %v", st, loadErr, err)
			}
			if tc.kept {
				if err := rt.Up(opt); err == nil || first != 1 || second != 0 {
					t.Fatalf("rented again after an uncertain create: %d/%d %v", first, second, err)
				}
			}
		})
	}
}

// down --all must reach the same guarded recovery as down. Only a lease that
// was ready or already deleting may be cleared when its instance is gone.
func TestDownAllRecoversVanishedLease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  State
		detail int
		clear  bool
	}{
		{"ready", State{InstanceID: 55, Ready: true}, 404, true},
		{"deletion pending", State{InstanceID: 55, Deleting: true}, 404, true},
		{"detail unavailable", State{InstanceID: 55, Ready: true}, 502, false},
		{"never ready", State{InstanceID: 55}, 404, false},
		{"label only", State{Ready: true}, 404, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("write sent for an invisible instance")
				}
				if r.URL.Path != "/api/v0/instances/" {
					w.WriteHeader(tc.detail)
					return
				}
				_, _ = io.WriteString(w, `{"instances":[{"id":9,"label":"unrelated","actual_status":"running"}]}`)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			st := tc.state
			st.Label, st.Account = "vastly-old", rt.account()
			if err := Save(&st); err != nil {
				t.Fatal(err)
			}
			err := rt.Down(true)
			left, loadErr := Load()
			if loadErr != nil || (err == nil) != tc.clear || (left == nil) != tc.clear {
				t.Fatalf("err=%v lease=%+v (%v)", err, left, loadErr)
			}
		})
	}
}
