package envfile

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

type Endpoint struct {
	BaseURL string
	APIKey  string
	Model   string
}

func Write(path string, ep Endpoint) error {
	type kv struct {
		key  string
		line string
		raw  bool
	}
	var rows []kv
	seen := map[string]int{}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			trim := strings.TrimSpace(line)
			if trim == "" || strings.HasPrefix(trim, "#") || !strings.Contains(line, "=") {
				rows = append(rows, kv{line: line, raw: true})
				continue
			}
			k, _, _ := strings.Cut(line, "=")
			k = strings.TrimSpace(k)
			seen[k] = len(rows)
			rows = append(rows, kv{key: k, line: line})
		}
		_ = f.Close()
	}
	set := func(k, v string) {
		line := k + "=" + v
		if i, ok := seen[k]; ok {
			rows[i].line = line
			return
		}
		seen[k] = len(rows)
		rows = append(rows, kv{key: k, line: line})
	}
	set("OPENAI_BASE_URL", ep.BaseURL)
	set("OPENAI_API_KEY", ep.APIKey)
	set("MODEL", ep.Model)

	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.line)
		b.WriteByte('\n')
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func Read(path string) (Endpoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return Endpoint{}, err
	}
	defer func() { _ = f.Close() }()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vals[strings.TrimSpace(k)] = strings.TrimSpace(v)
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
