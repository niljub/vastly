package catalog

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

func TestToolsStatusMeasuredOverridesShipped(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VASTLY_CONFIG_DIR", dir)

	seven, err := Lookup("qwen2.5-coder-7b")
	if err != nil {
		t.Fatal(err)
	}
	if got := ToolsStatus(seven); got != ToolsUnreliable {
		t.Fatalf("shipped 7b: %s", got)
	}
	qwen4, err := Lookup("qwen4-35b-abliterated")
	if err != nil {
		t.Fatal(err)
	}
	if got := ToolsStatus(qwen4); got != ToolsOK {
		t.Fatalf("shipped qwen4: %s", got)
	}
	thirty, err := Lookup("qwen2.5-coder-32b")
	if err != nil {
		t.Fatal(err)
	}
	if got := ToolsStatus(thirty); got != ToolsUnknown {
		t.Fatalf("shipped 32b: %s", got)
	}

	if err := SaveToolResult(seven.Name, seven.Backend, ToolsOK); err != nil {
		t.Fatal(err)
	}
	if got := ToolsStatus(seven); got != ToolsOK {
		t.Fatalf("measured override: %s", got)
	}
	recs, err := LoadToolResults()
	if err != nil || len(recs) != 1 || recs[0].MeasuredAt.IsZero() {
		t.Fatalf("persist: %+v %v", recs, err)
	}
}

// Benchmark the same lookup path used by the list command, including one file
// read and decode for the entire catalog.
func BenchmarkListToolStatus(b *testing.B) {
	b.Setenv("VASTLY_CONFIG_DIR", b.TempDir())
	const count = 10000
	models := make([]Model, count)
	records := make([]ToolRecord, count)
	for i := range models {
		name := "demo-" + strconv.Itoa(i)
		models[i] = Model{Name: name, Backend: "vllm"}
		records[i] = ToolRecord{Name: name, Backend: "vllm", Status: ToolsOK}
	}
	path, err := toolsPath()
	if err != nil {
		b.Fatal(err)
	}
	blob, err := json.Marshal(toolsFile{Results: records})
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, blob, 0o600); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		index, err := LoadToolIndex()
		if err != nil {
			b.Fatal(err)
		}
		for _, m := range models {
			if index.Status(m) != ToolsOK {
				b.Fatal("wrong result")
			}
		}
	}
}
