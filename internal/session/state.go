package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/niljub/vastly/internal/config"
	"github.com/niljub/vastly/internal/vast"
)

type State struct {
	Seen       bool    `json:"seen,omitempty"` // Vast has returned this ID with this label
	Ready      bool    `json:"ready,omitempty"`
	Account    string  `json:"account,omitempty"`
	Owner      string  `json:"owner,omitempty"`
	EnvPath    string  `json:"env_path,omitempty"`
	Deleting   bool    `json:"deleting,omitempty"`
	Quote      float64 `json:"quote,omitempty"`
	InstanceID int64   `json:"instance_id"`
	Label      string  `json:"label"`
	Model      string  `json:"model"`
	Repo       string  `json:"repo"`
	Backend    string  `json:"backend"`
	APIKey     string  `json:"api_key"`
	LocalPort  int     `json:"local_port"`
	RemotePort int     `json:"remote_port"`
	BaseURL    string  `json:"base_url"`
	DPHTotal   float64 `json:"dph_total"`
	SSHHost    string  `json:"ssh_host,omitempty"`
	SSHPort    int     `json:"ssh_port,omitempty"`
}

func Load() (*State, error) {
	path, err := config.StatePath()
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
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	if !vast.IsVastlyLabel(st.Label) || st.InstanceID < 0 || (st.EnvPath != "" && !filepath.IsAbs(st.EnvPath)) {
		return nil, fmt.Errorf("invalid lease record, inspect state.json and the Vast console")
	}
	return &st, nil
}

func Save(st *State) error {
	if _, err := config.EnsureDir(); err != nil {
		return err
	}
	path, err := config.StatePath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, b)
}

func Clear() error {
	path, err := config.StatePath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// Bind a journal to its provider and credential without persisting the key.
// Rotating credentials requires reconciling the recorded account first.
func (rt *Runtime) account() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(rt.Vast.BaseURL+"\x00"+rt.Vast.APIKey)))
}
func (rt *Runtime) recorded() (*State, error) {
	st, err := Load()
	if err != nil {
		return nil, err
	}
	if st != nil && st.Account != "" && st.Account != rt.account() {
		return nil, fmt.Errorf("recorded lease belongs to another provider or credential; restore that configuration to reconcile it")
	}
	return st, nil
}

var errBusy = errors.New("another vastly command owns this session")

// Locks are held by an open descriptor and released by the OS on a crash.
// Never unlink a lock file while another process might have it open.
// The file names the last holder for diagnostics. Only the OS lock decides
// whether it is still running, and nothing ever signals the recorded PID.
func acquire(name, command string) (func(), error) {
	dir, err := config.EnsureDir()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errBusy) {
			if holder := lockHolder(name); holder != "" {
				return nil, fmt.Errorf("%w (%s)", err, holder)
			}
		}
		return nil, err
	}
	// A failed write only loses the diagnostic, never the lock.
	if f.Truncate(0) == nil {
		_, _ = f.WriteAt(fmt.Appendf(nil, "%s pid %d\n", command, os.Getpid()), 0)
	}
	return func() { _ = f.Close() }, nil
}

func lockHolder(name string) string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, name+".lock"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// activeUp reports the foreground session, if one holds the lock.
func activeUp() (string, bool, error) {
	dir, err := config.EnsureDir()
	if err != nil {
		return "", false, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "session.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = f.Close() }()
	err = lockFile(f)
	if err == nil || !errors.Is(err, errBusy) {
		return "", false, err
	}
	holder := lockHolder("session")
	return holder, strings.HasPrefix(holder, "up "), nil
}

// Flush and replace in the same directory. Never truncate the last recovery
// record while preparing its successor.
func atomicWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".vastly-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

// An explicit cleanup can cover several contracts, including ones created
// elsewhere. Its journal is separate from the local foreground session.
type target struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}
type cleanupJournal struct {
	Account string           `json:"account"`
	Pending map[int64]string `json:"pending"`
}

func journalPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cleanup.json"), nil
}
func (rt *Runtime) readCleanup() (*cleanupJournal, error) {
	path, err := journalPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &cleanupJournal{Account: rt.account(), Pending: map[int64]string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var j cleanupJournal
	if json.Unmarshal(b, &j) != nil || j.Account != rt.account() || j.Pending == nil {
		return nil, errors.New("invalid cleanup journal or changed provider credentials; inspect cleanup.json")
	}
	for id, label := range j.Pending {
		if id <= 0 || !vast.IsVastlyLabel(label) {
			return nil, errors.New("invalid cleanup target in cleanup.json")
		}
	}
	return &j, nil
}
func (j *cleanupJournal) save() error {
	path, err := journalPath()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	if len(j.Pending) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return syncDir(filepath.Dir(path))
	}
	return atomicWrite(path, b)
}
