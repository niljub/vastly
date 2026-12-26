//go:build windows

package main

import "os"

func hangup() os.Signal { return nil }
