//go:build !windows

package ffmpeg

import "os/exec"

func hideConsoleWindow(*exec.Cmd) {}
