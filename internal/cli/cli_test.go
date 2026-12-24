package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/niljub/vastly/internal/vast"
)

func TestHelpAndModelsOffline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VAST_API_KEY", "")
	if code := Run([]string{"--help"}, "test"); code != 0 {
		t.Fatalf("help exit %d", code)
	}
	if code := Run([]string{"models"}, "test"); code != 0 {
		t.Fatalf("models exit %d", code)
	}
}

func TestPriceDryRunWithMocks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VAST_API_KEY", "test-key")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 1, GPUName: "L40S", GPURAM: 49152, GPUTotalRAM: 49152, NumGPUs: 1, DPHTotal: 0.55, DLPerf: 35, DiskSpace: 200},
			{ID: 2, GPUName: "A100", GPURAM: 81920, GPUTotalRAM: 81920, NumGPUs: 1, DPHTotal: 0.95, DLPerf: 80, DiskSpace: 200},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_VAST_URL", srv.URL)

	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	code := Run([]string{"price", "qwen4-35b-abliterated"}, "test")
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if code != 0 {
		t.Fatalf("price exit %d: %s", code, out)
	}
	if !bytes.Contains(out, []byte("cheapest:")) || !bytes.Contains(out, []byte("offers:")) {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestModelsAddSafetensorsMockHF(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/Qwen/Demo", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"id":"Qwen/Demo",
			"library_name":"transformers",
			"tags":["safetensors"],
			"safetensors":{"parameters":{"BF16":1000},"total":1000},
			"siblings":[{"rfilename":"model.safetensors"},{"rfilename":"config.json"}]
		}`))
	})
	mux.HandleFunc("/api/models/Qwen/Demo/tree/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"type":"file","path":"model.safetensors","size":2000},{"type":"file","path":"config.json","size":100}]`))
	})
	mux.HandleFunc("/Qwen/Demo/raw/main/config.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"architectures":["Qwen2ForCausalLM"],
			"model_type":"qwen2",
			"hidden_size":128,
			"num_hidden_layers":2,
			"num_attention_heads":4,
			"num_key_value_heads":2,
			"max_position_embeddings":2048,
			"torch_dtype":"bfloat16"
		}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_HF_URL", srv.URL)

	if code := Run([]string{"models", "add", "Qwen/Demo", "--name", "demo"}, "test"); code != 0 {
		t.Fatalf("add exit %d", code)
	}
	if code := Run([]string{"models"}, "test"); code != 0 {
		t.Fatal("models after add")
	}
}
