package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/niljub/vastly/internal/config"
)

const (
	ToolsOK         = "ok"
	ToolsUnreliable = "unreliable"
	ToolsUnknown    = "unknown"
)

type ToolRecord struct {
	Name       string    `json:"name"`
	Backend    string    `json:"backend"`
	Status     string    `json:"status"`
	MeasuredAt time.Time `json:"measured_at"`
}

type toolsFile struct {
	Results []ToolRecord `json:"results"`
}

func toolsPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tools.json"), nil
}

func LoadToolResults() ([]ToolRecord, error) {
	path, err := toolsPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f toolsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return f.Results, nil
}

func SaveToolResult(name, backend, status string) error {
	if _, err := config.EnsureDir(); err != nil {
		return err
	}
	recs, err := LoadToolResults()
	if err != nil {
		return err
	}
	found := false
	now := time.Now().UTC()
	for i, r := range recs {
		if strings.EqualFold(r.Name, name) && strings.EqualFold(r.Backend, backend) {
			recs[i] = ToolRecord{Name: name, Backend: backend, Status: status, MeasuredAt: now}
			found = true
			break
		}
	}
	if !found {
		recs = append(recs, ToolRecord{Name: name, Backend: backend, Status: status, MeasuredAt: now})
	}
	path, err := toolsPath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(toolsFile{Results: recs}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// ToolIndex indexes all measured statuses once for the full listing.
type ToolIndex map[[2]string]string

func toolKey(name, backend string) [2]string {
	return [2]string{strings.ToLower(name), strings.ToLower(backend)}
}

func LoadToolIndex() (ToolIndex, error) {
	recs, err := LoadToolResults()
	if err != nil {
		return nil, err
	}
	index := make(ToolIndex, len(recs))
	for _, r := range recs {
		if r.Status != "" {
			index[toolKey(r.Name, r.Backend)] = r.Status
		}
	}
	return index, nil
}

func ToolsStatus(m Model) string {
	index, _ := LoadToolIndex()
	return index.Status(m)
}

func (index ToolIndex) Status(m Model) string {
	if s := index[toolKey(m.Name, m.Backend)]; s != "" {
		return s
	}
	if m.Tools != "" {
		return m.Tools
	}
	return ToolsUnknown
}
