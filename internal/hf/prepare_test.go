package hf

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/niljub/vastly/internal/catalog"
)

func TestPreparePublicPinnedSafetensors(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const first = "model-00001-of-00002.safetensors"
	const last = "model-00002-of-00002.safetensors"
	const index = "model.safetensors.index.json"
	model := catalog.Defaults()[2]
	for _, test := range []string{"ok", "gated", "private", "unknown revision", "mismatched id", "missing config", "missing dimensions", "missing shard", "no index", "bad index", "unknown file size", "denied second", "truncated", "wrong range", "foreign redirect", "overflow", "small disk", "wrong backend", "cancelled"} {
		t.Run(test, func(t *testing.T) {
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("credential sent for public model")
				}
				switch r.URL.Path {
				case "/api/models/" + model.Repo:
					// Hugging Face reports a total above the sum of the shards. This is the
					// difference observed for Qwen2.5-Coder-7B-Instruct.
					info := ModelInfo{ID: model.Repo, SHA: sha, Private: test == "private", Gated: test == "gated", Safetensors: &SafetensorsInfo{
						Parameters: map[string]int64{"BF16": 4_900_000_000}, Total: 4_900_000_000, TotalFileSize: 9_800_000_000 + 27_752,
					}}
					if test == "unknown revision" {
						info.SHA = "main"
					}
					if test == "mismatched id" {
						info.ID = "other/repo"
					}
					_ = json.NewEncoder(w).Encode(info)
				case "/api/models/" + model.Repo + "/tree/" + sha:
					entries := []TreeEntry{{Type: "file", Path: last, Size: 4_800_000_000}, {Type: "file", Path: first, Size: 5_000_000_000}, {Type: "file", Path: index, Size: 100}}
					switch test {
					case "missing shard":
						entries = entries[1:]
					case "no index":
						entries = entries[:2]
					case "unknown file size":
						entries[0].Size = 0
					case "overflow":
						entries[0].Size = math.MaxInt64
					}
					_ = json.NewEncoder(w).Encode(entries)
				case "/" + model.Repo + "/raw/" + sha + "/config.json":
					if test == "missing config" {
						http.NotFound(w, r)
						return
					}
					cfg := ConfigJSON{Architectures: []string{"Qwen2ForCausalLM"}, NumHiddenLayers: 28, NumKeyValueHeads: 4, HeadDim: 128, MaxPositionEmbeddings: 32768}
					if test == "missing dimensions" {
						cfg.HeadDim = 0
					}
					_ = json.NewEncoder(w).Encode(cfg)
				case "/" + model.Repo + "/resolve/" + sha + "/" + index:
					weights := map[string]string{"a": first, "b": last}
					if test == "bad index" {
						weights["a"] = "unknown.safetensors"
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"weight_map": weights})
				case "/" + model.Repo + "/resolve/" + sha + "/" + first, "/" + model.Repo + "/resolve/" + sha + "/" + last:
					if r.Header.Get("Range") != "bytes=0-0" {
						t.Error("expected range access")
					}
					reads.Add(1)
					n := int64(5_000_000_000)
					if strings.HasSuffix(r.URL.Path, last) {
						n = 4_800_000_000
						switch test {
						case "denied second":
							w.WriteHeader(http.StatusForbidden)
							return
						case "truncated":
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte("x"))
							return
						case "wrong range":
							n++
						case "foreign redirect":
							http.Redirect(w, r, "http://127.0.0.1:1/unexpected", http.StatusFound)
							return
						}
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", n))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write([]byte("x"))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("HF_TOKEN", "test-canary")
			t.Setenv("VASTLY_HF_URL", server.URL)
			disk := 0
			if test == "small disk" {
				disk = 1
			}
			override := ""
			if test == "wrong backend" {
				override = "llamacpp"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test == "cancelled" {
				cancel()
			}
			got, err := Prepare(ctx, model, override, 8192, disk)
			if test != "ok" {
				if err == nil {
					t.Errorf("%s unexpectedly passed", test)
				}
				if test == "denied second" && reads.Load() != 2 {
					t.Error("did not verify both shards")
				}
				return
			}
			if err != nil || got.Revision != sha || got.FileBytes != 9_800_000_000 || len(got.Files) != 2 || got.Files[0] != first || got.Files[1] != last || reads.Load() != 2 {
				t.Fatalf("got %+v, %v, reads=%d", got, err, reads.Load())
			}
		})
	}
}

func TestRefuseUntrustedOrRepeatedPagination(t *testing.T) {
	for _, link := range []string{"http://127.0.0.1:1/other", "?recursive=true", "/api/models/other/tree/main?next=1"} {
		t.Run(link, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Link", "<"+link+">; rel=next")
				_, _ = w.Write([]byte("[]"))
			}))
			defer srv.Close()
			if _, err := New(srv.URL, "").Tree("org/model"); err == nil {
				t.Fatalf("accepted %s", link)
			}
		})
	}
}

func TestShardFamilyIntegrity(t *testing.T) {
	for _, files := range [][]string{
		{"part-00001-of-00002.safetensors"},
		{"part-00001-of-00002.gguf", "part-00001-of-00002.gguf", "part-00002-of-00002.gguf"},
		{"part-0-of-1.gguf"}, {"part-2-of-1.gguf"},
		{"a/part-1-of-2.gguf", "b/part-2-of-2.gguf"},
		{"part-1-of-2.gguf", "part-2-of-3.gguf"},
	} {
		if err := RequireCompleteShards(files); err == nil {
			t.Errorf("accepted %v", files)
		}
	}
}

func TestExactQuantAcrossFlatAndFolderTiers(t *testing.T) {
	tiers := ListQuantTiers([]TreeEntry{
		{Path: "BF16/a.gguf", Size: 1}, {Path: "b-F16.gguf", Size: 1}, {Path: "c-Q4_K_M.gguf", Size: 1},
	})
	for _, want := range []string{"BF16", "F16", "Q4_K_M"} {
		if got, ok := FindTier(tiers, want); !ok || got.Name != want {
			t.Errorf("got %+v for %s", got, want)
		}
	}
	if _, ok := FindTier(append(tiers, QuantTier{Name: "F16"}), "F16"); ok {
		t.Fatal("ambiguous tier accepted")
	}
	if _, ok := FindTier(tiers, "F1"); ok {
		t.Fatal("substring matched")
	}
}
