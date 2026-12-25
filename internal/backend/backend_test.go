package backend

import "testing"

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
