package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/niljub/vastly/internal/catalog"
	"github.com/niljub/vastly/internal/vast"
	"github.com/niljub/vastly/internal/vasttest"
	"github.com/spf13/cobra"
)

const testRevision = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func testRange(w http.ResponseWriter, n int64) {
	w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", n))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write([]byte("x"))
}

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
	var searches, denials atomic.Int32
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VAST_API_KEY", "test-key")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		searches.Add(1)
		var query struct {
			Allocated int                `json:"allocated_storage"`
			Price     map[string]float64 `json:"dph_total"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Allocated != 57 || query.Price["lte"] != 1.20 {
			t.Errorf("wrong quoted allocation or cap %+v (%v)", query, err)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{
			{ID: 1, GPUName: "L40S", GPURAM: 49152, GPUTotalRAM: 49152, GPUMemBW: 864, NumGPUs: 1, DPHTotal: 0.55, DLPerf: 35, DiskSpace: 200, CUDAMaxGood: 12.9, ComputeCap: 890, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 800, Rentable: true},
			{ID: 2, GPUName: "A100", GPURAM: 81920, GPUTotalRAM: 81920, GPUMemBW: 1555, NumGPUs: 1, DPHTotal: 0.95, DLPerf: 80, DiskSpace: 200, CUDAMaxGood: 12.9, ComputeCap: 800, CPUArch: "amd64", Verification: "verified", Reliability2: 0.99, InetDown: 1500, Rentable: true},
		}})
	})
	mux.HandleFunc("/api/v1/instances/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(vasttest.Inventory(`[]`)))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_VAST_URL", srv.URL)
	var denySecond atomic.Bool
	model := catalog.Defaults()[0]
	hfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/" + model.Repo:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": model.Repo, "sha": testRevision})
		case "/api/models/" + model.Repo + "/tree/" + testRevision:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"type": "file", "path": model.Files[0], "size": model.FileBytes / 2},
				{"type": "file", "path": model.Files[1], "size": model.FileBytes / 2},
			})
		case "/" + model.Repo + "/resolve/" + testRevision + "/" + model.Files[0]:
			if r.Header.Get("Range") == "bytes=0-0" {
				testRange(w, model.FileBytes/2)
			} else {
				_, _ = w.Write(tinyGGUF())
			}
		case "/" + model.Repo + "/resolve/" + testRevision + "/" + model.Files[1]:
			if denySecond.Load() {
				denials.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			testRange(w, model.FileBytes/2)
		default:
			http.NotFound(w, r)
		}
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
	denySecond.Store(true)
	for _, cmd := range []string{"price", "up"} {
		if code := Run([]string{cmd, model.Name}, "test"); code == 0 {
			t.Errorf("%s accepted denied second shard", cmd)
		}
	}
	if n := denials.Load(); n != 2 {
		t.Fatalf("expected price and up to both check access; got %d rejections", n)
	}
	if n := searches.Load(); n != 1 {
		t.Fatalf("provider saw %d searches, expected only successful price", n)
	}
}

func TestModelsAddSafetensorsMockHF(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VAST_API_KEY", "synthetic-key")
	t.Chdir(dir)

	mux := http.NewServeMux()
	var pinned, searches atomic.Int32
	mux.HandleFunc("/api/models/Qwen/Demo/revision/"+testRevision, func(w http.ResponseWriter, r *http.Request) {
		pinned.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "Qwen/Demo", "sha": testRevision})
	})
	mux.HandleFunc("/api/v0/bundles/", func(w http.ResponseWriter, r *http.Request) {
		attempt := searches.Add(1)
		ram := float64(8192)
		if attempt > 1 {
			ram = 16384
		}
		_ = json.NewEncoder(w).Encode(vast.SearchResponse{Offers: []vast.Offer{{
			ID: 8, MachineID: 3, HostID: 7, GPUName: "demo GPU", GPURAM: ram, GPUTotalRAM: 2 * ram, NumGPUs: 2, GPUMemBW: 900, DPHTotal: .40,
			ComputeCap: 890, CUDAMaxGood: 12.9, DiskSpace: 200, CPUArch: "amd64", Verification: "verified", Reliability2: .99, InetDown: 1000, Rentable: true,
		}}})
	})
	mux.HandleFunc("/api/models/Qwen/Demo", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"id":"Qwen/Demo","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"library_name":"transformers",
			"tags":["safetensors"],
			"safetensors":{"parameters":{"BF16":1000},"total":1000},
			"siblings":[{"rfilename":"model.safetensors"},{"rfilename":"config.json"}]
		}`))
	})
	mux.HandleFunc("/api/models/Qwen/Demo/tree/"+testRevision, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"type":"file","path":"model.safetensors","size":9800000000},{"type":"file","path":"config.json","size":100}]`))
	})
	mux.HandleFunc("/Qwen/Demo/raw/"+testRevision+"/config.json", func(w http.ResponseWriter, r *http.Request) {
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
	mux.HandleFunc("/Qwen/Demo/resolve/"+testRevision+"/model.safetensors", func(w http.ResponseWriter, r *http.Request) { testRange(w, 9_800_000_000) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	t.Setenv("VASTLY_HF_URL", srv.URL)
	t.Setenv("VASTLY_VAST_URL", srv.URL)

	if code := Run([]string{"models", "add", "Qwen/Demo", "--name", "demo"}, "test"); code != 0 {
		t.Fatalf("add exit %d", code)
	}
	m, err := catalog.Lookup("demo")
	if err != nil || m.Revision != testRevision || len(m.Files) != 1 {
		t.Fatalf("saved model %+v: %v", m, err)
	}
	if code := Run([]string{"models"}, "test"); code != 0 {
		t.Fatal("models after add")
	}
	if Run([]string{"price", "demo"}, "test") == 0 {
		t.Fatal("9.8 GB of weights accepted on 2x8 GiB without a sharding plan")
	}
	if Run([]string{"price", "Qwen/Demo"}, "test") != 0 {
		t.Fatal("valid per-device memory rejected")
	}
	if pinned.Load() != 2 || searches.Load() != 2 {
		t.Fatalf("expected two pinned checks and searches, got %d and %d", pinned.Load(), searches.Load())
	}
}

func TestModelsAddNonTTYQuantAndDuplicate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	t.Setenv("VASTLY_NONINTERACTIVE", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"SC117/Qwen4-35B-A3B-abliterated-UD-GGUF","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","library_name":"gguf","tags":["gguf"],"gguf":{"architecture":"qwen4exp"},"siblings":[{"rfilename":"UD-Q4_K_XL/a-00001-of-00002.gguf"}]}`))
	})
	mux.HandleFunc("/api/models/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF/tree/"+testRevision, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"type":"file","path":"UD-Q4_K_XL/a-00001-of-00002.gguf","size":10},
			{"type":"file","path":"UD-Q4_K_XL/a-00002-of-00002.gguf","size":20}
		]`))
	})
	mux.HandleFunc("/SC117/Qwen4-35B-A3B-abliterated-UD-GGUF/resolve/"+testRevision+"/UD-Q4_K_XL/a-00001-of-00002.gguf", func(w http.ResponseWriter, r *http.Request) {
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
		_, _ = w.Write([]byte(`{"id":"org/Demo-GGUF","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","library_name":"gguf","tags":["gguf"],"siblings":[{"rfilename":"Q4_K_M/m.gguf"},{"rfilename":"Q5_K_M/m.gguf"}]}`))
	})
	mux2.HandleFunc("/api/models/org/Demo-GGUF/tree/"+testRevision, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"type":"file","path":"Q4_K_M/m.gguf","size":1000},
			{"type":"file","path":"Q5_K_M/m.gguf","size":2000}
		]`))
	})
	mux2.HandleFunc("/org/Demo-GGUF/resolve/"+testRevision+"/Q4_K_M/m.gguf", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			testRange(w, 1000)
			return
		}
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
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	t.Setenv("VAST_API_KEY", "test-key")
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

func TestInvalidRentalInputsStopBeforeRequests(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	t.Setenv("VAST_API_KEY", "test-key")
	var requests atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.Error(w, "unexpected", 500) }))
	defer mock.Close()
	t.Setenv("VASTLY_HF_URL", mock.URL)
	t.Setenv("VASTLY_VAST_URL", mock.URL)
	for _, cmd := range []string{"price", "up"} {
		flags := []string{"--max-price=0", "--max-price=-1", "--max-price=NaN", "--max-price=Inf", "--disk=-1", "--context=-1", "--min-cuda=NaN"}
		if cmd == "up" {
			flags = append(flags, "--replace-id=0", "--min-real-down=-2", "--timeout=0", "--pull-stall=-1s")
		}
		for _, flag := range flags {
			if Run([]string{cmd, "qwen2.5-coder-7b", flag}, "test") == 0 {
				t.Errorf("%s accepted %s", cmd, flag)
			}
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid input made %d requests", requests.Load())
	}
}

func TestMinCUDADefaultsToImageRequirement(t *testing.T) {
	for _, tc := range []struct {
		backend string
		args    []string
		want    float64
	}{
		{"vllm", nil, 12.9}, {"llamacpp", nil, 12.8}, {"vllm", []string{"--min-cuda=12.2"}, 12.2},
	} {
		var f offerFlags
		cmd := &cobra.Command{}
		addOfferFlags(cmd, &f)
		if err := cmd.ParseFlags(tc.args); err != nil {
			t.Fatal(err)
		}
		if got := f.filter(tc.backend, 1).MinCUDA; got != tc.want {
			t.Errorf("%s %v: CUDA %v, want %v", tc.backend, tc.args, got, tc.want)
		}
	}
}

func TestGooseEnvDropsProviderCredentials(t *testing.T) {
	keep := []string{"PATH=/bin", "HOME=/home/test", "EDITOR=vi"}
	parent := append([]string{}, keep...)
	for _, name := range []string{"VAST_API_KEY", "vast_api_key", "VASTAI_API_KEY", "VASTLY_API_KEY", "CONTAINER_API_KEY", "HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HUGGINGFACE_HUB_TOKEN", "OPENAI_API_KEY", "OPENAI_BASE_URL"} {
		parent = append(parent, name+"=canary")
	}
	if got := strings.Join(gooseEnv(parent), "\n"); got != strings.Join(keep, "\n") {
		t.Fatalf("child environment: %s", got)
	}
}

func TestForgetStandsAlone(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	t.Setenv("VAST_API_KEY", "test-key")
	for _, args := range [][]string{{"55"}, {"--all"}, {"--yes"}} {
		root := newRoot("test")
		root.SetArgs(append([]string{"down", "--forget"}, args...))
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--forget") {
			t.Errorf("%v: %v", args, err)
		}
	}
}
