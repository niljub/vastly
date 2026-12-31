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

func TestWriteCollapsesDuplicateManagedKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	original := "KEEP=1\nOPENAI_BASE_URL=http://old\nMODEL=old\nOPENAI_API_KEY=stale\nOPENAI_BASE_URL=http://older\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, Endpoint{BaseURL: "http://new/v1", APIKey: "fresh", Model: "new"}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "KEEP=1\n") {
		t.Fatalf("unrelated line changed: %q", text)
	}
	if strings.Count(text, "OPENAI_BASE_URL=") != 1 || strings.Count(text, "OPENAI_API_KEY=") != 1 || strings.Count(text, "MODEL=") != 1 {
		t.Fatalf("duplicate managed keys remain: %q", text)
	}
	if !strings.Contains(text, "OPENAI_API_KEY=fresh") || strings.Contains(text, "stale") || strings.Contains(text, "http://old") {
		t.Fatalf("stale managed values remain: %q", text)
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
