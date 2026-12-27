package session

import (
	"bytes"
	"errors"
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
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

func upOptions(dir string) UpOptions {
	return UpOptions{Model: catalog.Defaults()[2], Yes: true, MaxPrice: 1.2, Timeout: 5 * time.Second, EnvPath: filepath.Join(dir, ".env")}
}

// inventoryProvider returns a fixed inventory and fails the test on any write.
// Its create is refused definitively, so only the count matters.
func inventoryProvider(t *testing.T, creates *int, reply string) *Runtime {
	t.Helper()
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/", func(w http.ResponseWriter, _ *http.Request) {
		*creates++
		w.WriteHeader(http.StatusUnauthorized)
	})
	handleInstances(mux, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("sent %s %s", r.Method, r.URL.Path)
		}
		if reply == "502" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, reply)
	})
	srv := serializedProvider(mux)
	t.Cleanup(srv.Close)
	return &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
}

func TestUpStopsBeforeRentingWhenSomethingExists(t *testing.T) {
	const row = `{"id":55,"label":"vastly-old","actual_status":"running","dph_total":0.42}`
	for _, tc := range []struct {
		name, reply string
		state       *State
		pending     map[int64]string
		replace     int64
		want        string // empty means a create is attempted
	}{
		{name: "nothing", reply: vasttest.Inventory(`[]`)},
		{name: "unmanaged only", reply: vasttest.Inventory(`[{"id":9,"label":"mine","actual_status":"running"}]`)},
		{name: "already destroyed", reply: vasttest.Inventory(`[{"id":55,"label":"vastly-old","actual_status":"destroyed"}]`)},
		{name: "managed without a record", reply: vasttest.Inventory(`[` + row + `]`), want: "vastly down ID"},
		{name: "stopped managed", reply: vasttest.Inventory(`[{"id":55,"label":"vastly-old","actual_status":"exited"}]`), want: "1 managed"},
		{name: "recorded", reply: vasttest.Inventory(`[` + row + `]`), state: &State{InstanceID: 55}, want: "vastly-old (id 55)"},
		{name: "crash before create reply", reply: vasttest.Inventory(`[` + row + `]`), state: &State{}, want: "vastly-old (id 0)"},
		{name: "recorded but invisible", reply: vasttest.Inventory(`[]`), state: &State{InstanceID: 55}, want: "unresolved"},
		{name: "pending cleanup", reply: vasttest.Inventory(`[]`), pending: map[int64]string{66: "vastly-x"}, want: "66"},
		{name: "replacement with another managed instance", reply: vasttest.Inventory(`[` + row + `,{"id":56,"label":"vastly-b","actual_status":"running"}]`), state: &State{InstanceID: 55}, replace: 55, want: "1 managed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			creates := 0
			rt := inventoryProvider(t, &creates, tc.reply)
			var out bytes.Buffer
			rt.Stdout = &out
			if tc.state != nil {
				tc.state.Label, tc.state.Account = "vastly-old", rt.account()
				if err := Save(tc.state); err != nil {
					t.Fatal(err)
				}
			}
			if tc.pending != nil {
				if err := (&cleanupJournal{Account: rt.account(), Pending: tc.pending}).save(); err != nil {
					t.Fatal(err)
				}
			}
			opt := upOptions(dir)
			opt.ReplaceID = tc.replace
			err := rt.Up(opt)
			if tc.want == "" {
				if err == nil || creates != 1 {
					t.Fatalf("creates=%d err=%v", creates, err)
				}
				return
			}
			if err == nil || creates != 0 || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "nothing was rented") {
				t.Fatalf("creates=%d err=%v", creates, err)
			}
			if strings.Contains(tc.reply, "vastly-") && !strings.Contains(out.String(), "MANAGED") {
				t.Fatalf("instances not shown:\n%s", out.String())
			}
			if st, err := Load(); err != nil || (st == nil) != (tc.state == nil) {
				t.Fatalf("lease record changed: %+v, %v", st, err)
			}
			if j, err := rt.readCleanup(); err != nil || len(j.Pending) != len(tc.pending) {
				t.Fatalf("cleanup journal changed: %+v, %v", j, err)
			}
		})
	}
}

func TestIncompleteInventoryStopsUpAndList(t *testing.T) {
	for _, reply := range []string{
		"502", ``, `null`, `{}`, `{"instances":null}`, `{"instances":[`,
		`{"success":false,"instances":[]}`,
		`{"instances":[]}`,
		strings.Replace(vasttest.EmptyInventory, "}", `},"has_more":true`, 1),
		vasttest.Page("[]", 0, "abc"),
		vasttest.Page("[]", 1, ""),
		vasttest.InvalidKey,
		vasttest.Inventory(`[{"label":"vastly-old","actual_status":"running"}]`),
		vasttest.Inventory(`[{"id":55,"label":"vastly-old"}]`),
	} {
		t.Run(reply, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("VASTLY_CONFIG_DIR", dir)
			creates := 0
			rt := inventoryProvider(t, &creates, reply)
			var out bytes.Buffer
			rt.Stdout = &out
			if err := rt.Up(upOptions(dir)); err == nil || creates != 0 || !strings.Contains(err.Error(), "nothing was rented") {
				t.Fatalf("creates=%d err=%v", creates, err)
			}
			if err := rt.List(); err == nil || out.Len() != 0 {
				t.Fatalf("listed an incomplete inventory: %v\n%s", err, out.String())
			}
		})
	}
}

func TestListShowsEveryActiveInstance(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := 0
	rt := inventoryProvider(t, &creates, vasttest.Inventory(`[
		{"id":11,"label":"vastly-a","actual_status":"running","dph_total":0.42},
		{"id":12,"label":"vastly-b","actual_status":"exited","dph_total":0.5},
		{"id":13,"label":"vastly-c","actual_status":null},
		{"id":14,"label":"my\u001b[2Jbox","actual_status":"running","dph_total":1.25},
		{"id":15,"label":null,"actual_status":"running","dph_total":0.1},
		{"id":16,"label":"vastly-d","actual_status":"destroyed","dph_total":0.1}]`))
	var out bytes.Buffer
	rt.Stdout = &out
	if err := Save(&State{InstanceID: 11, Label: "vastly-a", Account: rt.account()}); err != nil {
		t.Fatal(err)
	}
	if err := (&cleanupJournal{Account: rt.account(), Pending: map[int64]string{12: "vastly-b"}}).save(); err != nil {
		t.Fatal(err)
	}
	if err := rt.List(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		got = append(got, strings.Join(strings.Fields(line), " "))
	}
	want := []string{
		"ID STATUS $/HR MANAGED LABEL",
		"11 running 0.42 yes (recorded lease) vastly-a",
		"12 exited 0.5 yes (cleanup pending) vastly-b",
		"13 provisioning unknown yes vastly-c",
		"14 running 1.25 no my?[2Jbox",
		"15 running 0.1 no",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", out.String())
	}
	// A damaged record must neither hide billable instances nor pass silently.
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := rt.List(); err == nil || !strings.Contains(out.String(), "vastly-a") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
}

func TestConcurrentUpRentsOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	const n = 4
	refused := make(chan struct{}, n)
	creates := 0
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, _ *http.Request) {
		creates++
		for range n - 1 { // Hold the request until every rival has been refused.
			select {
			case <-refused:
			case <-time.After(3 * time.Second):
				t.Error("a rival up was not refused")
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, vasttest.Inventory(`[]`))
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	results := make(chan error, n)
	for range n {
		go func() {
			rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
			opt := upOptions(dir)
			opt.Timeout = 15 * time.Second
			err := rt.Up(opt)
			if errors.Is(err, errBusy) {
				refused <- struct{}{}
			}
			results <- err
		}()
	}
	busy := 0
	for range n {
		if errors.Is(<-results, errBusy) {
			busy++
		}
	}
	if creates != 1 || busy != n-1 {
		t.Fatalf("creates=%d busy=%d", creates, busy)
	}
}

// Stale files can name a PID that now belongs to an unrelated process. It must
// neither count as a session nor receive a signal.
func TestStalePIDFilesAreOnlyDiagnostic(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	bystander := exec.Command(os.Args[0], "-test.run=^TestBystanderProcess$")
	bystander.Env = append(os.Environ(), "VASTLY_TEST_BYSTANDER=1")
	stdin, err := bystander.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := bystander.Start(); err != nil {
		t.Fatal(err)
	}
	pid := bystander.Process.Pid
	for name, data := range map[string]string{
		"session.lock": fmt.Sprintf("up pid %d\n", pid),
		"down.lock":    fmt.Sprintf("down pid %d\n", pid),
		"up.pid":       fmt.Sprintf("%d\n", pid), // written by earlier builds
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deletes := 0
	mux := http.NewServeMux()
	handleInstances(mux, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		rows := []vast.Instance{}
		if deletes == 0 {
			rows = append(rows, vast.Instance{ID: 55, Label: "vastly-old", ActualStatus: "running", DPHTotal: 0.42})
		}
		_, _ = w.Write([]byte(vasttest.Inventory(rows)))
	})
	srv := serializedProvider(mux)
	defer srv.Close()
	var out bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "fixture-key"), Stdout: &out, Stderr: &out}
	if err := Save(&State{InstanceID: 55, Label: "vastly-old", Account: rt.account(), Owner: "old", Ready: true, BaseURL: "http://127.0.0.1:9/v1"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Status(); err != nil || strings.Contains(out.String(), "active session") || strings.Contains(out.String(), "endpoint") {
		t.Fatalf("stale PID shown as a session: %v\n%s", err, out.String())
	}
	if err := rt.Up(upOptions(dir)); err == nil || errors.Is(err, errBusy) || deletes != 0 {
		t.Fatalf("up: deletes=%d err=%v", deletes, err)
	}
	if err := rt.Down(false); err != nil || deletes != 1 {
		t.Fatalf("down: deletes=%d err=%v", deletes, err)
	}
	// The bystander exits cleanly only if nothing has signalled it.
	_ = stdin.Close()
	if err := bystander.Wait(); err != nil {
		t.Fatalf("unrelated process was disturbed: %v", err)
	}
}

func TestBystanderProcess(t *testing.T) {
	if os.Getenv("VASTLY_TEST_BYSTANDER") != "1" {
		t.Skip("helper process")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestLockRecordsHolder(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	release, err := acquire("session", "up")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("up pid %d", os.Getpid())
	if _, err := acquire("session", "down"); !errors.Is(err, errBusy) || !strings.Contains(err.Error(), want) {
		t.Fatalf("contention error: %v", err)
	}
	if holder, active, err := activeUp(); err != nil || !active || holder != want {
		t.Fatalf("holder=%q active=%t err=%v", holder, active, err)
	}
	release()
	if _, active, err := activeUp(); err != nil || active {
		t.Fatalf("released lock still active: %v", err)
	}
	// down holds the same lock during recovery, but serves no endpoint.
	release, err = acquire("session", "down")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, active, err := activeUp(); err != nil || active {
		t.Fatalf("down reported as a session: %v", err)
	}
}

// Seeing the instance once is what later allows a vanished lease to be cleared,
// so it must be on disk before a crash can happen.
func TestFirstSightingIsPersisted(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	creates := 0
	rt := inventoryProvider(t, &creates, `{"instances":{"id":55,"label":"vastly-new","actual_status":"loading","dph_total":0.42}}`)
	st := &State{InstanceID: 55, Label: "vastly-new", Quote: 0.42}
	if _, err := rt.checkTerms(st); err != nil {
		t.Fatal(err)
	}
	if saved, err := Load(); err != nil || saved == nil || !saved.Seen {
		t.Fatalf("sighting not saved: %+v, %v", saved, err)
	}
	wrong := &State{InstanceID: 55, Label: "vastly-other", Quote: 0.42}
	if _, err := rt.checkTerms(wrong); err == nil || wrong.Seen {
		t.Fatal("a mismatched label counted as a sighting")
	}
}
