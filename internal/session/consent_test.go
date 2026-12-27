package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

func TestFallbackConsentAndPriceCap(t *testing.T) {
	for _, tc := range []struct {
		name, input       string
		yes               bool
		price             float64
		prompts, fallback int
		wantErr           string
	}{
		{"deny higher quote", "yes\nno\n", false, 1.19, 2, 0, "cancelled"},
		{"accept both offers", "yes\nyes\n", false, 1.19, 2, 1, "authentication failed"},
		{"yes at cap", "", true, 1.20, 0, 1, "authentication failed"},
		{"yes above cap", "", true, 1.21, 0, 0, "no live offers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			var first, second atomic.Int32
			mux := p0Mux(t, []vast.Offer{p0Offer(7, .20), p0Offer(9, tc.price)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				first.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"msg":"offer 7 is no longer available"}`))
			})
			mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
				second.Add(1)
				// Stop at the paid request boundary with a definitive refusal.
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"msg":"synthetic refusal"}`))
			})
			mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(vasttest.Inventory(`[]`)))
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out bytes.Buffer
			rt := Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdin: strings.NewReader(tc.input), Stdout: &out, Stderr: &out}
			err := rt.Up(UpOptions{Model: catalog.Defaults()[2], Yes: tc.yes, MaxPrice: 1.20, Timeout: 4 * time.Second, EnvPath: filepath.Join(dir, ".env")})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || first.Load() != 1 || int(second.Load()) != tc.fallback || strings.Count(out.String(), "rent this GPU?") != tc.prompts {
				t.Fatalf("requests %d/%d, err %v, output %s", first.Load(), second.Load(), err, out.String())
			}
			if !tc.yes && (!strings.Contains(out.String(), "quoted $0.2/hr") || !strings.Contains(out.String(), "quoted $1.19/hr")) {
				t.Fatalf("missing consent terms: %s", out.String())
			}
			if st, err := Load(); err != nil || st != nil {
				t.Fatalf("stale lease after refusal, load error %v", err)
			}
		})
	}
}

// A detail response must be safe to use before opening SSH. Inventory remains
// authoritative for the original id and label, even when detail is inconsistent.
func TestStartupRejectsUnapprovedRateOrIdentity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		id         int64
		status     string
		rate       float64
		wrongLabel bool
	}{
		{"loading above quote but below cap", 55, "loading", .55, false},
		{"loading above cap", 55, "loading", 1.27, false},
		{"loading without rate", 55, "loading", 0, false},
		{"wrong id", 77, "running", .20, false},
		{"wrong label", 55, "running", .20, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			port := listener.Addr().(*net.TCPAddr).Port
			var details, deletes, verified atomic.Int32
			var label string
			mux := p0Mux(t, []vast.Offer{p0Offer(7, .20)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				var req vast.CreateRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Label == "" {
					t.Error("invalid create request")
				}
				label = req.Label
				_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
			})
			mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"success":true}`))
					return
				}
				details.Add(1)
				shown := label
				if tc.wrongLabel {
					shown = "vastly-other"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{
					ID: tc.id, Label: shown, DPHTotal: tc.rate, ActualStatus: tc.status, SSHHost: "127.0.0.1", SSHPort: port,
				}})
			})
			mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/instances/" {
					t.Errorf("unexpected target %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if label == "" {
					_, _ = w.Write([]byte(vasttest.Inventory(`[]`)))
					return
				}
				// Another managed instance appears after the check before rental.
				rows := []vast.Instance{{ID: 77, Label: "vastly-unrelated", DPHTotal: .20, ActualStatus: "running"}}
				if deletes.Load() == 0 {
					rows = append(rows, vast.Instance{ID: 55, Label: label, DPHTotal: tc.rate, ActualStatus: tc.status})
				} else {
					verified.Add(1)
				}
				_, _ = w.Write([]byte(vasttest.Inventory(rows)))
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out bytes.Buffer
			rt := Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: &out, Stderr: &out}
			err = rt.Up(UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.20, Timeout: 3 * time.Second, EnvPath: filepath.Join(dir, ".env")})
			if err == nil || details.Load() != 1 || deletes.Load() != 1 || verified.Load() < 2 || strings.Contains(out.String(), "endpoint ready") {
				t.Fatalf("details %d, deletes %d, verification %d: %v %s", details.Load(), deletes.Load(), verified.Load(), err, out.String())
			}
			if tc.status == "loading" && !strings.Contains(err.Error(), "rate") {
				t.Fatalf("expected price rejection: %v", err)
			}
			if tc.status == "running" && !errors.Is(err, vast.ErrInventory) {
				t.Fatalf("expected identity rejection: %v", err)
			}
			if err := listener.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if conn, err := listener.Accept(); err == nil {
				_ = conn.Close()
				t.Fatal("contacted SSH before validating the instance")
			} else if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal(err)
			}
			if st, err := Load(); err != nil || st != nil {
				t.Fatalf("expected verified cleanup, load error %v", err)
			}
		})
	}
}

func TestStatusReportsActualAndOriginalQuote(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	mux := p0Mux(t, nil)
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) {
		row := fmt.Sprintf(`{"id":55,"label":"vastly-owned","actual_status":"running","dph_total":1.27,"start_date":%d}`, time.Now().Add(-time.Hour).Unix())
		_, _ = w.Write([]byte(vasttest.Inventory("[" + row + "]")))
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var out bytes.Buffer
	rt := Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: &out, Stderr: &out}
	if err := Save(&State{InstanceID: 55, Label: "vastly-owned", DPHTotal: .20, Quote: .20, Account: rt.account()}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Status(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"actual $1.27/hr", "initial quote $0.2/hr", "spent~$1.27"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %s", want, out.String())
		}
	}
}
