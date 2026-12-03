package main

import (
	"os"

	"github.com/f64393403-create/bili-dl-go/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
