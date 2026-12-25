package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/vast"
)

func tinyGGUF() []byte {
	var b []byte
	putU32 := func(v uint32) {
		b = append(b, byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
	}
	putU64 := func(v uint64) {
		for i := 0; i < 8; i++ {
			b = append(b, byte(v>>(8*i)))
		}
	}
	putStr := func(s string) {
		putU64(uint64(len(s)))
		b = append(b, s...)
	}
	b = append(b, []byte("GGUF")...)
	putU32(3)
	putU64(0)
	putU64(4)
	putStr("general.architecture")
	putU32(8)
	putStr("qwen2")
	putStr("qwen2.block_count")
	putU32(4)
	putU32(28)
	putStr("qwen2.attention.head_count_kv")
	putU32(4)
	putU32(4)
	putStr("qwen2.attention.key_length")
	putU32(4)
	putU32(128)
	return b
}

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
			{ID: 1, GPUName: "L40S", GPURAM: 49152, GPUTotalRAM: 49152, GPUMemBW: 864, NumGPUs: 1, DPHTotal: 0.55, DLPerf: 35, DiskSpace: 200, CUDAMaxGood: 12.4, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 800, Rentable: true},
			{ID: 2, GPUName: "A100", GPURAM: 81920, GPUTotalRAM: 81920, GPUMemBW: 1555, NumGPUs: 1, DPHTotal: 0.95, DLPerf: 80, DiskSpace: 200, CUDAMaxGood: 12.4, ComputeCap: 800, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 1500, Rentable: true},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_VAST_URL", srv.URL)
	hfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"SC117/Qwen4-35B-A3B-abliterated-UD-GGUF","gated":false}`))
	}))
	defer hfSrv.Close()
	t.Setenv("VASTLY_HF_URL", hfSrv.URL)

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
	if !bytes.Contains(out, []byte("cheapest:")) || !bytes.Contains(out, []byte("offers:")) || !bytes.Contains(out, []byte("ready ~")) {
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

func TestModelsAddNonTTYQuantAndDuplicate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VASTLY_NONINTERACTIVE", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"SC117/Qwen4-35B-A3B-abliterated-UD-GGUF","library_name":"gguf","tags":["gguf"],"gguf":{"architecture":"qwen4exp"},"siblings":[{"rfilename":"UD-Q4_K_XL/a-00001-of-00002.gguf"}]}`))
	})
	mux.HandleFunc("/api/models/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF/tree/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"type":"file","path":"UD-Q4_K_XL/a-00001-of-00002.gguf","size":10},
			{"type":"file","path":"UD-Q5_K_XL/a-00001-of-00002.gguf","size":20}
		]`))
	})
	mux.HandleFunc("/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF/resolve/main/UD-Q4_K_XL/a-00001-of-00002.gguf", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_HF_URL", srv.URL)

	if code := Run([]string{"models", "add", "https://huggingface.co/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF"}, "test"); code == 0 {
		t.Fatal("expected duplicate shipped model to fail")
	}

	mux2 := http.NewServeMux()
	mux2.HandleFunc("/api/models/org/Demo-GGUF", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"org/Demo-GGUF","library_name":"gguf","tags":["gguf"],"siblings":[{"rfilename":"Q4_K_M/m.gguf"},{"rfilename":"Q5_K_M/m.gguf"}]}`))
	})
	mux2.HandleFunc("/api/models/org/Demo-GGUF/tree/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"type":"file","path":"Q4_K_M/m.gguf","size":1000},
			{"type":"file","path":"Q5_K_M/m.gguf","size":2000}
		]`))
	})
	mux2.HandleFunc("/org/Demo-GGUF/resolve/main/Q4_K_M/m.gguf", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(tinyGGUF())
	})
	srv2 := httptest.NewServer(mux2)
	defer srv2.Close()
	t.Setenv("VASTLY_HF_URL", srv2.URL)
	if code := Run([]string{"models", "add", "org/Demo-GGUF"}, "test"); code != 0 {
		t.Fatalf("non-tty add should pick default quant, exit %d", code)
	}
}

func TestCLIErrorRedactsCanaries(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VAST_API_KEY", "vast-canary-aaa")
	t.Setenv("HF_TOKEN", "hf-canary-bbb")
	t.Setenv("OPENAI_API_KEY", "vk-canary-ccc")
	got := redactCLI("provider echoed vast-canary-aaa hf-canary-bbb vk-canary-ccc")
	if strings.Contains(got, "vast-canary-aaa") || strings.Contains(got, "hf-canary-bbb") || strings.Contains(got, "vk-canary-ccc") {
		t.Fatalf("canary leaked: %s", got)
	}
}

func TestUpRejectsDirectFlag(t *testing.T) {
	if code := Run([]string{"up", "qwen4-35b-abliterated", "--direct", "--yes"}, "test"); code == 0 {
		t.Fatal("direct mode must not be accepted")
	}
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	_ = Run([]string{"up", "--help"}, "test")
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if bytes.Contains(out, []byte("--direct")) || bytes.Contains(bytes.ToLower(out), []byte("public port")) {
		t.Fatalf("help still mentions direct mode: %s", out)
	}
}
