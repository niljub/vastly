package envfile

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

type Endpoint struct {
	BaseURL string
	APIKey  string
	Model   string
}

var endpointKeys = []string{"OPENAI_BASE_URL", "OPENAI_API_KEY", "MODEL"}

func Write(path string, ep Endpoint) error {
	lines, err := readLines(path)
	if err != nil {
		return err
	}
	lines = upsert(lines, "OPENAI_BASE_URL", ep.BaseURL)
	lines = upsert(lines, "OPENAI_API_KEY", ep.APIKey)
	lines = upsert(lines, "MODEL", ep.Model)
	lines = dropDuplicateManaged(lines)
	return writeAtomic(path, lines)
}

func RemoveEndpoint(path string) error {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	lines, err := readLines(path)
	if err != nil {
		return err
	}
	drop := map[string]bool{}
	for _, k := range endpointKeys {
		drop[k] = true
	}
	out := lines[:0]
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || !strings.Contains(line, "=") {
			out = append(out, line)
			continue
		}
		k, _, _ := strings.Cut(line, "=")
		if drop[strings.TrimSpace(k)] {
			continue
		}
		out = append(out, line)
	}
	return writeAtomic(path, out)
}

func Read(path string) (Endpoint, error) {
	lines, err := readLines(path)
	if err != nil {
		return Endpoint{}, err
	}
	vals := map[string]string{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vals[strings.TrimSpace(k)] = unquote(strings.TrimSpace(v))
	}
	ep := Endpoint{
		BaseURL: vals["OPENAI_BASE_URL"],
		APIKey:  vals["OPENAI_API_KEY"],
		Model:   vals["MODEL"],
	}
	if ep.BaseURL == "" || ep.APIKey == "" || ep.Model == "" {
		return ep, fmt.Errorf("%s is missing OPENAI_BASE_URL, OPENAI_API_KEY, or MODEL", path)
	}
	return ep, nil
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReader(f)
	var lines []string
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			lines = append(lines, strings.TrimRight(line, "\r\n"))
		}
		if err == io.EOF {
			return lines, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func upsert(lines []string, key, value string) []string {
	line := key + "=" + quote(value)
	for i, existing := range lines {
		trim := strings.TrimSpace(existing)
		if trim == "" || strings.HasPrefix(trim, "#") || !strings.Contains(existing, "=") {
			continue
		}
		k, _, _ := strings.Cut(existing, "=")
		if strings.TrimSpace(k) == key {
			lines[i] = line
			return lines
		}
	}
	return append(lines, line)
}

func dropDuplicateManaged(lines []string) []string {
	seen := map[string]bool{}
	out := lines[:0]
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || !strings.Contains(line, "=") {
			out = append(out, line)
			continue
		}
		k, _, _ := strings.Cut(line, "=")
		key := strings.TrimSpace(k)
		managed := false
		for _, want := range endpointKeys {
			if key == want {
				managed = true
				break
			}
		}
		if managed && seen[key] {
			continue
		}
		if managed {
			seen[key] = true
		}
		out = append(out, line)
	}
	return out
}

func quote(v string) string {
	if v == "" || strings.ContainsAny(v, " \t#\"'\\$`") {
		return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
	}
	return v
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return strings.ReplaceAll(v[1:len(v)-1], `\"`, `"`)
	}
	return v
}

func writeAtomic(path string, lines []string) error {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Chmod(path, 0o600)
}
