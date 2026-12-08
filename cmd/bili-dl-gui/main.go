// Command bili-dl-gui launches the standalone Desktop Web UI for bili-dl.
//
// On Windows, compile with -ldflags="-s -w -H=windowsgui" (via `make build-windows`)
// to produce a consoleless desktop executable featuring a native Win32 COM
// Explorer folder picker dialog, drag-and-drop Cookie import, real-time 4-stage
// SSE download progress, and automatic shutdown when the window is closed.
//
// # Installation
//
//	go install github.com/f64393403-create/bili-dl-go/cmd/bili-dl-gui@latest
package main

import (
	"os"

	"github.com/f64393403-create/bili-dl-go/internal/webui"
)

func main() {
	os.Exit(webui.Main(os.Args[1:]))
}
