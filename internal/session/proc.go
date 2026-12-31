package session

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/niljub/vastly/internal/config"
)

func stopPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "up.stop"), nil
}

func requestStop(owner string) error {
	path, err := stopPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return err
	}
	return atomicWrite(path, []byte(owner+"\n"))
}

func stopRequested(owner string) bool {
	path, err := stopPath()
	if err != nil {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && owner != "" && strings.TrimSpace(string(b)) == owner
}

func clearStop() error {
	path, err := stopPath()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
