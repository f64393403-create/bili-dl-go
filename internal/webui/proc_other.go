//go:build !windows

package webui

import "os/exec"

func hideConsoleWindow(*exec.Cmd) {}
