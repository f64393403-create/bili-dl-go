package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Injectable OS/process hooks for unit testing launcher behavior without opening windows.
var (
	GOOS         = runtime.GOOS
	LookPathFn   = exec.LookPath
	StatFn       = os.Stat
	StartCmdFn   = defaultStartCmd
	OpenWindowFn = DefaultOpenWindow
	OpenDirFn    = DefaultOpenDir
	PickDirFn    = defaultPickDir
)

func defaultStartCmd(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	hideConsoleWindow(cmd)
	return cmd.Start()
}

func findAppBrowser() string {
	switch GOOS {
	case "windows":
		var candidates []string
		for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
			if base := os.Getenv(env); base != "" {
				candidates = append(candidates,
					filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
					filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				)
			}
		}
		for _, c := range candidates {
			if fi, err := StatFn(c); err == nil && !fi.IsDir() {
				return c
			}
		}
		for _, bin := range []string{"msedge", "chrome"} {
			if p, err := LookPathFn(bin); err == nil {
				return p
			}
		}
	case "darwin":
		for _, c := range []string{
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		} {
			if fi, err := StatFn(c); err == nil && !fi.IsDir() {
				return c
			}
		}
	default:
		for _, bin := range []string{"microsoft-edge", "google-chrome", "chromium", "chromium-browser"} {
			if p, err := LookPathFn(bin); err == nil {
				return p
			}
		}
	}
	return ""
}

// DefaultOpenWindow opens targetURL in a standalone Edge/Chrome --app window if
// available, falling back to the OS default browser handler.
func DefaultOpenWindow(targetURL string) error {
	if browser := findAppBrowser(); browser != "" {
		if err := StartCmdFn(browser, "--app="+targetURL, "--window-size=1020,760"); err == nil {
			return nil
		}
	}
	switch GOOS {
	case "windows":
		return StartCmdFn("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		return StartCmdFn("open", targetURL)
	default:
		return StartCmdFn("xdg-open", targetURL)
	}
}

// DefaultOpenDir opens a local directory in Explorer / Finder / the system file manager.
func DefaultOpenDir(dirPath string) error {
	_ = os.MkdirAll(dirPath, 0o755)
	switch GOOS {
	case "windows":
		return StartCmdFn("explorer.exe", dirPath)
	case "darwin":
		return StartCmdFn("open", dirPath)
	default:
		return StartCmdFn("xdg-open", dirPath)
	}
}
