package session

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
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
		_, _ = w.Write([]byte(`{"id":"mock","gated":false}`))
	}))
	_ = os.Setenv("VASTLY_HF_URL", srv.URL)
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
	destroyed := false
	srv := mockVast(t, mockOpts{
		status: "exited",
		onDestroy: func() {
			destroyed = true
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
	if !destroyed {
		t.Fatal("instance was not destroyed after failure")
	}
}

func TestUpRetriesNextOfferOnCreate400(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	creates := map[int64]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, MachineID: 70, HostID: 700},
			{ID: 9, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.50, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900, MachineID: 90, HostID: 900},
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
		creates[7]++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"msg":"offer 7 is no longer available"}`))
	})
	mux.HandleFunc("/api/v0/asks/9/", func(w http.ResponseWriter, r *http.Request) {
		creates[9]++
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	destroyed := false
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if destroyed {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{{ID: 55, Label: "vastly-test", ActualStatus: "exited"}}})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": vast.Instance{ID: 55, Label: "vastly-test", ActualStatus: "exited", DPHTotal: 0.50},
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
	creates := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900},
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
		creates++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"msg":"bad key"}`))
	})
	authSrv := httptest.NewServer(mux)
	defer authSrv.Close()
	rt := &Runtime{Vast: vast.New(authSrv.URL, "k"), Stdout: ioDiscard{}, Stderr: ioDiscard{}}
	m, _ := catalog.Lookup("qwen2.5-coder-7b")
	err := rt.Up(UpOptions{Model: m, MaxPrice: 1.20, Yes: true, Timeout: 2 * time.Second, EnvPath: filepath.Join(dir, ".env")})
	if err == nil || !vast.IsAuthError(err) {
		t.Fatalf("expected auth error, got %v", err)
	}
	if creates != 1 {
		t.Fatalf("auth failure retried: creates=%d", creates)
	}
}

func TestDownAllDestroysLabeled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	destroyed := map[int64]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		list := []vast.Instance{{ID: 2, Label: "other", ActualStatus: "running"}}
		if !destroyed[1] {
			list = append([]vast.Instance{{ID: 1, Label: "vastly-aaa", ActualStatus: "running"}}, list...)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": list})
	})
	mux.HandleFunc("/api/v0/instances/1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed[1] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed[1] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": vast.Instance{ID: 1, Label: "vastly-aaa"}})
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
	if err := rt.Down(true); err != nil {
		t.Fatal(err)
	}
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
	destroyed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 7, GPUName: "RTX 4090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 1008, NumGPUs: 1, DPHTotal: 0.42, DLPerf: 40, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 900},
			{ID: 8, GPUName: "RTX 3090", GPURAM: 24576, GPUTotalRAM: 24576, GPUMemBW: 936, NumGPUs: 1, DPHTotal: 1.80, DLPerf: 30, DiskSpace: 200, Rentable: true, CUDAMaxGood: 12.2, ComputeCap: 860, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 700},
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
		_ = json.NewEncoder(w).Encode(vast.CreateResponse{Success: true, NewContract: 55})
	})
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		if destroyed {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []vast.Instance{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": []vast.Instance{{ID: 55, Label: "vastly-test", ActualStatus: opt.status, DPHTotal: 0.42}},
		})
	})
	mux.HandleFunc("/api/v0/instances/55/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			destroyed = true
			if opt.onDestroy != nil {
				opt.onDestroy()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			return
		}
		if destroyed {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": vast.Instance{ID: 55, Label: "vastly-test", ActualStatus: opt.status, DPHTotal: 0.42, SSHHost: "127.0.0.1", SSHPort: 1},
		})
	})
	return httptest.NewServer(mux)
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
