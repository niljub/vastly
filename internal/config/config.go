package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	DefaultMaxPrice = 1.20
	DefaultContext  = 8192
	LabelPrefix     = "vastly-"
)

// Dir returns the vastly config directory (~/.config/vastly on Linux).
func Dir() (string, error) {
	if override := strings.TrimSpace(os.Getenv("VASTLY_CONFIG_DIR")); override != "" {
		return override, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "vastly"), nil
}

func EnsureDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func ModelsPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "models.json"), nil
}

func StatePath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "state.json"), nil
}

func SSHKeyPath() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "id_ed25519"), nil
}

// VastAPIKey loads the Vast.ai key from VAST_API_KEY or the official vastai CLI file.
// The returned value must never be logged.
func VastAPIKey() (string, error) {
	if k := strings.TrimSpace(os.Getenv("VAST_API_KEY")); k != "" {
		return k, nil
	}
	candidates := []string{}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".config", "vastai", "vast_api_key"))
	}
	if cfg, err := os.UserConfigDir(); err == nil {
		candidates = append(candidates, filepath.Join(cfg, "vastai", "vast_api_key"))
	}
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, nil
		}
	}
	return "", fmt.Errorf("Vast.ai API key not found: set VAST_API_KEY or write it to ~/.config/vastai/vast_api_key")
}

func HFToken() string {
	return strings.TrimSpace(os.Getenv("HF_TOKEN"))
}

func VastBaseURL() string {
	if u := strings.TrimSpace(os.Getenv("VASTLY_VAST_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://console.vast.ai"
}

func HFBaseURL() string {
	if u := strings.TrimSpace(os.Getenv("VASTLY_HF_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://huggingface.co"
}
