//go:build !windows

package picker

import "os"

func ansi(_ int) bool { return os.Getenv("TERM") != "" && os.Getenv("TERM") != "dumb" }
