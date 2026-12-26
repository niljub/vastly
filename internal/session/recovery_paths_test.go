package session

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/envfile"
	"github.com/niljub/vastly/internal/vast"
)

// Replies as documented at docs.vast.ai/api-reference/instances/create-instance.
const (
	noSuchAsk404   = `{"success":false,"error":"invalid_args","msg":"error 404/3603: no_such_ask Instance type by id 1234567 is not available.","ask_id":1234567}`
	noSuchAsk410   = `{"success":false,"error":"no_such_ask","msg":"error 410/3907: no_such_ask Instance type 1234567 is no longer available.","ask_id":1234567}`
	invalidArgs400 = `{"success":false,"error":"invalid_args","msg":"error 400/3467: Invalid args: 'id' is required and must be a valid offer ID","ask_id":1234567}`
	notYours403    = `{"success":false,"error":"invalid_args","msg":"error 403/3586: Offer 1234567 is not your own. Hosts can only rent their own machines.","ask_id":1234567}`
	tooFrequent429 = `{"detail":"API requests too frequent endpoint threshold=4.5"}`
)

func upOptions(t *testing.T, dir string) UpOptions {
	t.Helper()
	m, err := catalog.Lookup("qwen2.5-coder-7b")
	if err != nil {
		t.Fatal(err)
	}
	return UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 6 * time.Second, EnvPath: filepath.Join(dir, ".env")}
}

// Vast documents a null actual_status while an instance is provisioned.
func TestUpPollsAndDeletesProvisioningInstance(t *testing.T) {
	for _, tc := range []struct {
		name, final string
		polls       int
	}{
		{"becomes exited", `"exited"`, 2},
		{"stays null until timeout", "null", 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			label, polls, deletes := "", 0, 0
			row := func() string {
				status := "null"
				if polls >= tc.polls {
					status = tc.final
				}
				return fmt.Sprintf(`{"id":55,"label":%q,"actual_status":%s,"status_msg":null,"ssh_host":null,"dph_total":0.42}`, label, status)
			}
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				var req vast.CreateRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				label = req.Label
				_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				if deletes > 0 {
					_, _ = io.WriteString(w, `{"instances":[]}`)
					return
				}
				fmt.Fprintf(w, `{"instances":[%s]}`, row())
			})
			mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
					_, _ = io.WriteString(w, `{"success":true}`)
					return
				}
				polls++
				fmt.Fprintf(w, `{"instances":%s}`, row())
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			opt := upOptions(t, dir)
			opt.Timeout = 3 * time.Second
			err := rt.Up(opt)
			if err == nil || polls < 2 || deletes != 1 {
				t.Fatalf("polls=%d deletes=%d err=%v", polls, deletes, err)
			}
			if st, err := Load(); err != nil || st != nil {
				t.Fatalf("lease left after verified cleanup: %+v, %v", st, err)
			}
		})
	}
}

// A row with a null status is still a present, billable instance.
func TestProvisioningInstanceIsNeverProofOfAbsence(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	oldWait := verifyGoneWait
	verifyGoneWait = 400 * time.Millisecond
	defer func() { verifyGoneWait = oldWait }()
	if err := Save(&State{InstanceID: 55, Label: "vastly-test"}); err != nil {
		t.Fatal(err)
	}
	deletes := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"instances":[{"id":55,"label":"vastly-test","actual_status":null}]}`)
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
		}
		_, _ = io.WriteString(w, `{"success":true}`)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := rt.Down(false); err == nil || deletes != 1 {
		t.Fatalf("deletes=%d err=%v", deletes, err)
	}
	if st, err := Load(); err != nil || st == nil || st.InstanceID != 55 {
		t.Fatalf("cleared a lease that is still listed: %+v, %v", st, err)
	}
}

func TestCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		status      int
		next, kept  bool // try the next offer, keep the lease for recovery
	}{
		{"404 no_such_ask", noSuchAsk404, 404, true, false},
		{"410 no_such_ask", noSuchAsk410, 410, true, false},
		{"400 invalid_args", invalidArgs400, 400, false, false},
		{"403 not your own", notYours403, 403, false, false},
		{"429", tooFrequent429, 429, false, false},
		{"404 with success", strings.Replace(noSuchAsk404, "false", "true", 1), 404, false, true},
		{"410 with contract", strings.Replace(noSuchAsk410, `"ask_id"`, `"new_contract"`, 1), 410, false, true},
		{"404 with an unreadable contract", strings.Replace(noSuchAsk404, `"ask_id":1234567`, `"new_contract":"77"`, 1), 404, false, true},
		{"409", noSuchAsk410, 409, false, true},
		{"404 without a Vast error", `<html>not found</html>`, 404, false, true},
		{"408", noSuchAsk404, 408, false, true},
		{"502", noSuchAsk410, 502, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			first, second := 0, 0
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				first++
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			})
			mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
				second++
				w.WriteHeader(http.StatusUnauthorized) // stop at a definitive refusal
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v0/instances/" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, `{"instances":[]}`)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			err := rt.Up(upOptions(t, dir))
			if err == nil || first != 1 || (second == 1) != tc.next {
				t.Fatalf("creates %d/%d, err %v", first, second, err)
			}
			st, loadErr := Load()
			if loadErr != nil || (st != nil) != tc.kept {
				t.Fatalf("lease %+v, load error %v, up error %v", st, loadErr, err)
			}
			if tc.kept {
				if err := rt.Down(false); err == nil {
					t.Fatal("down resolved an ambiguous create without evidence")
				}
			} else if err := rt.Down(false); err != nil {
				t.Fatalf("refused create blocks down: %v", err)
			}
		})
	}
}

// vanishedProvider has no trace of instance 447. detail is its detail status.
func vanishedProvider(t *testing.T, detail int, inventories *int) *http.ServeMux {
	t.Helper()
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, invalidArgs400)
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v0/instances/" {
			http.NotFound(w, r) // includes ID 0
			return
		}
		*inventories++
		_, _ = io.WriteString(w, `{"instances":[{"id":9,"label":"other","actual_status":"running"}]}`)
	})
	mux.HandleFunc("/api/v0/instances/447/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			t.Error("sent DELETE for an instance that is not listed")
		}
		w.WriteHeader(detail)
	})
	return mux
}

func TestVanishedInstanceClearsLease(t *testing.T) {
	var confirmed []int64
	for name, run := range map[string]func(*Runtime, UpOptions) error{
		"down":       func(rt *Runtime, _ UpOptions) error { return rt.Down(false) },
		"down ID":    func(rt *Runtime, _ UpOptions) error { return rt.DownID(false, 447) },
		"down --all": func(rt *Runtime, _ UpOptions) error { return rt.Down(true) },
		"replace": func(rt *Runtime, opt UpOptions) error {
			opt.ReplaceID = 447
			if err := rt.Up(opt); err == nil || !strings.Contains(err.Error(), "error 400/3467") {
				return fmt.Errorf("replacement never reached create: %w", err)
			}
			return nil
		},
	} {
		for _, detail := range []int{http.StatusNotFound, http.StatusBadGateway} {
			t.Run(fmt.Sprintf("%s detail %d", name, detail), func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("VASTLY_CONFIG_DIR", dir)
				inventories := 0
				srv := serializedProvider(vanishedProvider(t, detail, &inventories))
				defer srv.Close()
				confirmed = nil
				rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}, ConfirmAll: func(ids []int64) error { confirmed = ids; return nil }}
				opt := upOptions(t, dir)
				// "down ID" also covers a lease that never became ready.
				st := &State{InstanceID: 447, Label: "vastly-old", Account: rt.account(), Ready: name != "down ID", Model: "qwen", APIKey: "vk-old", BaseURL: "http://127.0.0.1:9/v1", EnvPath: opt.EnvPath}
				if err := Save(st); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(opt.EnvPath, []byte("KEEP=1\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := envfile.WriteOwned(opt.EnvPath, st.endpoint()); err != nil {
					t.Fatal(err)
				}
				err := run(rt, opt)
				left, loadErr := Load()
				env, readErr := os.ReadFile(opt.EnvPath)
				if loadErr != nil || readErr != nil {
					t.Fatal(loadErr, readErr)
				}
				if detail != http.StatusNotFound {
					if err == nil || left == nil || !strings.Contains(string(env), "vk-old") {
						t.Fatalf("cleared without a 404: lease %+v, err %v", left, err)
					}
					return
				}
				if err != nil || left != nil || string(env) != "KEEP=1\n" || inventories < 2 {
					t.Fatalf("inventories=%d lease=%+v env=%q err=%v", inventories, left, env, err)
				}
				if name == "down --all" && (len(confirmed) != 1 || confirmed[0] != 447) {
					t.Fatalf("confirmed %v", confirmed)
				}
			})
		}
	}
}

func TestVanishedInstanceWithoutIDStaysUnresolved(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
		inventories := 0
		srv := serializedProvider(vanishedProvider(t, http.StatusNotFound, &inventories))
		defer srv.Close()
		if err := Save(&State{Label: "vastly-old"}); err != nil {
			t.Fatal(err)
		}
		rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
		if err := rt.Down(all); err == nil {
			t.Fatalf("all=%t resolved an ambiguous create", all)
		}
		if st, err := Load(); err != nil || st == nil {
			t.Fatalf("all=%t dropped the recovery label: %v", all, err)
		}
	}
}

// A contract can be missing from the API right after create. Until this
// process has seen it once, absence only means that it is not visible yet.
func TestUpKeepsLeaseForInstanceNeverSeen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"instances":[]}`)
	})
	mux.HandleFunc("/api/v0/instances/55/", http.NotFound)
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	opt := upOptions(t, dir)
	opt.Timeout = time.Second
	if err := rt.Up(opt); err == nil {
		t.Fatal("expected timeout")
	}
	if st, err := Load(); err != nil || st == nil || st.InstanceID != 55 {
		t.Fatalf("dropped a contract that may still appear: %+v, %v", st, err)
	}
}

// After a crash an unrelated process can reuse the PID in up.pid.
func TestRecycledPIDDoesNotBlockRecovery(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprintf("replace=%t", replace), func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			writeForeignPID(t, dir)
			deleted := false
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, invalidArgs400)
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				if deleted {
					_, _ = io.WriteString(w, `{"instances":[]}`)
					return
				}
				_, _ = io.WriteString(w, `{"instances":[{"id":447,"label":"vastly-old","actual_status":"running"}]}`)
			})
			mux.HandleFunc("/api/v0/instances/447/", func(w http.ResponseWriter, r *http.Request) {
				deleted = r.Method == http.MethodDelete
				_, _ = io.WriteString(w, `{"success":true}`)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out strings.Builder
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: &out, Stderr: ioDiscard{}}
			if err := Save(&State{InstanceID: 447, Label: "vastly-old", Account: rt.account(), Ready: true, BaseURL: "http://127.0.0.1:9/v1"}); err != nil {
				t.Fatal(err)
			}
			if err := rt.Status(); err != nil || !strings.Contains(out.String(), "may be orphaned") || strings.Contains(out.String(), "endpoint http") {
				t.Fatalf("status trusted a recycled PID: %v %s", err, out.String())
			}
			var err error
			if replace {
				opt := upOptions(t, dir)
				opt.ReplaceID = 447
				if err = rt.Up(opt); err != nil && strings.Contains(err.Error(), "error 400/3467") {
					err = nil
				}
			} else {
				err = rt.Down(false)
			}
			if st, loadErr := Load(); err != nil || !deleted || loadErr != nil || st != nil {
				t.Fatalf("deleted=%t lease=%+v err=%v", deleted, st, err)
			}
		})
	}
}

// writeForeignPID records a live process that is not a vastly owner.
func writeForeignPID(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestForeignProcess$")
	cmd.Env = append(os.Environ(), "VASTLY_FOREIGN_PROCESS=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	if err := os.WriteFile(filepath.Join(dir, "up.pid"), fmt.Appendf(nil, "%d\n", cmd.Process.Pid), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestForeignProcess(t *testing.T) {
	if os.Getenv("VASTLY_FOREIGN_PROCESS") == "" {
		t.Skip("helper for writeForeignPID")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}
