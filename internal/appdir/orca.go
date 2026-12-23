package appdir

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// OrcaDirs are Orca's (orca.dev, github.com/stablyai/orca) userData and
// headless daemon (orcad) folders for home, in search order and deduplicated.
//
// Orca's package.json names the app "orca" while its installer productName is
// "Orca", development runs use "orca-dev" (or $ORCA_DEV_USER_DATA_PATH), and
// headless orcad stores its data in ~/.orca. Starting with Orca 1.4.297, each
// Antigravity CLI (agy) ACP session runs with --app-data-dir pointed at
// <userData>/agy-sessions/<slot> (or ~/.orca/agy-sessions/<slot> under orcad).
// Both "orca" and "Orca" are included so case-sensitive Linux/macOS filesystems
// find either spelling while case-insensitive filesystems collapse them to one
// entry.
func OrcaDirs(home string) []string {
	return OrcaDirsOn(runtime.GOOS, home, Getenv("APPDATA"), Getenv("XDG_CONFIG_HOME"))
}

// OrcaDirsOn is OrcaDirs for goos with explicit APPDATA and XDG_CONFIG_HOME
// values, so tests can check every platform's default folders.
func OrcaDirsOn(goos, home, appData, xdgConfig string) []string {
	var raw []string
	for _, env := range []string{"ORCA_USER_DATA_PATH", "ORCA_DEV_USER_DATA_PATH"} {
		if d := strings.TrimSpace(Getenv(env)); d != "" {
			raw = append(raw, d)
		}
	}
	var base string
	switch goos {
	case "darwin":
		if home != "" {
			base = filepath.Join(home, "Library", "Application Support")
		}
	case "windows":
		base = strings.TrimSpace(appData)
		if base == "" && home != "" {
			base = filepath.Join(home, "AppData", "Roaming")
		}
	default:
		base = strings.TrimSpace(xdgConfig)
		if base == "" && home != "" {
			base = filepath.Join(home, ".config")
		}
	}
	if base != "" {
		raw = append(raw,
			filepath.Join(base, "orca"),
			filepath.Join(base, "Orca"),
			filepath.Join(base, "orca-dev"),
		)
	}
	if home != "" {
		raw = append(raw, filepath.Join(home, ".orca"))
	}
	var out []string
	var infos []os.FileInfo
	for _, p := range raw {
		p = filepath.Clean(p)
		if p == "" || p == "." {
			continue
		}
		dup := false
		for _, prev := range out {
			if goos == "windows" {
				if strings.EqualFold(prev, p) {
					dup = true
					break
				}
			} else if prev == p {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if fi, err := os.Stat(p); err == nil {
			same := false
			for _, prev := range infos {
				if os.SameFile(prev, fi) {
					same = true
					break
				}
			}
			if same {
				continue
			}
			infos = append(infos, fi)
		}
		out = append(out, p)
	}
	return out
}
