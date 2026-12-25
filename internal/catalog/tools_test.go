package catalog

import (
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
