package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/niljub/vastly/internal/config"
)

type Model struct {
	Name           string   `json:"name"`
	Revision       string   `json:"revision,omitempty"`
	Repo           string   `json:"repo"`
	Backend        string   `json:"backend"` // llamacpp | vllm
	Quant          string   `json:"quant,omitempty"`
	HFFile         string   `json:"hf_file,omitempty"`
	Files          []string `json:"files,omitempty"`
	FileBytes      int64    `json:"file_bytes,omitempty"`
	ParamCount     int64    `json:"param_count,omitempty"`
	DType          string   `json:"dtype,omitempty"`
	Architecture   string   `json:"architecture,omitempty"`
	Layers         int      `json:"layers,omitempty"`
	KVHeads        int      `json:"kv_heads,omitempty"`
	HeadDim        int      `json:"head_dim,omitempty"`
	MaxContext     int      `json:"max_context,omitempty"`
	DefaultContext int      `json:"default_context,omitempty"`
	ToolParser     string   `json:"tool_parser,omitempty"`
	Tools          string   `json:"tools,omitempty"` // ok | unreliable | unknown
	Notes          string   `json:"notes,omitempty"`
}

func Defaults() []Model {
	return []Model{
		{
			Name:           "qwen4-35b-abliterated",
			Repo:           "SC117/Qwen4-35B-A3B-abliterated-UD-GGUF",
			Backend:        "llamacpp",
			Quant:          "UD-Q4_K_XL",
			HFFile:         "UD-Q4_K_XL/Qwen4-35B-A3B-abliterated-UD-Q4_K_XL-00001-of-00002.gguf",
			Files:          []string{"UD-Q4_K_XL/Qwen4-35B-A3B-abliterated-UD-Q4_K_XL-00001-of-00002.gguf", "UD-Q4_K_XL/Qwen4-35B-A3B-abliterated-UD-Q4_K_XL-00002-of-00002.gguf"},
			FileBytes:      36239364384,
			Architecture:   "qwen4exp",
			Layers:         41,
			KVHeads:        2,
			HeadDim:        256,
			MaxContext:     1048576,
			DefaultContext: 8192,
			Tools:          "ok",
			Notes:          "MoE GGUF, about 36 GB. Needs a recent llama.cpp build (qwen4exp).",
		},
		{
			Name:           "qwen2.5-coder-32b",
			Repo:           "Qwen/Qwen2.5-Coder-32B-Instruct",
			Backend:        "vllm",
			ParamCount:     32763876352,
			FileBytes:      65527904936,
			DType:          "BF16",
			Architecture:   "Qwen2ForCausalLM",
			Layers:         64,
			KVHeads:        8,
			HeadDim:        128,
			MaxContext:     32768,
			DefaultContext: 8192,
			ToolParser:     "hermes",
			Notes:          "Full-weight safetensors. Hermes tool parser. Needs an 80 GB GPU at typical context.",
		},
		{
			Name:           "qwen2.5-coder-7b",
			Repo:           "Qwen/Qwen2.5-Coder-7B-Instruct",
			Backend:        "vllm",
			ParamCount:     7615616512,
			FileBytes:      15231299616,
			DType:          "BF16",
			Architecture:   "Qwen2ForCausalLM",
			Layers:         28,
			KVHeads:        4,
			HeadDim:        128,
			MaxContext:     32768,
			DefaultContext: 8192,
			ToolParser:     "hermes",
			Tools:          "unreliable",
			Notes:          "Smaller safetensors example with the hermes tool parser.",
		},
	}
}

type fileStore struct {
	Models []Model `json:"models"`
}

func LoadUser() ([]Model, error) {
	path, err := config.ModelsPath()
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
	var st fileStore
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("read models file: %w", err)
	}
	return st.Models, nil
}

func SaveUser(models []Model) error {
	if _, err := config.EnsureDir(); err != nil {
		return err
	}
	path, err := config.ModelsPath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(fileStore{Models: models}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func All() ([]Model, error) {
	user, err := LoadUser()
	if err != nil {
		return nil, err
	}
	out := append([]Model{}, Defaults()...)
	seen := map[string]bool{}
	for _, m := range out {
		seen[strings.ToLower(m.Name)] = true
	}
	for _, m := range user {
		name := strings.ToLower(m.Name)
		if seen[name] {
			if ReservedName(m.Name) {
				continue
			}
			return nil, fmt.Errorf("duplicate user alias %q in models file", m.Name)
		}
		seen[name] = true
		out = append(out, m)
	}
	return out, nil
}

func Lookup(name string) (Model, error) {
	return LookupSpec(name, "")
}

func LookupSpec(name, quant string) (Model, error) {
	all, err := All()
	if err != nil {
		return Model{}, err
	}
	want := strings.ToLower(strings.TrimSpace(name))
	quant = strings.TrimSpace(quant)
	if strings.Contains(want, "/") {
		var repoMatches []Model
		knownRepo := false
		for _, m := range all {
			if strings.ToLower(m.Repo) != want {
				continue
			}
			knownRepo = true
			if quant == "" || strings.EqualFold(m.Quant, quant) {
				repoMatches = append(repoMatches, m)
			}
		}
		if len(repoMatches) == 1 {
			return repoMatches[0], nil
		}
		if len(repoMatches) > 1 {
			return Model{}, fmt.Errorf("repo %s has several entries; pass --quant", name)
		}
		if knownRepo {
			return Model{}, fmt.Errorf("repo %s has no quant %q", name, quant)
		}
	}
	for _, m := range all {
		if strings.ToLower(m.Name) == want {
			if quant != "" && !strings.EqualFold(m.Quant, quant) {
				return Model{}, fmt.Errorf("model %s is quant %s, not %s", m.Name, m.Quant, quant)
			}
			return m, nil
		}
	}
	return Model{}, fmt.Errorf("unknown model %q (run vastly models)", name)
}

func ReservedName(name string) bool {
	for _, m := range Defaults() {
		if strings.EqualFold(m.Name, name) {
			return true
		}
	}
	return false
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+/-]*$`)

func ValidName(name string) bool { return validName.MatchString(name) }

func Add(m Model) error { return SaveModel(m, false) }

// SaveModel only allows overwriting an existing alias with explicit consent.
func SaveModel(m Model, replace bool) error {
	if !ValidName(m.Name) {
		return fmt.Errorf("invalid model name %q", m.Name)
	}

	if ReservedName(m.Name) {
		return fmt.Errorf("name %q is reserved for a shipped model", m.Name)
	}
	user, err := LoadUser()
	if err != nil {
		return err
	}
	for i, existing := range user {
		if strings.EqualFold(existing.Name, m.Name) {
			if !replace {
				return fmt.Errorf("alias %q already names %s; pass --replace to replace it", m.Name, existing.Repo)
			}
			user[i] = m
			return SaveUser(user)
		}
	}
	user = append(user, m)
	return SaveUser(user)
}

func FindExisting(repo, quant string) (Model, bool) {
	all, err := All()
	if err != nil {
		return Model{}, false
	}
	for _, m := range all {
		if strings.EqualFold(m.Repo, repo) && strings.EqualFold(m.Quant, quant) {
			return m, true
		}
	}
	return Model{}, false
}

func ShortName(repo string) string {
	base := repo
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		base = repo[i+1:]
	}
	base = strings.TrimSuffix(base, ".git")
	base = strings.ToLower(base)
	base = strings.ReplaceAll(base, "_", "-")
	for _, suf := range []string{"-ud-gguf", "-gguf", "-instruct", "-chat"} {
		base = strings.TrimSuffix(base, suf)
	}
	return base
}

func Alias(repo, quant string) string {
	base := ShortName(repo)
	if strings.TrimSpace(quant) == "" {
		return base
	}
	return base + "-" + strings.ToLower(strings.TrimSpace(quant))
}

func DownloadBytes(m Model) int64 {
	if m.FileBytes > 0 {
		return m.FileBytes
	}
	if m.ParamCount > 0 {
		n := 2
		switch strings.ToUpper(m.DType) {
		case "F32", "FP32", "FLOAT32":
			n = 4
		case "F8", "FP8", "INT8":
			n = 1
		}
		return m.ParamCount * int64(n)
	}
	return 0
}

func ConfigPathHint() string {
	p, err := config.ModelsPath()
	if err != nil {
		return filepath.Join("~", ".config", "vastly", "models.json")
	}
	return p
}
