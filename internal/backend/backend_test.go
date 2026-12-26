package backend

import (
	"encoding/hex"
	"strings"
	"testing"
)

func TestSelectByRepoType(t *testing.T) {
	got, err := Select(true, false, "")
	if err != nil || got != LlamaCPP {
		t.Fatalf("gguf: %s %v", got, err)
	}
	got, err = Select(false, true, "")
	if err != nil || got != VLLM {
		t.Fatalf("safetensors: %s %v", got, err)
	}
}

func TestSelectOverride(t *testing.T) {
	got, err := Select(true, false, "vllm")
	if err != nil || got != VLLM {
		t.Fatalf("override: %s %v", got, err)
	}
	if _, err := Select(true, false, "tensorrt"); err == nil {
		t.Fatal("expected error")
	}
}

func TestToolParser(t *testing.T) {
	if ToolParser("Qwen2ForCausalLM", "qwen2", "") != "hermes" {
		t.Fatal("qwen2 should use hermes")
	}
}

func TestImagesArePinned(t *testing.T) {
	for _, name := range []string{LlamaCPP, VLLM} {
		_, digest, ok := strings.Cut(Image(name), "@sha256:")
		if raw, err := hex.DecodeString(digest); !ok || err != nil || len(raw) != 32 {
			t.Errorf("%s image %q has no complete digest", name, Image(name))
		}
	}
}
