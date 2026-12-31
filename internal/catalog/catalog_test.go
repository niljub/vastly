package catalog

import (
	"strings"
	"testing"
)

func TestLookupExactNameAndRepoQuant(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	m, err := Lookup("qwen2.5-coder-7b")
	if err != nil || m.Name != "qwen2.5-coder-7b" {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := LookupSpec("Qwen/Qwen2.5-Coder-7B-Instruct", ""); err != nil {
		t.Fatal(err)
	}
	if err := Add(Model{Name: "demo-q4", Repo: "org/demo", Quant: "Q4_K_M", Backend: "llamacpp", FileBytes: 1}); err != nil {
		t.Fatal(err)
	}
	if err := Add(Model{Name: "demo-q5", Repo: "org/demo", Quant: "Q5_K_M", Backend: "llamacpp", FileBytes: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := LookupSpec("org/demo", ""); err == nil || !strings.Contains(err.Error(), "--quant") {
		t.Fatalf("expected --quant requirement, got %v", err)
	}
	got, err := LookupSpec("org/demo", "Q5_K_M")
	if err != nil || got.Name != "demo-q5" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestExactRepoBeatsAlias(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	shipped := Defaults()[2]
	if err := Add(Model{Name: shipped.Repo, Repo: "org/other", Backend: "vllm", FileBytes: 1, ParamCount: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := Lookup(shipped.Repo)
	if err != nil || got.Repo != shipped.Repo || got.Name != shipped.Name {
		t.Fatalf("exact repo was redirected: %+v %v", got, err)
	}
}

func TestAddRejectsShippedName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)
	err := Add(Model{Name: "qwen2.5-coder-7b", Repo: "org/other", Backend: "vllm", FileBytes: 1})
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("got %v", err)
	}
}

func TestAliasIncludesQuant(t *testing.T) {
	if got := Alias("org/Foo-GGUF", "Q4_K_M"); got != "foo-q4_k_m" {
		t.Fatal(got)
	}
	if ShortName("org/Foo-GGUF") == Alias("org/Foo-GGUF", "Q4_K_M") {
		t.Fatal("alias should include quant")
	}
}

func TestMissingRepoQuantCannotResolveAnUnrelatedAlias(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	shipped := Defaults()[2]
	if err := Add(Model{Name: shipped.Repo, Repo: "org/other", Backend: "llamacpp", Quant: "Q4_K_M"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{shipped.Repo, shipped.Name} {
		if m, err := LookupSpec(key, "Q4_K_M"); err == nil {
			t.Fatalf("unavailable quant selected %+v", m)
		}
	}
}

func TestReplacingUserAliasRequiresConsent(t *testing.T) {
	t.Setenv("VASTLY_CONFIG_DIR", t.TempDir())
	first := Model{Name: "demo", Repo: "org/first", Backend: "vllm"}
	other := Model{Name: "DEMO", Repo: "org/second", Backend: "vllm"}
	if err := Add(first); err != nil {
		t.Fatal(err)
	}
	if err := Add(other); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("unexpected consent error %v", err)
	}
	if m, err := Lookup("demo"); err != nil || m.Repo != first.Repo {
		t.Fatalf("alias was overwritten %+v %v", m, err)
	}
	if err := SaveModel(other, true); err != nil {
		t.Fatal(err)
	}
	if m, err := Lookup("demo"); err != nil || m.Repo != other.Repo {
		t.Fatalf("replacement failed %+v %v", m, err)
	}
	if err := SaveModel(Defaults()[0], true); err == nil {
		t.Fatal("replaced shipped alias")
	}
}
