package envfile

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func sampleEndpoint() Endpoint {
	return Endpoint{BaseURL: "http://127.0.0.1:8800/v1", APIKey: "synthetic", Model: "example"}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOwnedRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	raw := []byte("# comment\r\nKEEP=" + strings.Repeat("x", 70000) + "\r\nNO_NEWLINE=1")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ep := sampleEndpoint()
	ep.Model = "space \" $dollar \\ '\x60literal\x60"
	if err := CheckAvailable(path); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwned(path, ep); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil || got != ep {
		t.Fatalf("roundtrip = %#v %v", got, err)
	}
	written := mustRead(t, path)
	if !bytes.HasSuffix(written, raw) || !bytes.Contains(written, []byte("\\$dollar")) {
		t.Fatal("data changed or shell quoting lost")
	}
	other := ep
	other.Model = "other"
	if err := RemoveOwned(path, other); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustRead(t, path), written) {
		t.Fatal("removed another session")
	}
	if err := RemoveOwned(path, ep); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustRead(t, path), raw) {
		t.Fatal("unrelated bytes changed")
	}
}

func TestOwnedRefusesCollisionsAndCorruption(t *testing.T) {
	for _, raw := range []string{"MODEL=", " export\tOPENAI_BASE_URL=old\r\n", " OPENAI_API_KEY = old", "MODEL=a\nMODEL=b", "A=\x00", "\xff", "\ufeffMODEL=user"} {
		path := filepath.Join(t.TempDir(), ".env")
		if err := CheckAvailable(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if CheckAvailable(path) == nil || WriteOwned(path, sampleEndpoint()) == nil {
			t.Fatalf("accepted %q", raw)
		}
		if string(mustRead(t, path)) != raw {
			t.Fatal("changed original")
		}
	}
}

func TestOwnedRefusesDuplicateCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	ep := sampleEndpoint()
	if err := WriteOwned(path, ep); err != nil {
		t.Fatal(err)
	}
	b := append(mustRead(t, path), []byte("MODEL=example\n")...)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path); err == nil {
		t.Fatal("ambiguous read")
	}
	if err := RemoveOwned(path, ep); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mustRead(t, path), b) {
		t.Fatal("ambiguous endpoint removed")
	}
}

func TestOwnedRefusesLinkAndNonFile(t *testing.T) {
	dir := t.TempDir()
	if WriteOwned(dir, sampleEndpoint()) == nil {
		t.Fatal("directory accepted")
	}
	path := filepath.Join(dir, ".env")
	target := filepath.Join(dir, "project")
	if err := os.WriteFile(target, []byte("OTHER=1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	if CheckAvailable(path) == nil || WriteOwned(path, sampleEndpoint()) == nil || RemoveOwned(path, sampleEndpoint()) == nil {
		t.Fatal("symlink accepted")
	}
	linkDir := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwned(filepath.Join(linkDir, "env"), sampleEndpoint()); err == nil {
		t.Fatal("linked parent accepted")
	}
	if string(mustRead(t, target)) != "OTHER=1" {
		t.Fatal("changed target")
	}
}

func TestOwnedConcurrentPublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	result := make(chan error, 8)
	for range 8 {
		go func() { result <- WriteOwned(path, sampleEndpoint()) }()
	}
	n := 0
	for range 8 {
		if <-result == nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d successful writers", n)
	}
	if ep, err := Read(path); err != nil || ep != sampleEndpoint() {
		t.Fatalf("invalid result %v %v", ep, err)
	}
}

func TestOwnedPreservesEditsAndFailedWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("NEW=edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if replace(path, []byte("OLD=value"), []byte("REPLACEMENT=1")) == nil {
		t.Fatal("ignored concurrent edit")
	}
	ep := sampleEndpoint()
	ep.Model = "bad\nline"
	if WriteOwned(path, ep) == nil {
		t.Fatal("accepted newline")
	}
	if string(mustRead(t, path)) != "NEW=edit" {
		t.Fatal("original lost")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary files left behind %v %v", files, err)
	}
}

func TestOwnedInterruptedWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("KEEP=original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".vastly.lock", 0700); err != nil {
		t.Fatal(err)
	}
	if CheckAvailable(path) == nil || WriteOwned(path, sampleEndpoint()) == nil {
		t.Fatal("ignored active or interrupted write")
	}
	if string(mustRead(t, path)) != "KEEP=original" {
		t.Fatal("lost original")
	}
}

func TestOwnedQuotedShellValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	path := filepath.Join(t.TempDir(), ".env")
	ep := sampleEndpoint()
	ep.Model = "single' double\" \\ space $HOME literal"
	if err := WriteOwned(path, ep); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected private endpoint file, got %v %v", st, err)
	}
	cmd := exec.Command("/bin/sh", "-c", `. "$1" && printf %s "$MODEL"`, "sh", path)
	cmd.Env = []string{"HOME=/test"}
	out, err := cmd.Output()
	if err != nil || string(out) != ep.Model {
		t.Fatalf("shell roundtrip = %q, %v", out, err)
	}
}
