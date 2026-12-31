//go:build unix

package main

import (
	"os"
	"syscall"
)

func hangup() os.Signal { return syscall.SIGHUP }
