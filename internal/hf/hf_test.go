package hf

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTreeFollowsPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "cursor=next") {
			_, _ = w.Write([]byte(`[{"type":"file","path":"Q4/model-00002-of-00002.gguf","size":20}]`))
			return
		}
		w.Header().Set("Link", "<http://"+r.Host+r.URL.Path+"?recursive=true&cursor=next>; rel=\"next\"")
		_, _ = w.Write([]byte(`[{"type":"file","path":"Q4/model-00001-of-00002.gguf","size":10}]`))
	}))
	defer srv.Close()
	tree, err := New(srv.URL, "").Tree("org/model")
	if err != nil || len(tree) != 2 {
		t.Fatalf("tree=%v err=%v", tree, err)
	}
}

func TestBF16QuantBeforeF16(t *testing.T) {
	tiers := ListQuantTiers([]TreeEntry{{Type: "file", Path: "model-BF16.gguf", Size: 1}})
	if len(tiers) != 1 || tiers[0].Name != "BF16" {
		t.Fatalf("%+v", tiers)
	}
}

func TestRequireCompleteShards(t *testing.T) {
	if err := RequireCompleteShards([]string{"m-00001-of-00002.gguf"}); err == nil {
		t.Fatal("expected missing shard error")
	}
	if err := RequireCompleteShards([]string{"m-00001-of-00002.gguf", "m-00002-of-00002.gguf"}); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyArtifactsDeniesSecondShard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "00002") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("GGUF"))
	}))
	defer srv.Close()
	t.Setenv("VASTLY_HF_URL", srv.URL)
	err := VerifyArtifacts("org/model", []string{"m-00001-of-00002.gguf", "m-00002-of-00002.gguf"}, "hf_xxx")
	if err == nil {
		t.Fatal("denied second shard must block rental")
	}
}

func TestRequireAccessGatedWithoutToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"org/gated","gated":"auto"}`))
	}))
	defer srv.Close()
	t.Setenv("VASTLY_HF_URL", srv.URL)
	if err := RequireAccess("org/gated", ""); err == nil {
		t.Fatal("expected gated repo without token to fail")
	}
	if err := RequireAccess("org/gated", "hf_xxx"); err != nil {
		t.Fatal(err)
	}
}

func TestParseRepo(t *testing.T) {
	got, err := ParseRepo("https://huggingface.co/Qwen/Qwen2.5-Coder-7B-Instruct")
	if err != nil || got != "Qwen/Qwen2.5-Coder-7B-Instruct" {
		t.Fatalf("%s %v", got, err)
	}
	got, err = ParseRepo("org/name")
	if err != nil || got != "org/name" {
		t.Fatalf("%s %v", got, err)
	}
}

func TestListQuantTiersFolders(t *testing.T) {
	tree := []TreeEntry{
		{Type: "file", Path: "UD-Q4_K_XL/model-00001-of-00002.gguf", Size: 10},
		{Type: "file", Path: "UD-Q4_K_XL/model-00002-of-00002.gguf", Size: 5},
		{Type: "file", Path: "UD-Q5_K_XL/model-00001-of-00002.gguf", Size: 20},
		{Type: "file", Path: "mmproj-BF16.gguf", Size: 1},
	}
	tiers := ListQuantTiers(tree)
	if len(tiers) != 2 {
		t.Fatalf("%+v", tiers)
	}
	tier, ok := FindTier(tiers, "UD-Q4_K_XL")
	if !ok || tier.Bytes != 15 || len(tier.Files) != 2 {
		t.Fatalf("%+v", tier)
	}
	if FirstShard(tier.Files) != "UD-Q4_K_XL/model-00001-of-00002.gguf" {
		t.Fatal(FirstShard(tier.Files))
	}
}

func TestClientModelAndConfig(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/models/Qwen/Demo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ModelInfo{
			ID:          "Qwen/Demo",
			LibraryName: "transformers",
			Tags:        []string{"safetensors"},
			Safetensors: &SafetensorsInfo{Total: 100, Parameters: map[string]int64{"BF16": 100}},
			Siblings:    []Sibling{{RFilename: "model.safetensors"}, {RFilename: "config.json"}},
		})
	})
	mux.HandleFunc("/Qwen/Demo/raw/main/config.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(ConfigJSON{
			Architectures:         []string{"Qwen2ForCausalLM"},
			ModelType:             "qwen2",
			HiddenSize:            3584,
			NumHiddenLayers:       28,
			NumAttentionHeads:     28,
			NumKeyValueHeads:      4,
			MaxPositionEmbeddings: 32768,
			TorchDtype:            "bfloat16",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := New(srv.URL, "")
	info, err := c.Model("Qwen/Demo")
	if err != nil {
		t.Fatal(err)
	}
	if !HasSafetensors(info, nil) || HasGGUF(info, nil) {
		t.Fatal("expected safetensors repo")
	}
	cfg, err := c.Config("Qwen/Demo")
	if err != nil {
		t.Fatal(err)
	}
	if HeadDim(cfg) != 128 || KVHeads(cfg) != 4 {
		t.Fatalf("head dim %d kv %d", HeadDim(cfg), KVHeads(cfg))
	}
}

func TestGatedUsesTokenError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(ModelInfo{ID: "gated/model"})
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	if _, err := c.Model("gated/model"); err == nil {
		t.Fatal("expected gated error")
	}
	c.Token = "secret"
	if _, err := c.Model("gated/model"); err != nil {
		t.Fatal(err)
	}
}
