package main

import (
	"os"

	"github.com/f64393403-create/bili-dl-go/internal/webui"
)

func main() {
	os.Exit(webui.Main(os.Args[1:]))
}
