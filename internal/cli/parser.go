package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/f64393403-create/bili-dl-go/internal/config"
	"github.com/f64393403-create/bili-dl-go/internal/paths"
)

// ParsedArgs holds raw parsed command-line flags before merging with config.toml.
// Pointer fields are nil when the corresponding flag was not passed on the CLI.
type ParsedArgs struct {
	Mode        *string
	Insecure    *bool
	Jobs        *int
	NoColor     bool
	UpdateDeps  bool
	GUI         bool
	Proxy       *string
	CookieDir   string
	OutputDir   string
	AudioDir    string
	Config      string
	BatchFile   string
	URL         string
	ShowHelp    bool
	ShowVersion bool
}

const helpEpilog = `examples:
  bili-dl https://www.bilibili.com/video/BV...     # video + audio (default)
  bili-dl -a https://www.bilibili.com/video/BV...  # audio only (M4A)
  bili-dl -j 2 --batch-file urls.txt               # parallel batch download
  bili-dl                                          # interactive REPL

report issues: https://github.com/f64393403-create/bili-dl-go/issues`

// FormatHelp returns the full --help message matching clig.dev guidelines.
func FormatHelp() string {
	return fmt.Sprintf(`usage: bili-dl [-h] [--all | -v | -a] [-V] [-k] [-j N] [--no-color] [--gui]
               [--update-deps] [--proxy URL] [--cookie-dir DIR]
               [--output-dir DIR] [--audio-dir DIR] [--config FILE]
               [--batch-file FILE] [url]

Cross-platform Bilibili downloader (native Go engine + auto-managed ffmpeg).

positional arguments:
  url                Bilibili video URL

options:
  -h, --help         show this help message and exit
  --all              download video + audio (default)
  -v, --video        download video only
  -a, --audio        download audio only (M4A)
  -V, --version      show version and exit
  -k, --insecure     skip TLS certificate verification (special environments only)
  -j, --jobs N       parallel batch download workers, 1-%d (default: %d)
  --no-color         disable colored output (also disabled by NO_COLOR env var or non-TTY)
  --gui              launch desktop Web UI window
  --update-deps      download or update managed static ffmpeg binary
  --proxy URL        proxy URL for downloads (env: HTTP_PROXY, HTTPS_PROXY)
  --cookie-dir DIR   override cookie directory (default: %s)
  --output-dir DIR   override video output directory
  --audio-dir DIR    override audio output directory
  --config FILE      override config file path (default: %s)
  --batch-file FILE  download URLs listed in a text file (one URL per line, # comments)

%s
`, config.MaxJobs, config.DefaultJobs, paths.ConfigDir(), paths.ConfigFilePath(), helpEpilog)
}

// ParseArgs parses argv using GNU/argparse rules (flags allowed before or after
// positional URL, mutual exclusion enforced between --all, -v/--video, -a/--audio).
func ParseArgs(argv []string) (ParsedArgs, error) {
	var out ParsedArgs
	var modeFlagSeen string
	var positionals []string

	setMode := func(flagName, modeVal string) error {
		if modeFlagSeen != "" && modeFlagSeen != flagName {
			return fmt.Errorf("argument %s: not allowed with argument %s", flagName, modeFlagSeen)
		}
		modeFlagSeen = flagName
		v := modeVal
		out.Mode = &v
		return nil
	}

	nextVal := func(i *int, flagName string) (string, error) {
		if *i+1 >= len(argv) {
			return "", fmt.Errorf("argument %s: expected one argument", flagName)
		}
		*i++
		return argv[*i], nil
	}

	endOfOpts := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if endOfOpts || arg == "-" || !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			endOfOpts = true
			continue
		}

		// Long options (--foo or --foo=bar)
		if strings.HasPrefix(arg, "--") {
			name := arg
			hasInline := false
			inlineVal := ""
			if eq := strings.IndexByte(arg, '='); eq != -1 {
				name = arg[:eq]
				inlineVal = arg[eq+1:]
				hasInline = true
			}
			getVal := func() (string, error) {
				if hasInline {
					return inlineVal, nil
				}
				return nextVal(&i, name)
			}
			noVal := func() error {
				if hasInline {
					return fmt.Errorf("argument %s: ignored explicit argument %q", name, inlineVal)
				}
				return nil
			}

			switch name {
			case "--help":
				if err := noVal(); err != nil {
					return out, err
				}
				out.ShowHelp = true
				return out, nil
			case "--version":
				if err := noVal(); err != nil {
					return out, err
				}
				out.ShowVersion = true
				return out, nil
			case "--all":
				if err := noVal(); err != nil {
					return out, err
				}
				if err := setMode("--all", "all"); err != nil {
					return out, err
				}
			case "--video":
				if err := noVal(); err != nil {
					return out, err
				}
				if err := setMode("-v/--video", "v"); err != nil {
					return out, err
				}
			case "--audio":
				if err := noVal(); err != nil {
					return out, err
				}
				if err := setMode("-a/--audio", "a"); err != nil {
					return out, err
				}
			case "--insecure":
				if err := noVal(); err != nil {
					return out, err
				}
				t := true
				out.Insecure = &t
			case "--no-color":
				if err := noVal(); err != nil {
					return out, err
				}
				out.NoColor = true
			case "--update-deps":
				if err := noVal(); err != nil {
					return out, err
				}
				out.UpdateDeps = true
			case "--gui":
				if err := noVal(); err != nil {
					return out, err
				}
				out.GUI = true
			case "--jobs":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				n, err := strconv.Atoi(strings.TrimSpace(v))
				if err != nil || n < 1 {
					return out, fmt.Errorf("argument --jobs: invalid positive integer %q", v)
				}
				clamped := config.ClampJobs(n)
				out.Jobs = &clamped
			case "--proxy":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.Proxy = &v
			case "--cookie-dir":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.CookieDir = paths.ExpandUser(v)
			case "--output-dir":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.OutputDir = paths.ExpandUser(v)
			case "--audio-dir":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.AudioDir = paths.ExpandUser(v)
			case "--config":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.Config = paths.ExpandUser(v)
			case "--batch-file":
				v, err := getVal()
				if err != nil {
					return out, err
				}
				out.BatchFile = paths.ExpandUser(v)
			default:
				return out, fmt.Errorf("unrecognized arguments: %s", arg)
			}
			continue
		}

		// Short options (-v, -a, -k, -V, -h, including clustered flags like -ka)
		shorts := arg[1:]
		for j := 0; j < len(shorts); j++ {
			switch shorts[j] {
			case 'h':
				out.ShowHelp = true
				return out, nil
			case 'V':
				out.ShowVersion = true
				return out, nil
			case 'v':
				if err := setMode("-v/--video", "v"); err != nil {
					return out, err
				}
			case 'a':
				if err := setMode("-a/--audio", "a"); err != nil {
					return out, err
				}
			case 'k':
				t := true
				out.Insecure = &t
			case 'j':
				var valStr string
				if j+1 < len(shorts) {
					valStr = shorts[j+1:]
					j = len(shorts)
				} else {
					var err error
					valStr, err = nextVal(&i, "-j/--jobs")
					if err != nil {
						return out, err
					}
				}
				n, err := strconv.Atoi(strings.TrimSpace(valStr))
				if err != nil || n < 1 {
					return out, fmt.Errorf("argument -j/--jobs: invalid positive integer %q", valStr)
				}
				clamped := config.ClampJobs(n)
				out.Jobs = &clamped
			default:
				return out, fmt.Errorf("unrecognized arguments: -%c", shorts[j])
			}
		}
	}

	if len(positionals) > 1 {
		return out, fmt.Errorf("unrecognized arguments: %s", strings.Join(positionals[1:], " "))
	}
	if len(positionals) == 1 {
		out.URL = positionals[0]
	}
	return out, nil
}
