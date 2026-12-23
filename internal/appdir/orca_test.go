package appdir

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOrcaDirsOn(t *testing.T) {
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	home := filepath.Join(t.TempDir(), "home")
	appData := filepath.Join(home, "AppData", "Roaming")
	xdg := filepath.Join(home, ".xdg")

	win := OrcaDirsOn("windows", home, appData, "")
	wantWin := []string{
		filepath.Join(appData, "orca"),
		filepath.Join(appData, "orca-dev"),
		filepath.Join(home, ".orca"),
	}
	if !slices.Equal(win, wantWin) {
		t.Errorf("windows dirs = %v, want %v", win, wantWin)
	}

	winNoEnv := OrcaDirsOn("windows", home, "", "")
	if !slices.Equal(winNoEnv, wantWin) {
		t.Errorf("windows fallback dirs = %v, want %v", winNoEnv, wantWin)
	}

	lin := OrcaDirsOn("linux", home, "", xdg)
	wantLin := []string{
		filepath.Join(xdg, "orca"),
		filepath.Join(xdg, "Orca"),
		filepath.Join(xdg, "orca-dev"),
		filepath.Join(home, ".orca"),
	}
	if !slices.Equal(lin, wantLin) {
		t.Errorf("linux dirs = %v, want %v", lin, wantLin)
	}

	linNoEnv := OrcaDirsOn("linux", home, "", "")
	wantLinNoEnv := []string{
		filepath.Join(home, ".config", "orca"),
		filepath.Join(home, ".config", "Orca"),
		filepath.Join(home, ".config", "orca-dev"),
		filepath.Join(home, ".orca"),
	}
	if !slices.Equal(linNoEnv, wantLinNoEnv) {
		t.Errorf("linux default dirs = %v, want %v", linNoEnv, wantLinNoEnv)
	}

	mac := OrcaDirsOn("darwin", home, "", "")
	wantMac := []string{
		filepath.Join(home, "Library", "Application Support", "orca"),
		filepath.Join(home, "Library", "Application Support", "Orca"),
		filepath.Join(home, "Library", "Application Support", "orca-dev"),
		filepath.Join(home, ".orca"),
	}
	if !slices.Equal(mac, wantMac) {
		t.Errorf("darwin dirs = %v, want %v", mac, wantMac)
	}
}

func TestOrcaDirsEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom-orca")
	dev := filepath.Join(dir, "dev-orca")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA_PATH", custom)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", dev)

	home := filepath.Join(dir, "home")
	got := OrcaDirsOn("linux", home, "", "")
	if len(got) < 2 || got[0] != custom || got[1] != dev {
		t.Fatalf("env overrides not first: %v", got)
	}

	// Pointing ORCA_USER_DATA_PATH at ~/.orca must deduplicate cleanly.
	dotOrca := filepath.Join(home, ".orca")
	if err := os.MkdirAll(dotOrca, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA_PATH", dotOrca)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	got = OrcaDirsOn("linux", home, "", "")
	seen := 0
	for _, p := range got {
		if p == dotOrca {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("expected ~/.orca once after deduplication, got %d in %v", seen, got)
	}

	// Relative env value must be ignored by appdir.Getenv.
	t.Setenv("ORCA_USER_DATA_PATH", "relative/orca")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	got = OrcaDirsOn("linux", home, "", "")
	if slices.Contains(got, filepath.Clean("relative/orca")) {
		t.Fatalf("relative ORCA_USER_DATA_PATH was accepted: %v", got)
	}
}
