package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/mockssh"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
	"golang.org/x/crypto/ssh"
)

// Exercise main and real OS interruption at two separate SSH blocking points.
func TestCLISilentHandshakeCleanup(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "vastly")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}

	if packaged := os.Getenv("VASTLY_TEST_PACKAGED_CLI"); packaged != "" {
		binary = packaged
	}
	for _, stage := range []string{"pick-exit", "pick-decline", "pick-changed", "pick-gone", "pick-host", "pick-transfer", "pick-refused", "handshake", "session-open", "conflict-200", "conflict-409", "accepted-409", "partial-pages", "hangup", "crash", "ready", "ready-crash", "vanished", "invalid-key"} {
		t.Run(stage, func(t *testing.T) { interruptSSH(t, binary, stage) })
	}
}

func interruptSSH(t *testing.T, binary, stage string) {
	t.Helper()
	if stage == "hangup" && hangup() == nil {
		t.Skip("Unix signal")
	}
	dir := t.TempDir()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	server := &ssh.ServerConfig{NoClientAuth: true}
	server.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	connected := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if stage == "session-open" {
			transport, channels, requests, err := ssh.NewServerConn(conn, server)
			if err != nil {
				return
			}
			defer func() { _ = transport.Close() }()
			go ssh.DiscardRequests(requests)
			for channel := range channels {
				if channel.ChannelType() == "session" {
					// Do not acknowledge or reject the channel. Only closing the
					// transport will unblock the client's NewSession.
					close(connected)
					_ = transport.Wait()
					return
				}
				_ = channel.Reject(ssh.ConnectionFailed, "model still loading")
			}
			return
		}
		if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
			return
		}
		close(connected)
		_, _ = io.Copy(io.Discard, conn)
	}()

	const repo = "Qwen/Qwen2.5-Coder-7B-Instruct"
	sshPort, fingerprint := ln.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
	if strings.HasPrefix(stage, "ready") {
		model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				_, _ = fmt.Fprintf(w, `{"data":[{"id":%q}]}`, repo)
				return
			}
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"pong"}}]}`)
		}))
		defer model.Close()
		host, err := mockssh.Start(strings.TrimPrefix(model.URL, "http://"), func(string) int { return 0 })
		if err != nil {
			t.Fatal(err)
		}
		defer host.Close()
		sshPort, fingerprint = host.Port, host.Fingerprint
	}
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const size = 15231299616
	var mu sync.Mutex
	var creates, deletes, verified int
	var active *vast.Instance
	var badKey bool
	picking := strings.HasPrefix(stage, "pick-")
	var searches, keys int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		enc := json.NewEncoder(w)
		if !strings.HasPrefix(r.URL.Path, "/api/v0/") && !strings.HasPrefix(r.URL.Path, "/api/v1/") && r.Header.Get("Authorization") != "" {
			t.Error("public model request unexpectedly included credentials")
		}
		if badKey && strings.HasPrefix(r.URL.Path, "/api/v") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, vasttest.InvalidKey)
			return
		}
		switch r.URL.Path {
		case "/api/models/" + repo:
			_, _ = fmt.Fprintf(w, `{"id":%q,"sha":%q,"gated":false}`, repo, sha)
		case "/api/models/" + repo + "/tree/" + sha:
			_, _ = fmt.Fprintf(w, `[{"type":"file","path":"model.safetensors","size":%d}]`, size)
		case "/" + repo + "/raw/" + sha + "/config.json":
			_, _ = io.WriteString(w, `{"architectures":["Qwen2ForCausalLM"],"num_hidden_layers":28,"num_key_value_heads":4,"num_attention_heads":28,"hidden_size":3584,"max_position_embeddings":32768,"torch_dtype":"bfloat16"}`)
		case "/" + repo + "/resolve/" + sha + "/model.safetensors":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "x")
		case "/api/v0/bundles/":
			offers := []vast.Offer{{
				ID: 7, MachineID: 10, HostID: 11, GPURAM: 49152, GPUTotalRAM: 49152, GPUName: "L40S", NumGPUs: 1,
				ComputeCap: 890, CUDAMaxGood: 12.9, GPUMemBW: 864, Rentable: true, DiskSpace: 200,
				CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 800, DPHTotal: 0.42,
			}}
			if picking {
				searches++
				var query struct {
					Storage int `json:"allocated_storage"`
				}
				if json.NewDecoder(r.Body).Decode(&query) != nil || query.Storage != 100 {
					t.Error("wrong storage quote")
				}
				high, free := vast.Rate(1), vast.Rate(0)
				choice := offers[0]
				offers[0].InetDownCost = &high
				choice.ID, choice.HostID, choice.MachineID, choice.DPHTotal, choice.InetDownCost = 8, 12, 13, 0.5, &free
				if searches > 1 {
					switch stage {
					case "pick-changed":
						choice.DPHTotal = 0.51
					case "pick-host":
						choice.HostID++
					case "pick-transfer":
						choice.InetDownCost = &high
					case "pick-gone":
						choice.Rentable = false
					}
				}
				offers = append(offers, choice)
			}
			_ = enc.Encode(vast.SearchResponse{Offers: offers})
		case "/api/v0/asks/8/":
			creates++
			var req vast.CreateRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Disk != 100 {
				t.Error("wrong rental storage")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"success":false,"error":"invalid_args","msg":"offer unavailable"}`)
		case "/api/v0/ssh/":
			keys++
			_, _ = io.WriteString(w, `{"success":true,"ssh_keys":[]}`)
		case "/api/v0/asks/7/":
			creates++
			var req vast.CreateRequest
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Label == "" || strings.Contains(req.Onstart, "synthetic-hf") || req.Env["HF_TOKEN"] != "" || req.Env["HUGGING_FACE_HUB_TOKEN"] != "" {
				t.Error("invalid public model launch")
			}
			active = &vast.Instance{ID: 55, Label: req.Label, ActualStatus: "running", DPHTotal: 0.42, SSHHost: "127.0.0.1", SSHPort: sshPort}
			if stage == "accepted-409" {
				w.WriteHeader(409)
				_, _ = io.WriteString(w, `{"msg":"offer unavailable"}`)
				return
			}
			if stage == "partial-pages" {
				active.ActualStatus = "exited"
			}
			if strings.HasPrefix(stage, "conflict-") {
				if stage == "conflict-409" {
					w.WriteHeader(409)
				}
				_, _ = io.WriteString(w, `{"success":false,"new_contract":77,"error":"conflict"}`)
				return
			}
			_, _ = io.WriteString(w, `{"success":true,"new_contract":55}`)
		case "/api/v1/instances/":
			if stage == "partial-pages" && deletes > 0 {
				_, _ = io.WriteString(w, vasttest.Page("[]", 1, "next"))
				return
			}
			rows := []vast.Instance{}
			if active != nil {
				rows = append(rows, *active)
			} else if creates > 0 {
				verified++
			}
			_, _ = io.WriteString(w, vasttest.Inventory(rows))
		case "/api/v0/instances/55/":
			if r.Method == http.MethodDelete {
				deletes++
				if stage != "partial-pages" {
					active = nil
				}
				_, _ = io.WriteString(w, `{"success":true}`)
			} else if active == nil {
				_, _ = io.WriteString(w, vasttest.NoInstance)
			} else {
				_ = enc.Encode(map[string]any{"success": true, "instances": active})
			}
		case "/api/v0/instances/request_logs/55/":
			_, _ = io.WriteString(w, `{"success":false}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := filepath.Join(dir, "config")
	const original = "KEEP=1\nMODEL=existing\nOPENAI_BASE_URL=existing\nOPENAI_API_KEY=existing\n"
	envfile := filepath.Join(dir, ".env")
	if err := os.WriteFile(envfile, []byte("KEEP=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "USERPROFILE=" + dir, "VASTLY_CONFIG_DIR=" + cfg, "VASTLY_VAST_URL=" + srv.URL, "VASTLY_HF_URL=" + srv.URL, "VAST_API_KEY=synthetic-vast", "HF_TOKEN=synthetic-hf", "VASTLY_SSH_HOST_FINGERPRINT=" + fingerprint}
		return cmd
	}
	if picking {
		cmd := command("up", "qwen2.5-coder-7b", "--picker", "plain", "--duration", "10m", "--disk", "100")
		input := "h\nd\ne\nt\n8\ny\n"
		wantSearch, wantCreate := 2, 0
		switch stage {
		case "pick-exit":
			input = "h\nq\n"
			wantSearch = 1
		case "pick-decline":
			input = "8\nn\n"
			wantSearch = 1
		case "pick-refused":
			wantCreate = 1
		}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		mu.Lock()
		defer mu.Unlock()
		if err == nil || ctx.Err() != nil || searches != wantSearch || creates != wantCreate || (wantCreate == 0 && keys != 0) || deletes != 0 {
			t.Fatalf("searches=%d creates=%d keys=%d deletes=%d err=%v\n%s", searches, creates, keys, deletes, err, out)
		}
		text := string(out)
		if !strings.Contains(text, "10m0s usable") || !strings.Contains(text, "Offer 8 ") || strings.Index(text, "Offer 8 ") >= strings.Index(text, "Offer 7 ") || strings.Contains(text, "\x1b") {
			t.Fatalf("bad comparison: %s", out)
		}
		if stage != "pick-exit" && (!strings.Contains(text, "offer 8:") || !strings.Contains(text, "rent this GPU?")) {
			t.Fatalf("wrong selection: %s", out)
		}
		if stage == "pick-refused" && !strings.Contains(text, "selected offer 8 failed") {
			t.Fatalf("wrong refusal: %s", out)
		}
		return
	}
	up := command("up", "qwen2.5-coder-7b", "--yes", "--timeout", "1m")
	if strings.HasPrefix(stage, "conflict-") {
		for _, cmd := range []*exec.Cmd{up, command("down"), command("up", "qwen2.5-coder-7b", "--yes")} {
			if err := cmd.Run(); err == nil || ctx.Err() != nil {
				t.Fatalf("expected refusal: %v", err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		b, err := os.ReadFile(filepath.Join(cfg, "state.json"))
		var saved struct {
			ID    int64 `json:"instance_id"`
			Label string
		}
		if err != nil || json.Unmarshal(b, &saved) != nil || active == nil || saved.ID != 77 || saved.Label != active.Label || creates != 1 || deletes != 0 {
			t.Fatalf("conflict lost: saved=%d creates=%d deletes=%d", saved.ID, creates, deletes)
		}
		return
	}
	if stage == "partial-pages" || stage == "accepted-409" {
		if err := up.Run(); err == nil || ctx.Err() != nil {
			t.Fatal("expected failed startup")
		}
		if stage == "partial-pages" {
			if err := command("up", "qwen2.5-coder-7b", "--yes").Run(); err == nil {
				t.Fatal("replacement accepted")
			}
		}
		mu.Lock()
		defer mu.Unlock()
		_, journalErr := os.Stat(filepath.Join(cfg, "state.json"))
		if creates != 1 || deletes != 1 {
			t.Fatalf("creates=%d deletes=%d", creates, deletes)
		}
		if stage == "partial-pages" && (journalErr != nil || active == nil) {
			t.Fatal("lost pending rental")
		}
		if stage == "accepted-409" && (!os.IsNotExist(journalErr) || active != nil || verified < 2) {
			t.Fatal("unverified ambiguous create cleanup")
		}
		return
	}
	var output bytes.Buffer
	up.Stdout, up.Stderr = &output, &output
	if err := up.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- up.Wait()
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()
	state := filepath.Join(cfg, "state.json")
	if strings.HasPrefix(stage, "ready") {
		go func() {
			for ctx.Err() == nil {
				if b, err := os.ReadFile(state); err == nil && strings.Contains(string(b), `"ready": true`) {
					close(connected)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	select {
	case err := <-done:
		t.Fatalf("exited before handshake: %v\n%s", err, output.String())
	case <-connected:
	case <-ctx.Done():
		t.Fatal("no SSH connection")
	}
	run := func(want string, fails bool, args ...string) {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if (err != nil) != fails || ctx.Err() != nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	second := []string{"up", "qwen2.5-coder-7b", "--yes"}
	if strings.HasPrefix(stage, "ready") {
		// A served endpoint must be withdrawn with its rental, whether the
		// owner cleans up itself or is killed and recovered later.
		endpoint := filepath.Join(cfg, "endpoint.env")
		if b, err := os.ReadFile(endpoint); err != nil || !strings.Contains(string(b), "OPENAI_BASE_URL=") {
			t.Fatalf("missing endpoint: %v", err)
		}
		switch {
		case stage == "ready-crash":
			if err := up.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			<-done
			run("no active session", true, "goose")
			run("may be orphaned", false, "status")
			run("yes (recorded lease)", true, second...)
			run("destroyed 55", false, "down")
		case runtime.GOOS == "windows":
			run("instance 55 destroyed", false, "down")
			<-done
		default:
			if err := up.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil {
				t.Fatal("interrupted session reported success")
			}
		}
		mu.Lock()
		defer mu.Unlock()
		b, _ := os.ReadFile(endpoint)
		_, stateErr := os.Stat(state)
		if creates != 1 || deletes != 1 || active != nil || verified < 2 || !os.IsNotExist(stateErr) || strings.Contains(string(b), "OPENAI_") {
			t.Fatalf("creates=%d deletes=%d active=%t lease=%v endpoint=%q", creates, deletes, active != nil, stateErr, b)
		}
		return
	}
	if stage == "vanished" || stage == "invalid-key" {
		// The instance disappears after a hard kill. An invalid key must leave
		// the record in place. The real replies for a deleted ID clear it.
		if err := up.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-done
		mu.Lock()
		active, badKey = nil, stage == "invalid-key"
		mu.Unlock()
		if stage == "invalid-key" {
			run("authentication failed", true, "ls")
			run("authentication failed", true, "down")
			run("authentication failed", true, "down", "--all", "--yes")
			run("nothing was rented", true, second...)
		} else {
			run("is unresolved", true, second...)
			run("destroyed 55", false, "down")
			run("no active instances", false, "ls")
		}
		mu.Lock()
		defer mu.Unlock()
		_, stateErr := os.Stat(state)
		if creates != 1 || deletes != 0 || os.IsNotExist(stateErr) != (stage == "vanished") || (stage == "vanished" && verified < 3) {
			t.Fatalf("creates=%d deletes=%d verified=%d lease=%v", creates, deletes, verified, stateErr)
		}
		return
	}
	if stage == "crash" {
		// A second up must not rent or disturb the owner. After a hard kill the
		// OS releases the lock, and only an explicit down may delete the rental.
		holder := fmt.Sprintf("up pid %d", up.Process.Pid)
		run(holder, true, second...)
		run(holder, false, "status")
		if err := up.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-done
		saved, err := os.ReadFile(state)
		if err != nil {
			t.Fatal(err)
		}
		run("yes (recorded lease)", true, second...)
		run("0.42", false, "ls")
		// Losing the journal must not allow a duplicate either.
		if err := os.Remove(state); err != nil {
			t.Fatal(err)
		}
		run("1 managed instance(s) already exist", true, second...)
		if err := os.WriteFile(state, saved, 0o600); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if creates != 1 || deletes != 0 || active == nil {
			t.Errorf("before down: creates=%d deletes=%d", creates, deletes)
		}
		mu.Unlock()
		run("destroyed 55", false, "down")
		run("no active instances", false, "ls")
		mu.Lock()
		defer mu.Unlock()
		if creates != 1 || deletes != 1 || active != nil || verified < 2 {
			t.Fatalf("after down: creates=%d deletes=%d", creates, deletes)
		}
		return
	}
	// Another application owns these values. A failed startup did not write
	// them and must leave them intact even when the rental is gone.
	if err := os.WriteFile(envfile, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if runtime.GOOS == "windows" {
		if out, err := command("down").CombinedOutput(); err != nil {
			t.Fatalf("down: %v\n%s", err, out)
		}
	} else {
		sig := os.Interrupt
		if stage == "hangup" {
			sig = hangup()
		}
		if err := up.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
	}
	err = <-done
	if err == nil || ctx.Err() != nil || time.Since(started) > 6*time.Second || strings.Contains(output.String(), "endpoint ready") {
		t.Fatalf("unexpected shutdown in %s: %v\n%s", time.Since(started), err, output.String())
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("handshake socket still open")
	}
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || deletes != 1 || active != nil || verified < 2 {
		t.Fatalf("creates=%d deletes=%d active=%t absence checks=%d\n%s", creates, deletes, active != nil, verified, output.String())
	}
	if _, err := os.Stat(filepath.Join(cfg, "state.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected recovery state: %v", err)
	}
	if got, err := os.ReadFile(envfile); err != nil || string(got) != original {
		t.Fatal("startup failure changed existing .env")
	}
}
