// Package envfile manages the three endpoint assignments in a project dotenv file.
package envfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type Endpoint struct {
	BaseURL string
	APIKey  string
	Model   string
}

var endpointKeys = []string{"OPENAI_BASE_URL", "OPENAI_API_KEY", "MODEL"}

type document struct {
	raw       []byte
	rest      []byte
	fields    map[string]string
	duplicate bool
}

func (d document) endpoint() Endpoint {
	return Endpoint{BaseURL: d.fields["OPENAI_BASE_URL"], APIKey: d.fields["OPENAI_API_KEY"], Model: d.fields["MODEL"]}
}

func (ep Endpoint) complete() bool {
	return ep.BaseURL != "" && ep.APIKey != "" && ep.Model != ""
}

func (d document) available(path string) error {
	if len(d.fields) != 0 {
		return fmt.Errorf("%s already contains endpoint settings (OPENAI_BASE_URL, OPENAI_API_KEY or MODEL). Run in a separate directory or move those settings first", path)
	}
	return nil
}

// CheckAvailable rejects collisions before rental. WriteOwned repeats this check
// under the writer lock because starting a model may take several minutes.
func CheckAvailable(path string) error {
	return locked(path, func(d document) error { return d.available(path) })
}

// WriteOwned adds a new endpoint only when none of its keys is already present.
func WriteOwned(path string, ep Endpoint) error {
	return write(path, ep, true)
}

// Write explicitly replaces existing assignments. Sessions must use WriteOwned.
func Write(path string, ep Endpoint) error {
	return write(path, ep, false)
}

func write(path string, ep Endpoint, exclusive bool) error {
	if !ep.complete() {
		return errors.New("incomplete endpoint")
	}
	var block strings.Builder
	for i, value := range []string{ep.BaseURL, ep.APIKey, ep.Model} {
		if strings.ContainsAny(value, "\r\n\x00") || !utf8.ValidString(value) {
			return fmt.Errorf("invalid %s value", endpointKeys[i])
		}
		block.WriteString(endpointKeys[i] + "=" + quote(value) + "\n")
	}
	return locked(path, func(d document) error {
		if exclusive {
			if err := d.available(path); err != nil {
				return err
			}
		}
		// Prepend so even an unterminated final line survives a full round trip.
		return replace(path, d.raw, append([]byte(block.String()), d.rest...))
	})
}

// RemoveOwned leaves other sessions, user edits and ambiguous duplicates alone.
func RemoveOwned(path string, ep Endpoint) error {
	if !ep.complete() {
		return nil
	}
	return locked(path, func(d document) error {
		if d.duplicate || d.endpoint() != ep {
			return nil
		}
		return replace(path, d.raw, d.rest)
	})
}

// RemoveEndpoint is for explicit removal of all endpoint assignments.
func RemoveEndpoint(path string) error {
	return locked(path, func(d document) error {
		if len(d.fields) == 0 {
			return nil
		}
		return replace(path, d.raw, d.rest)
	})
}

func Read(path string) (Endpoint, error) {
	d, err := load(path)
	if err != nil {
		return Endpoint{}, err
	}
	if d.duplicate || !d.endpoint().complete() {
		return Endpoint{}, fmt.Errorf("%s needs exactly one OPENAI_BASE_URL, OPENAI_API_KEY and MODEL", path)
	}
	return d.endpoint(), nil
}

func load(path string) (document, error) {
	raw, err := readRegular(path)
	if err != nil {
		return document{}, err
	}
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) || bytes.HasPrefix(raw, []byte("\ufeff")) {
		return document{}, fmt.Errorf("%s must be plain UTF-8 text without a byte order mark", path)
	}
	d := document{raw: raw, fields: make(map[string]string)}
	for line := range bytes.SplitAfterSeq(raw, []byte("\n")) {
		k, v, ok := strings.Cut(strings.TrimSpace(string(line)), "=")
		parts := strings.Fields(k)
		if len(parts) == 2 && parts[0] == "export" {
			parts = parts[1:]
		}
		if ok && len(parts) == 1 {
			switch parts[0] {
			case "OPENAI_BASE_URL", "OPENAI_API_KEY", "MODEL":
				if _, exists := d.fields[parts[0]]; exists {
					d.duplicate = true
				}
				d.fields[parts[0]] = unquote(strings.TrimSpace(v))
				continue
			}
		}
		d.rest = append(d.rest, line...)
	}
	return d, nil
}

var shellEscape = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "\x60", "\\\x60")
var shellUnescape = strings.NewReplacer("\\\\", "\\", "\\\"", "\"", "\\$", "$", "\\\x60", "\x60")

func quote(v string) string {
	if strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_/.:+-") == "" {
		return v
	}
	return "\"" + shellEscape.Replace(v) + "\""
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return shellUnescape.Replace(v[1 : len(v)-1])
	}
	return v
}

// A separate lock survives replacing the target inode. A crashed writer leaves
// a visible lock that requires review instead of silently clobbering another edit.
func locked(path string, fn func(document) error) error {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if !dir.IsDir() {
		return fmt.Errorf("endpoint directory %s is not a real directory", filepath.Dir(path))
	}
	lock := path + ".vastly.lock"
	if err := os.Mkdir(lock, 0o700); err != nil {
		return fmt.Errorf("cannot lock %s: %w", path, err)
	}
	defer func() { _ = os.Remove(lock) }()
	d, err := load(path)
	if err != nil {
		return err
	}
	return fn(d)
}

func readRegular(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(st, actual) {
		return nil, fmt.Errorf("%s changed while opening", path)
	}
	return io.ReadAll(f)
}

func replace(path string, previous, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".vastly-env-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, err := readRegular(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(previous, current) || (previous == nil) != (current == nil) {
		return fmt.Errorf("%s changed during update", path)
	}
	return os.Rename(tmp.Name(), path)
}
