package paths_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

func withMockPlatform(t *testing.T, goos, home string) {
	t.Helper()
	origGOOS := paths.GOOS
	origHome := paths.HomeDir
	origMkdir := paths.MkdirFn
	paths.GOOS = goos
	paths.HomeDir = func() string { return home }
	t.Cleanup(func() {
		paths.GOOS = origGOOS
		paths.HomeDir = origHome
		paths.MkdirFn = origMkdir
	})
}

func TestConfigDirWindows(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "windows", tmp)
	t.Setenv("APPDATA", tmp)
	if got, want := paths.ConfigDir(), filepath.Join(tmp, "bili-dl"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestConfigDirWindowsFallbackHome(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "windows", tmp)
	t.Setenv("APPDATA", "")
	if got, want := paths.ConfigDir(), filepath.Join(tmp, "bili-dl"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestConfigDirMacOS(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "darwin", tmp)
	want := filepath.Join(tmp, "Library", "Application Support", "bili-dl")
	if got := paths.ConfigDir(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestConfigDirLinuxXDG(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	xdg := filepath.Join(tmp, "xdg")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if got, want := paths.ConfigDir(), filepath.Join(xdg, "bili-dl"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestConfigDirLinuxFallback(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	t.Setenv("XDG_CONFIG_HOME", "")
	want := filepath.Join(tmp, ".config", "bili-dl")
	if got := paths.ConfigDir(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestVideoDirPerPlatform(t *testing.T) {
	tmp := t.TempDir()
	cases := []struct {
		plat string
		want string
	}{
		{"windows", filepath.Join(tmp, "Videos", "bilibili_videos")},
		{"darwin", filepath.Join(tmp, "Movies", "bilibili_videos")},
	}
	for _, tc := range cases {
		withMockPlatform(t, tc.plat, tmp)
		if got := paths.DefaultVideoDir(); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.plat, got, tc.want)
		}
	}
}

func TestLinuxVideoDirXDGDownload(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	dl := filepath.Join(tmp, "downloads")
	t.Setenv("XDG_DOWNLOAD_DIR", dl)
	if got, want := paths.DefaultVideoDir(), filepath.Join(dl, "bilibili_videos"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLinuxVideoDirFallback(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	t.Setenv("XDG_DOWNLOAD_DIR", "")
	if got, want := paths.DefaultVideoDir(), filepath.Join(tmp, "Downloads", "bilibili_videos"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLinuxAudioDirXDGDownload(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	dl := filepath.Join(tmp, "downloads")
	t.Setenv("XDG_DOWNLOAD_DIR", dl)
	if got, want := paths.DefaultAudioDir(), filepath.Join(dl, "bilibili_audio"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestLinuxAudioDirFallback(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "linux", tmp)
	t.Setenv("XDG_DOWNLOAD_DIR", "")
	if got, want := paths.DefaultAudioDir(), filepath.Join(tmp, "Downloads", "bilibili_audio"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestAudioDirWin32AndMacOS(t *testing.T) {
	tmp := t.TempDir()
	want := filepath.Join(tmp, "Music", "bilibili_audio")
	for _, plat := range []string{"windows", "darwin"} {
		withMockPlatform(t, plat, tmp)
		if got := paths.DefaultAudioDir(); got != want {
			t.Fatalf("%s: got %q, want %q", plat, got, want)
		}
	}
}

func TestEnsureDirAndError(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "a", "b")
	got, err := paths.EnsureDir(target)
	if err != nil || got != target {
		t.Fatalf("EnsureDir failed: %q, %v", got, err)
	}
	fi, statErr := os.Stat(target)
	if statErr != nil || !fi.IsDir() {
		t.Fatalf("expected dir created, statErr=%v", statErr)
	}

	withMockPlatform(t, "linux", tmp)
	paths.MkdirFn = func(string, os.FileMode) error { return errors.New("denied") }
	if _, err := paths.EnsureDir(target); err == nil {
		t.Fatalf("expected error from failing MkdirFn")
	}
}

func TestConfigFilePathAndExpandUser(t *testing.T) {
	tmp := t.TempDir()
	withMockPlatform(t, "windows", tmp)
	t.Setenv("APPDATA", tmp)
	want := filepath.Join(tmp, "bili-dl", "config.toml")
	if got := paths.ConfigFilePath(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if got := paths.ExpandUser("~"); got != tmp {
		t.Fatalf("ExpandUser(~) = %q, want %q", got, tmp)
	}
	if got := paths.ExpandUser("~/Videos"); got != filepath.Join(tmp, "Videos") {
		t.Fatalf("ExpandUser(~/Videos) = %q", got)
	}
	if got := paths.ExpandUser("/abs/path"); got != "/abs/path" {
		t.Fatalf("ExpandUser(/abs/path) = %q", got)
	}
}

func TestDefaultHomeDirReturnsNonEmpty(t *testing.T) {
	if got := paths.HomeDir(); got == "" {
		t.Fatal("expected default HomeDir() to return non-empty path")
	}
}

func TestBinDirPerPlatform(t *testing.T) {
	tmp := t.TempDir()

	// Windows with LOCALAPPDATA
	withMockPlatform(t, "windows", tmp)
	localApp := filepath.Join(tmp, "LocalAppData")
	t.Setenv("LOCALAPPDATA", localApp)
	if got, want := paths.BinDir(), filepath.Join(localApp, "bili-dl", "bin"); got != want {
		t.Fatalf("windows LOCALAPPDATA: got %q, want %q", got, want)
	}

	// Windows fallback to ConfigDir/bin when LOCALAPPDATA is empty
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("APPDATA", filepath.Join(tmp, "Roaming"))
	if got, want := paths.BinDir(), filepath.Join(tmp, "Roaming", "bili-dl", "bin"); got != want {
		t.Fatalf("windows fallback: got %q, want %q", got, want)
	}

	// macOS
	withMockPlatform(t, "darwin", tmp)
	if got, want := paths.BinDir(), filepath.Join(tmp, "Library", "Application Support", "bili-dl", "bin"); got != want {
		t.Fatalf("darwin: got %q, want %q", got, want)
	}

	// Linux XDG_DATA_HOME
	withMockPlatform(t, "linux", tmp)
	xdgData := filepath.Join(tmp, "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)
	if got, want := paths.BinDir(), filepath.Join(xdgData, "bili-dl", "bin"); got != want {
		t.Fatalf("linux XDG_DATA_HOME: got %q, want %q", got, want)
	}

	// Linux fallback ~/.local/share/bili-dl/bin
	t.Setenv("XDG_DATA_HOME", "")
	if got, want := paths.BinDir(), filepath.Join(tmp, ".local", "share", "bili-dl", "bin"); got != want {
		t.Fatalf("linux fallback: got %q, want %q", got, want)
	}
}
