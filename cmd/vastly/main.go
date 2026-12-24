package main

import (
	"os"

	"github.com/niljub/vastly/internal/cli"
)

var version = "dev"

func main() {
	os.Exit(cli.Run(os.Args[1:], version))
}
