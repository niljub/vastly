package session

import (
	"os"
	"path/filepath"
)

func stopPath() (string, error) {
	path, err := pidPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "up.stop"), nil
}

func requestStop() error {
	path, err := stopPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("stop\n"), 0o600)
}

func stopRequested() bool {
	path, err := stopPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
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
