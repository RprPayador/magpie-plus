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
	t.Setenv("ORCA_USER_DATA", "")

	home := filepath.Join(t.TempDir(), "home")
	appData := filepath.Join(home, "AppData", "Roaming")
	xdg := filepath.Join(home, ".xdg")

	win := OrcaDirsOn("windows", home, appData, "")
	wantWin := []string{
		filepath.Join(appData, "orca"),
		filepath.Join(appData, "orca-dev"),
		filepath.Join(home, ".orca"),
		filepath.Join(home, ".orca-dev"),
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
		filepath.Join(home, ".orca-dev"),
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
		filepath.Join(home, ".orca-dev"),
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
		filepath.Join(home, ".orca-dev"),
	}
	if !slices.Equal(mac, wantMac) {
		t.Errorf("darwin dirs = %v, want %v", mac, wantMac)
	}
}

func TestOrcaDirsEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom-orca")
	dev := filepath.Join(dir, "dev-orca")
	userData := filepath.Join(dir, "userdata-orca")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA_PATH", custom)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", dev)
	t.Setenv("ORCA_USER_DATA", userData)

	home := filepath.Join(dir, "home")
	got := OrcaDirsOn("linux", home, "", "")
	if len(got) < 3 || got[0] != custom || got[1] != dev || got[2] != userData {
		t.Fatalf("env overrides not first: %v", got)
	}

	// Pointing ORCA_USER_DATA_PATH and ORCA_USER_DATA at ~/.orca must deduplicate cleanly.
	dotOrca := filepath.Join(home, ".orca")
	if err := os.MkdirAll(dotOrca, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_USER_DATA_PATH", dotOrca)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("ORCA_USER_DATA", dotOrca)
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

	// Relative env values must be ignored.
	t.Setenv("ORCA_USER_DATA_PATH", "relative/orca")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("ORCA_USER_DATA", "relative/orca-user-data")
	got = OrcaDirsOn("linux", home, "", "")
	if slices.Contains(got, filepath.Clean("relative/orca")) {
		t.Fatalf("relative ORCA_USER_DATA_PATH was accepted: %v", got)
	}
	if slices.Contains(got, filepath.Clean("relative/orca-user-data")) {
		t.Fatalf("relative ORCA_USER_DATA was accepted: %v", got)
	}
}

func TestOrcaDirsStrictFiltersSymlinks(t *testing.T) {
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("ORCA_USER_DATA", "")

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	realTarget := filepath.Join(dir, "real-target")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	dotOrcaLink := filepath.Join(home, ".orca")
	if err := dirLink(realTarget, dotOrcaLink); err != nil {
		t.Skipf("symlink/junction unavailable: %v", err)
	}
	dotOrcaDev := filepath.Join(home, ".orca-dev")
	if err := os.MkdirAll(dotOrcaDev, 0o755); err != nil {
		t.Fatal(err)
	}

	// Default mode keeps symlink/junction directories for normal session browsing.
	normal := OrcaDirsOn("linux", home, "", "")
	if !slices.Contains(normal, dotOrcaLink) {
		t.Fatalf("default OrcaDirsOn dropped symlinked dir %s: %v", dotOrcaLink, normal)
	}

	// Strict mode filters out symlink/junction directories while retaining real directories.
	strict := OrcaDirsOnStrict("linux", home, "", "")
	if slices.Contains(strict, dotOrcaLink) {
		t.Fatalf("OrcaDirsOnStrict kept symlinked dir %s: %v", dotOrcaLink, strict)
	}
	if !slices.Contains(strict, dotOrcaDev) {
		t.Fatalf("OrcaDirsOnStrict dropped regular dir %s: %v", dotOrcaDev, strict)
	}
}
