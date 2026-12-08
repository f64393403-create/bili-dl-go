//go:build !windows

package webui

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// defaultPickDir invokes the native desktop folder picker on macOS (AppleScript
// choose folder) or Linux (zenity / kdialog) when available.
func defaultPickDir(initialDir, title string) (string, bool, error) {
	prompt := strings.TrimSpace(title)
	if prompt == "" {
		prompt = "选择保存目录"
	}
	startDir := strings.TrimSpace(initialDir)
	if startDir != "" {
		if fi, err := os.Stat(startDir); err != nil || !fi.IsDir() {
			startDir = ""
		}
	}

	if runtime.GOOS == "darwin" {
		esc := func(s string) string {
			s = strings.ReplaceAll(s, `\`, `\\`)
			return strings.ReplaceAll(s, `"`, `\"`)
		}
		script := fmt.Sprintf(`POSIX path of (choose folder with prompt "%s")`, esc(prompt))
		if startDir != "" {
			script = fmt.Sprintf(`POSIX path of (choose folder with prompt "%s" default location (POSIX file "%s"))`, esc(prompt), esc(startDir))
		}
		out, err := exec.Command("osascript", "-e", script).CombinedOutput()
		if err != nil {
			if bytes.Contains(out, []byte("-128")) || strings.Contains(strings.ToLower(string(out)), "canceled") {
				return "", true, nil
			}
			return "", false, fmt.Errorf("无法打开目录选择框: %w", err)
		}
		picked := strings.TrimSpace(string(out))
		if picked == "" {
			return "", true, nil
		}
		return filepath.Clean(picked), false, nil
	}

	if zenityBin, err := LookPathFn("zenity"); err == nil && zenityBin != "" {
		args := []string{"--file-selection", "--directory", "--title=" + prompt}
		if startDir != "" {
			args = append(args, "--filename="+strings.TrimRight(startDir, "/")+"/")
		}
		var stdout bytes.Buffer
		cmd := exec.Command(zenityBin, args...)
		cmd.Stdout = &stdout
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && (exitErr.ExitCode() == 1 || exitErr.ExitCode() == 5) {
				return "", true, nil
			}
			return "", false, fmt.Errorf("打开目录选择框失败: %w", err)
		}
		picked := strings.TrimSpace(stdout.String())
		if picked == "" {
			return "", true, nil
		}
		return filepath.Clean(picked), false, nil
	}

	if kdialogBin, err := LookPathFn("kdialog"); err == nil && kdialogBin != "" {
		argDir := startDir
		if argDir == "" {
			argDir = "."
		}
		var stdout bytes.Buffer
		cmd := exec.Command(kdialogBin, "--getexistingdirectory", argDir, "--title", prompt)
		cmd.Stdout = &stdout
		err := cmd.Run()
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return "", true, nil
			}
			return "", false, fmt.Errorf("打开目录选择框失败: %w", err)
		}
		picked := strings.TrimSpace(stdout.String())
		if picked == "" {
			return "", true, nil
		}
		return filepath.Clean(picked), false, nil
	}

	return "", false, errors.New("当前桌面环境未安装图形目录选择器（Windows 原生内置；Linux 需 zenity 或 kdialog），请在设置中直接输入路径")
}
