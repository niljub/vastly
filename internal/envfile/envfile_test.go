package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAndRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("KEEP=1\nOPENAI_API_KEY=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ep := Endpoint{BaseURL: "http://127.0.0.1:18080/v1", APIKey: "vk-test", Model: "qwen"}
	if err := Write(path, ep); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != ep {
		t.Fatalf("got %+v", got)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "KEEP=1") {
		t.Fatalf("lost existing key: %s", b)
	}
}
