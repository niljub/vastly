package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
)

const (
	dropReply = -1
	holdReply = -2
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
		{"truncated success 200", `{"success":true,"new_contr`, 200, false, true},
		{"lost response", "", dropReply, false, true},
		{"no response before timeout", "", holdReply, false, true},
		{"proxy failure 502", `{"success":false,` + ask410 + `}`, 502, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			first, second := 0, 0
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				first++
				switch tc.status {
				case dropReply:
					panic(http.ErrAbortHandler)
				case holdReply:
					_, _ = io.Copy(io.Discard, r.Body) // Detect the disconnect.
					<-r.Context().Done()
					return
				}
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
			if tc.status == holdReply {
				opt.Timeout = time.Second
			}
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
// was ready, already deleting or listed before may be cleared when its instance is gone.
// The replies were observed on destroyed contracts. Vast sends no 404 for them,
// but does for an invalid key.
func TestDownAllRecoversVanishedLease(t *testing.T) {
	const gone = `{"instances": null}`
	const invalidKey = `{"success":false,"error":"auth_error","msg":"Invalid user key"}`
	for _, tc := range []struct {
		name   string
		state  State
		detail int
		reply  string
		clear  bool
	}{
		{"ready", State{InstanceID: 55, Ready: true}, 200, gone, true},
		{"deletion pending", State{InstanceID: 55, Deleting: true}, 200, gone, true},
		{"detail unavailable", State{InstanceID: 55, Ready: true}, 502, gone, false},
		{"invalid key", State{InstanceID: 55, Ready: true}, 404, invalidKey, false},
		{"unexplained 404", State{InstanceID: 55, Ready: true}, 404, "", false},
		{"failed envelope", State{InstanceID: 55, Ready: true}, 200, `{"success":false,"instances":null}`, false},
		{"missing field", State{InstanceID: 55, Ready: true}, 200, `{"success":true}`, false},
		{"empty list", State{InstanceID: 55, Ready: true}, 200, `{"instances":[]}`, false},
		{"crashed before ready", State{InstanceID: 55, Seen: true}, 200, gone, true},
		{"never listed", State{InstanceID: 55}, 200, gone, false},
		{"label only", State{Ready: true, Seen: true}, 200, gone, false},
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
					_, _ = io.WriteString(w, tc.reply)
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

func TestDamagedRecoveryFilesStopEverySideEffect(t *testing.T) {
	const label = "vastly-old"
	for _, tc := range []struct{ name, file, data string }{
		{"truncated lease", "state.json", `{"instance_id":55,"lab`},
		{"empty lease", "state.json", ""},
		{"null lease", "state.json", "null"},
		{"foreign label", "state.json", `{"instance_id":55,"label":"other"}`},
		{"negative id", "state.json", `{"instance_id":-1,"label":"vastly-old"}`},
		{"other account", "state.json", `{"instance_id":55,"label":"vastly-old","account":"other"}`},
		{"truncated journal", "cleanup.json", `{"pending":`},
		{"journal of other account", "cleanup.json", `{"account":"other","pending":{"55":"vastly-old"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			path := filepath.Join(dir, tc.file)
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("sent %s %s", r.Method, r.URL.Path)
				}
				_, _ = io.WriteString(w, `{"instances":[{"id":55,"label":"`+label+`","actual_status":"running"}]}`)
			}))
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			for name, run := range map[string]func() error{
				"up": func() error {
					return rt.Up(UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.2, Timeout: time.Second, EnvPath: filepath.Join(dir, ".env")})
				},
				"down":       func() error { return rt.Down(false) },
				"down --all": func() error { return rt.Down(true) },
			} {
				if run() == nil {
					t.Errorf("%s ignored damaged recovery data", name)
				}
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != tc.data {
				t.Fatalf("recovery file changed to %q (%v)", got, err)
			}
		})
	}
}

// One failed deletion must neither hide others nor stop them.
func TestDownAllAttemptsAndRecordsEachTarget(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	rows := map[string]string{"11": "vastly-a", "12": "vastly-b", "13": "vastly-c", "14": "unrelated"}
	var deletes []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v0/instances/"), "/")
		if r.Method == http.MethodDelete {
			deletes = append(deletes, id)
			if id == "12" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			delete(rows, id)
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		list := []string{}
		for id, label := range rows {
			list = append(list, `{"id":`+id+`,"label":"`+label+`","actual_status":"running"}`)
		}
		_, _ = io.WriteString(w, `{"instances":[`+strings.Join(list, ",")+`]}`)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var shown []int64
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}, ConfirmAll: func(ids []int64) error { shown = ids; return nil }}
	err := rt.Down(true)
	if err == nil || !strings.Contains(err.Error(), "vastly down 12") || strings.Join(deletes, ",") != "11,12,13" || !slices.Equal(shown, []int64{11, 12, 13}) {
		t.Fatalf("shown=%v deletes=%v err=%v", shown, deletes, err)
	}
	if j, err := rt.readCleanup(); err != nil || len(j.Pending) != 1 || j.Pending[12] != "vastly-b" {
		t.Fatalf("pending %+v, %v", j, err)
	}
}

func TestMalformedSSHEndpointIsCleanedUp(t *testing.T) {
	for _, endpoint := range []string{
		`"ssh_host":"","ssh_port":22`, `"ssh_host":null,"ssh_port":null`, `"ssh_host":"127.0.0.1","ssh_port":0`,
		`"ssh_host":"127.0.0.1","ssh_port":70000`, `"ssh_host":"127.0.0.1","ssh_port":-1`,
		`"ssh_host":"[::1","ssh_port":22`, `"ssh_host":"bad host/%zz","ssh_port":22`,
	} {
		t.Run(endpoint, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			label, creates, deletes := "", 0, 0
			row := func() string {
				return `{"id":55,"label":"` + label + `","actual_status":"running","dph_total":0.42,` + endpoint + `}`
			}
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
			mux.HandleFunc("/api/v0/asks/", func(w http.ResponseWriter, r *http.Request) {
				creates++
				var req vast.CreateRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				label = req.Label
				_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, _ *http.Request) {
				list := ""
				if deletes == 0 {
					list = row()
				}
				_, _ = io.WriteString(w, `{"instances":[`+list+`]}`)
			})
			mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletes++
					_, _ = io.WriteString(w, `{"success":true}`)
					return
				}
				_, _ = io.WriteString(w, `{"instances":`+row()+`}`)
			})
			srv := serializedProvider(mux)
			defer srv.Close()
			var out bytes.Buffer
			env := filepath.Join(dir, ".env")
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: &out, Stderr: &out}
			err := rt.Up(UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.2, Timeout: time.Second, EnvPath: env})
			st, loadErr := Load()
			_, statErr := os.Stat(env)
			if err == nil || creates != 1 || deletes != 1 || st != nil || loadErr != nil || !os.IsNotExist(statErr) || strings.Contains(out.String(), "endpoint ready") {
				t.Fatalf("creates=%d deletes=%d lease=%+v env=%v err=%v\n%s", creates, deletes, st, statErr, err, out.String())
			}
		})
	}
}

// A new contract may not be visible yet. Startup keeps polling through that.
func TestUpPollsUntilContractIsVisible(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	label, polls, deleted := "", 0, false
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, _ *http.Request) {
		if label == "" || deleted {
			_, _ = io.WriteString(w, `{"instances":[]}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"instances":[{"id":55,"label":%q,"actual_status":"exited"}]}`, label)
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = true
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		if polls++; polls == 1 {
			_, _ = io.WriteString(w, `{"instances": null}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"instances":{"id":55,"label":%q,"actual_status":"exited","dph_total":0.42}}`, label)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	err := rt.Up(upOptions(dir))
	if err == nil || !strings.Contains(err.Error(), "entered status exited") || polls != 2 || !deleted {
		t.Fatalf("polls=%d deleted=%t err=%v", polls, deleted, err)
	}
}
