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

func TestWritePreservesLongLinesAndForcesMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	long := "KEEP=" + strings.Repeat("x", 70*1024)
	if err := os.WriteFile(path, []byte(long+"\nAFTER=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, Endpoint{BaseURL: "http://127.0.0.1:1/v1", APIKey: "a b", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "AFTER=1") || !strings.Contains(string(b), `OPENAI_API_KEY="a b"`) {
		t.Fatalf("body=%s", b)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", st.Mode().Perm())
	}
}

func TestRemoveEndpointKeepsOtherKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("KEEP=1\nOPENAI_BASE_URL=http://x\nOPENAI_API_KEY=k\nMODEL=m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveEndpoint(path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "KEEP=1\n" {
		t.Fatalf("%q", b)
	}
}
