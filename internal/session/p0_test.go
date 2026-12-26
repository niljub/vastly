package session

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
)

func TestInterruptDuringDelayedCreateCleansLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	label := ""
	destroyed := false
	creates := 0
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates++
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		label = req.Label
		mu.Unlock()
		close(started)
		<-release
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !destroyed && label != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: label, ActualStatus: "loading", DPHTotal: 0.42}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			destroyed = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if !destroyed && label != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 55, Label: label, ActualStatus: "loading", DPHTotal: 0.42}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := serializedProvider(mux)
	defer srv.Close()

	interrupt := make(chan struct{})
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}, Interrupt: interrupt}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	done := make(chan error, 1)
	go func() {
		done <- rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 3 * time.Second, EnvPath: filepath.Join(dir, ".env"), Hold: false})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("up exited before create: %v", err)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("no create")
	}
	close(interrupt)
	close(release)
	err := <-done
	if err == nil {
		t.Fatal("expected interrupt error")
	}
	mu.Lock()
	defer mu.Unlock()
	if !destroyed {
		st, _ := Load()
		if st == nil || (st.InstanceID == 0 && st.Label == "") {
			t.Fatalf("interrupted create left rental without destroy or state: %v", err)
		}
	}
	if creates != 1 {
		t.Fatalf("creates=%d", creates)
	}
}

func TestInterruptDuringReplacementDoesNotLeaveSecondRental(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	started := make(chan struct{})
	release := make(chan struct{})
	creates := map[int64]int{}
	destroyed := map[int64]bool{}
	labels := map[int64]string{}
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates[7]++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"msg":"offer 7 is no longer available"}`))
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		creates[9]++
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		labels[9] = req.Label
		close(started)
		<-release
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 77})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		list := []vast.Instance{}
		if labels[9] != "" && !destroyed[77] {
			list = append(list, vast.Instance{ID: 77, Label: labels[9], ActualStatus: "loading", DPHTotal: 0.5})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": list})
	})
	mux.HandleFunc("/api/v0/instances/77/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed[77] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if !destroyed[77] && labels[9] != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 77, Label: labels[9], ActualStatus: "loading", DPHTotal: 0.5}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	interrupt := make(chan struct{})
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}, Interrupt: interrupt}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	done := make(chan error, 1)
	go func() {
		done <- rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 3 * time.Second, EnvPath: filepath.Join(dir, ".env"), MaxRetries: 3})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("up returned before replacement create: %v", err)
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("timed out waiting for replacement create")
	}
	close(interrupt)
	close(release)
	if err := <-done; err == nil {
		t.Fatal("expected interrupt")
	}
	if creates[9] != 1 {
		t.Fatalf("replacement creates=%v", creates)
	}
	if !destroyed[77] {
		st, _ := Load()
		if st == nil || st.InstanceID != 77 {
			t.Fatal("replacement rental was neither destroyed nor recorded")
		}
	}
}

func TestDownKeepsStateWhenVerificationUnavailable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	if err := Save(&State{InstanceID: 55, Label: "vastly-test"}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"success":false}`))
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: "vastly-test", ActualStatus: "running"}}})
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var errBuf bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: &errBuf}
	if err := rt.Down(false); err == nil {
		t.Fatal("expected nonzero verification failure")
	}
	st, _ := Load()
	if st == nil || st.InstanceID != 55 {
		t.Fatal("state cleared after unverified delete")
	}
	if !strings.Contains(errBuf.String(), "vastly down") && !strings.Contains(errBuf.String(), "Vast console") {
		t.Fatalf("missing recovery hint: %s", errBuf.String())
	}
}

func TestVerifyGoneAuthoritativeCases(t *testing.T) {
	cases := []struct {
		name    string
		list    http.HandlerFunc
		wantErr bool
	}{
		{"genuine absent", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
		}, false},
		{"status destroyed", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, ActualStatus: "destroyed"}}})
		}, false},
		{"still present", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, ActualStatus: "running"}}})
		}, true},
		{"forbidden", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}, true},
		{"unavailable", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, true},
		{"malformed", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"instances":`))
		}, true},
		{"missing status envelope", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		}, true},
	}
	old := verifyGoneWait
	verifyGoneWait = 400 * time.Millisecond
	defer func() { verifyGoneWait = old }()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
			mux.HandleFunc("/api/v0/instances/", tc.list)
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "k")}
			err := rt.verifyGone(55)
			if tc.wantErr && err == nil {
				t.Fatal("expected verification failure")
			}
			if !tc.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCreateWithoutIDDoesNotRentReplacement(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := map[int64]int{}
	label := ""
	destroyed := false
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates[7]++
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 0, Msg: "accepted"})
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		creates[9]++
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 99})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if label != "" && !destroyed {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: label, ActualStatus: "loading", DPHTotal: 0.42}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if !destroyed && label != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 55, Label: label, ActualStatus: "loading", DPHTotal: 0.42}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env"), MaxRetries: 3})
	if err == nil {
		t.Fatal("expected unresolved create to stop")
	}
	if creates[7] != 1 || creates[9] != 0 {
		t.Fatalf("replacement create started: %v err=%v", creates, err)
	}
}

func TestFailedCleanupDoesNotRentReplacement(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := map[int64]int{}
	var label string
	var deletes int
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates[7]++
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		creates[9]++
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 99})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if label == "" {
			_, _ = w.Write([]byte(`{"instances":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.42}}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"success":false,"msg":"delete failed"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.42}})
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var errBuf bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: &errBuf}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env"), MaxRetries: 3})
	if err == nil {
		t.Fatal("expected cleanup failure")
	}
	if creates[7] != 1 || deletes == 0 {
		t.Fatalf("missing create or failed DELETE: creates=%v deletes=%d err=%v", creates, deletes, err)
	}
	if creates[9] != 0 {
		t.Fatalf("replacement create after failed cleanup: %v", creates)
	}
	st, _ := Load()
	if st == nil || st.InstanceID != 55 {
		t.Fatal("state not kept after failed cleanup")
	}
	if !strings.Contains(errBuf.String(), "vastly down") {
		t.Fatalf("missing down hint: %s", errBuf.String())
	}
}

func TestStaleInventoryKeepsRecoveryLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	label := ""
	lists := 0
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_, _ = w.Write([]byte(`not-json`))
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		t.Error("replacement create must not start")
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if label == "" {
			_, _ = w.Write([]byte(`{"instances":[]}`))
			return
		}
		lists++
		if lists == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: label, ActualStatus: "running"}}})
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	if err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")}); err == nil {
		t.Fatal("expected unresolved create")
	}
	st, _ := Load()
	if st == nil || st.Label == "" || st.Label != label {
		t.Fatal("stale inventory dropped the recovery label")
	}
}

func TestFailedInventoryEnvelopeDoesNotVerifyDeletion(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	oldWait := verifyGoneWait
	verifyGoneWait = 400 * time.Millisecond
	defer func() { verifyGoneWait = oldWait }()
	var label string
	deleted := false
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if label == "" {
			_, _ = w.Write([]byte(`{"instances":[]}`))
			return
		}
		if !deleted {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.42}}})
			return
		}
		_, _ = w.Write([]byte(`{"success":false,"instances":[]}`))
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if !deleted {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.42}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	if err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")}); err == nil {
		t.Fatal("expected verification failure")
	}
	st, _ := Load()
	if !deleted || st == nil || st.InstanceID != 55 {
		t.Fatal("failed inventory envelope cleared recovery state")
	}
}

func TestRestartReconcilesRecordedRental(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace int64
	}{
		{"no implicit replacement even with yes", 0},
		{"explicit replacement", 447},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
			creates, deleted, verified := 0, false, 0
			active := &vast.Instance{ID: 447, Label: "vastly-old", ActualStatus: "running", DPHTotal: 0.42}
			mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
				creates++
				if !deleted || verified < 2 {
					t.Error("created a replacement before verifying deletion of 447")
				}
				var req vast.CreateRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				active = &vast.Instance{ID: 448, Label: req.Label, ActualStatus: "exited", DPHTotal: 0.42}
				_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 448})
			})
			mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
				rows := []vast.Instance{}
				if active != nil {
					rows = append(rows, *active)
				} else if deleted {
					verified++
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"instances": rows})
			})
			for path, id := range map[string]int64{"/api/v0/instances/447/": 447, "/api/v0/instances/448/": 448} {
				mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
					if active == nil || active.ID != id {
						http.NotFound(w, r)
						return
					}
					if r.Method == http.MethodDelete {
						if id == 447 {
							deleted = true
						}
						active = nil
						_, _ = w.Write([]byte(`{"success":true}`))
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"instances": active})
				})
			}
			srv := serializedProvider(mux)
			defer srv.Close()
			rt := &Runtime{Vast: vast.New(srv.URL, "test-provider"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			if err := Save(&State{InstanceID: 447, Label: "vastly-old", Model: "qwen", Account: rt.account()}); err != nil {
				t.Fatal(err)
			}
			m, _ := catalog.Lookup("qwen2.5-coder-7b")
			err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, ReplaceID: tc.replace, Timeout: 4 * time.Second, EnvPath: filepath.Join(dir, ".env")})
			if tc.replace == 0 {
				st, loadErr := Load()
				if err == nil || deleted || creates != 0 || loadErr != nil || st == nil || st.InstanceID != 447 {
					t.Fatalf("implicit restart changed rental: creates=%d deleted=%t err=%v", creates, deleted, err)
				}
			} else if !deleted || creates != 1 || active != nil {
				t.Fatalf("explicit replacement: creates=%d deleted=%t active=%t err=%v", creates, deleted, active != nil, err)
			}
		})
	}
}

func TestRejectedCreateDoesNotDeleteUnrelatedID(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	deleted := int64(0)
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false,"new_contract":999,"msg":"rejected"}`))
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 999, Label: "other", ActualStatus: "running"}}})
	})
	mux.HandleFunc("/api/v0/instances/999/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = 999
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		}
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	_ = rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")})
	if deleted == 999 {
		t.Fatal("deleted unrelated instance from rejected create response")
	}
}

func TestDownWithoutSessionLeavesEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()
	original := "KEEP=1\nOPENAI_BASE_URL=http://user\n"
	if err := os.WriteFile(".env", []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}}
	if err := rt.Down(false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(".env")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != original {
		t.Fatalf("no-session down changed .env: %q", b)
	}
}

func TestStopRequestFileInterruptsLease(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	if err := WritePID(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ClearPID() }()
	rt := &Runtime{}
	lease, stop := rt.beginLease()
	defer stop()
	if err := requestStop(lease.owner); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if lease.interrupted.Load() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("stop request file did not interrupt the lease")
}

func TestDownWrongIDLeavesLiveSession(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	const owner = "local-session"
	release, err := acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := Save(&State{InstanceID: 447, Label: "vastly-live", Owner: owner}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			t.Error("wrong id destroyed live rental")
		}
		_, _ = w.Write([]byte(`{"instances":[{"id":447,"label":"vastly-live","actual_status":"running"}]}`))
	}))
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := rt.DownID(false, 999); err == nil {
		t.Fatal("down 999 must fail")
	}
	if stopRequested(owner) {
		t.Fatal("wrong id stopped the live up process")
	}
	if st, err := Load(); err != nil || st == nil || st.InstanceID != 447 {
		t.Fatal("wrong id cleared live session")
	}
}

func TestUpInterruptRemovesManagedEnvKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	envPath := filepath.Join(dir, ".env")
	original := "KEEP=1\nOPENAI_BASE_URL=http://127.0.0.1:9/v1\nOPENAI_API_KEY=vk-stale\nMODEL=old\n"
	if err := os.WriteFile(envPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	destroyed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if destroyed {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: "vastly-live", ActualStatus: "running"}}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 55, Label: "vastly-live", ActualStatus: "running"}})

	})
	srv := serializedProvider(mux)
	defer srv.Close()
	st := &State{InstanceID: 55, Label: "vastly-live", APIKey: "vk-stale", EnvPath: envPath, BaseURL: "http://127.0.0.1:9/v1", Model: "old"}
	if err := Save(st); err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := rt.destroyRecorded(st); err != nil {
		t.Fatal(err)
	}
	if !destroyed {
		t.Fatal("missing DELETE")
	}
	b, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "KEEP=1\n" {
		t.Fatalf("up shutdown left managed keys: %q", b)
	}
}

func TestUpInterruptKeepsEnvWhenDestroyUnresolved(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	envPath := filepath.Join(dir, ".env")
	original := "KEEP=1\nOPENAI_BASE_URL=http://127.0.0.1:9/v1\nOPENAI_API_KEY=vk-stale\nMODEL=old\n"
	if err := os.WriteFile(envPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "instances": []vast.Instance{}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	st := &State{InstanceID: 55, Label: "vastly-live", APIKey: "vk-stale", EnvPath: envPath, BaseURL: "http://127.0.0.1:9/v1", Model: "old"}
	if err := Save(st); err != nil {
		t.Fatal(err)
	}
	if err := rt.destroyRecorded(st); err == nil {
		t.Fatal("expected unresolved destroy")
	}
	b, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != original {
		t.Fatalf("unresolved destroy changed .env: %q", b)
	}
}

func TestDownReportsSessionStoppedByUp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	const owner = "active-owner"
	if err := Save(&State{InstanceID: 447, Label: "vastly-live", Owner: owner}); err != nil {
		t.Fatal(err)
	}
	release, err := acquire("session")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	gone := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer release()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if stopRequested(owner) {
				mu.Lock()
				gone = true
				mu.Unlock()
				if err := Clear(); err != nil {
					t.Error(err)
				}
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("no owned stop request")
	}()
	defer func() { <-done }()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			t.Error("down duplicated foreground cleanup")
		}
		if gone {
			if r.URL.Path != "/api/v0/instances/" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"instances":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"instances":[{"id":447,"label":"vastly-live","actual_status":"running"}]}`))
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var out bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: &out, Stderr: ioDiscard{}}
	if err := rt.Down(false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "stopped session; instance 447 destroyed") {
		t.Fatalf("expected stopped-session message, got %q", out.String())
	}
}

func TestDownIDDeletesOnlyThatInstance(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	if err := Save(&State{InstanceID: 447, Label: "vastly-old"}); err != nil {
		t.Fatal(err)
	}
	destroyed := map[int64]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		var list []vast.Instance
		if !destroyed[447] {
			list = append(list, vast.Instance{ID: 447, Label: "vastly-old", ActualStatus: "running"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": list})
	})
	mux.HandleFunc("/api/v0/instances/447/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed[447] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		}
	})
	mux.HandleFunc("/api/v0/instances/999/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed[999] = true
			t.Error("down 999 deleted an instance")
		}
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	if err := rt.DownID(false, 999); err == nil {
		t.Fatal("down 999 must error")
	}
	if destroyed[447] || destroyed[999] {
		t.Fatalf("wrong instance deleted: %v", destroyed)
	}
}

func TestPlainDownRefusesTwoMatches(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	if err := Save(&State{Label: "vastly-same"}); err != nil {
		t.Fatal(err)
	}
	destroyed := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{
			{ID: 1, Label: "vastly-same", ActualStatus: "running"},
			{ID: 2, Label: "vastly-same", ActualStatus: "running"},
		}})
	})
	mux.HandleFunc("/api/v0/instances/1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed++
		}
	})
	mux.HandleFunc("/api/v0/instances/2/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed++
		}
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	err := rt.Down(false)
	if err == nil || destroyed != 0 {
		t.Fatalf("plain down must refuse two matches, destroyed=%d err=%v", destroyed, err)
	}
	if !strings.Contains(err.Error(), "1") || !strings.Contains(err.Error(), "2") {
		t.Fatalf("refusal should list matches: %v", err)
	}
}

func TestCreate429DoesNotRetry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := 0
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42), p0Offer(9, 0.50)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"msg":"rate limited"}`))
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		creates++
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 99})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	if err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")}); err == nil {
		t.Fatal("expected rate limit error")
	}
	if creates != 1 {
		t.Fatalf("429 retried: creates=%d", creates)
	}
}

func p0Offer(id int64, price float64) vast.Offer {
	return vast.Offer{ID: id, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: price, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, MachineID: id * 10, HostID: id * 100}
}

func p0Mux(t *testing.T, offers []vast.Offer) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: offers})
	})
	mux.HandleFunc("/api/v0/ssh/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]map[string]string{})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	return mux
}

// Keep each synthetic response and its corresponding inventory mutation
// atomic, including when a canceled create overlaps a recovery request.
func serializedProvider(mux *http.ServeMux) *httptest.Server {
	var mu sync.Mutex
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
}
