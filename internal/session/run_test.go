package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
)

func TestPriceRejectsUnknownWeightSize(t *testing.T) {
	rt := &Runtime{Vast: vast.New("http://127.0.0.1:1", "k"), Stdout: ioDiscard{}}
	_, _, err := rt.Price(catalog.Model{Name: "mystery", Backend: "vllm"}, 8192, vast.Filter{MaxPrice: 1.2})
	if err == nil || !strings.Contains(err.Error(), "unknown weight size") {
		t.Fatalf("got %v", err)
	}
	est := EstimateVRAM(catalog.Model{Backend: "vllm", FileBytes: 32 << 30}, 8192)
	if est.WeightBytes != 32<<30 {
		t.Fatalf("expected file bytes fallback, got %d", est.WeightBytes)
	}
}

func TestMain(m *testing.M) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const repo = "Qwen/Qwen2.5-Coder-7B-Instruct"
		const sha = "0123456789abcdef0123456789abcdef01234567"
		const size = 15231299616
		switch r.URL.Path {
		case "/api/models/" + repo:
			fmt.Fprintf(w, `{"id":%q,"sha":%q,"gated":false}`, repo, sha)
		case "/api/models/" + repo + "/tree/" + sha:
			fmt.Fprintf(w, `[{"type":"file","path":"model.safetensors","size":%d}]`, size)
		case "/" + repo + "/raw/" + sha + "/config.json":
			_, _ = w.Write([]byte(`{"architectures":["Qwen2ForCausalLM"],"num_hidden_layers":28,"num_key_value_heads":4,"num_attention_heads":28,"hidden_size":3584,"max_position_embeddings":32768,"torch_dtype":"bfloat16"}`))
		case "/" + repo + "/resolve/" + sha + "/model.safetensors":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", size))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("x"))
		default:
			http.NotFound(w, r)
		}
	}))
	_ = os.Setenv("VASTLY_HF_URL", srv.URL)
	transientGrace = 600 * time.Millisecond
	code := m.Run()
	srv.Close()
	os.Exit(code)
}

func TestPriceWithMockVast(t *testing.T) {
	srv := mockVast(t, mockOpts{})
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}}
	m, err := catalog.Lookup("qwen2.5-coder-7b")
	if err != nil {
		t.Fatal(err)
	}
	f := vast.DefaultFilter(m.Backend)
	f.MaxPrice = 1.20
	pr, est, err := rt.Price(m, 8192, f)
	if err != nil {
		t.Fatal(err)
	}
	if est.TotalMB < 10000 {
		t.Fatalf("vram %d", est.TotalMB)
	}
	if pr.Count != 1 || pr.Cheapest != 0.42 {
		t.Fatalf("%+v", pr)
	}
}

func TestUpTeardownOnStartFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	var destroyed atomic.Bool
	srv := mockVast(t, mockOpts{
		status: "exited",
		onDestroy: func() {
			destroyed.Store(true)
		},
	})
	defer srv.Close()
	var out bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: &out, Stderr: &out, Stdin: strings.NewReader("y\n")}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{
		Model:    m,
		MaxPrice: 1.20,
		Yes:      true,
		Timeout:  2 * time.Second,
		EnvPath:  filepath.Join(dir, ".env"),
		Hold:     false,
	})
	if err == nil {
		t.Fatal("expected start failure")
	}
	if !destroyed.Load() {
		t.Fatal("instance was not destroyed after failure")
	}
}

func TestUpRejectsConflictingEnvBeforeCreate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	path := filepath.Join(dir, ".env")
	const original = "KEEP=1\nOPENAI_BASE_URL=http://existing\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	var creates atomic.Int32
	mux := p0Mux(t, []vast.Offer{p0Offer(7, 0.42)})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(vasttest.Inventory(`[]`))) })
	mux.HandleFunc("/api/v0/asks/", func(w http.ResponseWriter, r *http.Request) { creates.Add(1); w.WriteHeader(http.StatusBadRequest) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "test-provider"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	model, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{Model: model, Yes: true, Timeout: 3 * time.Second, MaxPrice: 1.2, EnvPath: path})
	if err == nil || !strings.Contains(err.Error(), ".env") || creates.Load() != 0 {
		t.Fatalf("want preflight rejection, creates=%d err=%v", creates.Load(), err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != original {
		t.Fatalf("conflict changed .env: %q %v", got, err)
	}
}

func TestUpRetriesNextOfferOnCreate400(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := map[int64]int{}
	var mu sync.Mutex
	var label string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.9, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, MachineID: 70, HostID: 700},
			{ID: 9, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.50, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.9, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, MachineID: 90, HostID: 900},
		}})
	})
	mux.HandleFunc("/api/v0/ssh/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]map[string]string{})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		creates[7]++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"msg":"offer 7 is no longer available"}`))
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		creates[9]++
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	destroyed := false
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if destroyed || label == "" {
			_, _ = w.Write([]byte(vasttest.Inventory([]vast.Instance{})))
			return
		}
		_, _ = w.Write([]byte(vasttest.Inventory([]vast.Instance{{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.50}})))
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			destroyed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed || label == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": vast.Instance{ID: 55, Label: label, ActualStatus: "exited", DPHTotal: 0.50},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	var out bytes.Buffer
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: &out, Stderr: &out, Stdin: strings.NewReader("y\n")}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{
		Model:      m,
		MaxPrice:   1.20,
		Yes:        true,
		Timeout:    2 * time.Second,
		EnvPath:    filepath.Join(dir, ".env"),
		Hold:       false,
		MaxRetries: 3,
	})
	if err == nil {
		t.Fatal("expected later start failure after retry")
	}
	mu.Lock()
	defer mu.Unlock()
	if !destroyed {
		t.Fatalf("second rental not cleaned up: %v; %s", err, out.String())
	}
	if creates[7] != 1 || creates[9] != 1 {
		t.Fatalf("creates=%v output=%s err=%v", creates, out.String(), err)
	}
	if !strings.Contains(out.String(), "no longer available") || !strings.Contains(out.String(), "retry 2/3") {
		t.Fatalf("missing retry log: %s", out.String())
	}
}

func TestUpDoesNotRetryCreateAuthError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	var creates atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.9, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900},
		}})
	})
	mux.HandleFunc("/api/v0/ssh/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]map[string]string{})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"msg":"bad key"}`))
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(vasttest.Inventory(`[]`))) })
	authSrv := httptest.NewServer(mux)
	defer authSrv.Close()
	rt := &Runtime{Vast: vast.New(authSrv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")})
	if err == nil || !vast.IsAuthError(err) {
		t.Fatalf("expected auth error, got %v", err)
	}
	if creates.Load() != 1 {
		t.Fatalf("auth failure retried: creates=%d", creates.Load())
	}
}

func TestDownAllDestroysLabeled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	var mu sync.Mutex
	destroyed := map[int64]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		list := []vast.Instance{{ID: 2, Label: "other", ActualStatus: "running"}}
		if !destroyed[1] {
			list = append([]vast.Instance{{ID: 1, Label: "vastly-aaa", ActualStatus: "running"}}, list...)
		}
		_, _ = w.Write([]byte(vasttest.Inventory(list)))
	})
	mux.HandleFunc("/api/v0/instances/1/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			destroyed[1] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed[1] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 1, Label: "vastly-aaa", ActualStatus: "running"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &Runtime{Vast: vast.New(srv.URL, "k"), Stdout: ioDiscard{}}
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()
	if err := os.WriteFile(".env", []byte("KEEP=1\nOPENAI_BASE_URL=http://x\nOPENAI_API_KEY=k\nMODEL=m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Save(&State{Account: rt.account(), InstanceID: 1, Label: "vastly-aaa", EnvPath: filepath.Join(dir, ".env"), BaseURL: "http://x", APIKey: "k", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Down(true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !destroyed[1] {
		t.Fatal("labeled instance not destroyed")
	}
	b, err := os.ReadFile(".env")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "KEEP=1\n" {
		t.Fatalf("down should remove only endpoint keys, got %q", b)
	}
}

type mockOpts struct {
	status    string
	onDestroy func()
}

func mockVast(t *testing.T, opt mockOpts) *httptest.Server {
	t.Helper()
	if opt.status == "" {
		opt.status = "running"
	}
	var mu sync.Mutex
	var label string
	destroyed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.9, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900},
			{ID: 8, GPUName: "RTX 3090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 936, NumGPUs: 1, DPHTotal: 1.80, DLPerf: 30, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.9, ComputeCap: 860, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 700},
		}})
	})
	mux.HandleFunc("/api/v0/ssh/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]map[string]string{})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	mux.HandleFunc("/api/v0/asks/7/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var req vast.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		label = req.Label
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if destroyed || label == "" {
			_, _ = w.Write([]byte(vasttest.Inventory([]vast.Instance{})))
			return
		}
		_, _ = w.Write([]byte(vasttest.Inventory([]vast.Instance{{ID: 55, Label: label, ActualStatus: opt.status, DPHTotal: 0.42}})))
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			destroyed = true
			if opt.onDestroy != nil {
				opt.onDestroy()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed || label == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": vast.Instance{ID: 55, Label: label, ActualStatus: opt.status, DPHTotal: 0.42, SSHHost: "127.0.0.1", SSHPort: 1},
		})
	})
	return httptest.NewServer(mux)
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
