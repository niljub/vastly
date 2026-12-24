package session

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
)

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

func TestDownAllDestroysLabeled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	destroyed := map[int64]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/instances/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instances": []vast.Instance{
				{ID: 1, Label: "vastly-aaa", ActualStatus: "running"},
				{ID: 2, Label: "other", ActualStatus: "running"},
			},
		})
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
	if err := rt.Down(true); err != nil {
		t.Fatal(err)
	}
	if !destroyed[1] {
		t.Fatal("labeled instance not destroyed")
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
