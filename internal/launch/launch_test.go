package launch

import (
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/catalog"
)

func TestDiskGBHeadroom(t *testing.T) {
	gguf := catalog.Defaults()[0] // ~36.2 GB
	if got := DiskGB(gguf); got != 57 {
		t.Fatalf("llama disk=%d want 57", got)
	}
	v7 := catalog.Defaults()[2] // ~15.2 GB
	if got := DiskGB(v7); got != 56 {
		t.Fatalf("vllm 7b disk=%d want 56", got)
	}
	v32 := catalog.Defaults()[1] // ~65.5 GB
	if got := DiskGB(v32); got != 106 {
		t.Fatalf("vllm 32b disk=%d want 106", got)
	}
	if got := ResolveDiskGB(gguf, 80); got != 80 {
		t.Fatalf("override=%d", got)
	}
}

func TestOnstartLlamaAndVLLM(t *testing.T) {
	g := catalog.Defaults()[0]
	s := Onstart(g, 8192, "vk-secret", "")
	if !strings.Contains(s, "--jinja") || !strings.Contains(s, "aria2c -x16") {
		t.Fatal(s)
	}
	if strings.Contains(s, "0.0.0.0") {
		t.Fatal("tunnel mode should bind localhost")
	}
	v := catalog.Defaults()[2]
	if !strings.Contains(Onstart(v, 8192, "vk", ""), "HF_HUB_ENABLE_HF_TRANSFER") {
		t.Fatal("vllm should enable hf_transfer")
	}
	gTok := Onstart(g, 8192, "vk-secret", "hf_xxx")
	if !strings.Contains(gTok, `Authorization: Bearer $HF_TOKEN`) {
		t.Fatal("gguf download should send HF_TOKEN")
	}
	if strings.Contains(gTok, "hf_xxx") && !strings.Contains(gTok, "export HF_TOKEN=") {
		t.Fatal("token should only appear as the exported env assignment")
	}
	s = Onstart(v, 8192, "vk-secret", "hf_xxx")
	if !strings.Contains(s, "--enable-auto-tool-choice") || !strings.Contains(s, "hermes") {
		t.Fatal(s)
	}
	if strings.Contains(s, "0.0.0.0") || !strings.Contains(s, "--host 127.0.0.1") {
		t.Fatal("server must bind localhost for the SSH tunnel")
	}
	env := Env(v, "vk", "")
	for k := range env {
		if strings.HasPrefix(k, "-p ") {
			t.Fatalf("public port mapping must not be requested: %s", k)
		}
	}
}
