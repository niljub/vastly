package hf

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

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
