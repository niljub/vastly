package launch

import (
	"strings"
	"testing"

	"github.com/niljub/vastly/internal/catalog"
)

func TestOnstartLlamaAndVLLM(t *testing.T) {
	g := catalog.Defaults()[0]
	s := Onstart(g, 8192, "vk-secret", "", false)
	if !strings.Contains(s, "--jinja") || !strings.Contains(s, "--hf-file") {
		t.Fatal(s)
	}
	if strings.Contains(s, "0.0.0.0") {
		t.Fatal("tunnel mode should bind localhost")
	}
	v := catalog.Defaults()[2]
	s = Onstart(v, 8192, "vk-secret", "hf_xxx", true)
	if !strings.Contains(s, "--enable-auto-tool-choice") || !strings.Contains(s, "hermes") {
		t.Fatal(s)
	}
	if !strings.Contains(s, "0.0.0.0") {
		t.Fatal("direct mode should bind all")
	}
}
