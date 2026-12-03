//go:build !windows

package downloader

import "os/exec"

func hideConsoleWindow(*exec.Cmd) {}
