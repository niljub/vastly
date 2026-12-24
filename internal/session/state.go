package session

import (
	"encoding/json"
	"os"

	"github.com/niljub/vastly/internal/config"
)

type State struct {
	InstanceID int64   `json:"instance_id"`
	Label      string  `json:"label"`
	Model      string  `json:"model"`
	Repo       string  `json:"repo"`
	Backend    string  `json:"backend"`
	APIKey     string  `json:"api_key"`
	LocalPort  int     `json:"local_port"`
	RemotePort int     `json:"remote_port"`
	Direct     bool    `json:"direct"`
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
	return os.WriteFile(path, b, 0o600)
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
	return err
}
