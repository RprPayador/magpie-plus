package settings

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/lastgood"
)

func remoteDeviceTestHome(t *testing.T) {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("USERPROFILE", h)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(h, ".config"))
	lastgood.Reset()
	t.Cleanup(lastgood.Reset)
}

func TestRemoteDeviceNamesPersistenceAndNormalization(t *testing.T) {
	remoteDeviceTestHome(t)

	if got := RemoteDeviceNamesNow(); len(got) != 0 {
		t.Fatalf("initial RemoteDeviceNamesNow = %v, want empty", got)
	}

	longName := strings.Repeat("名", 70)
	if err := Save(Settings{
		RemoteDeviceNames: map[string]string{
			" via:localhost ": "  Tablet-A-Orca  ",
			"label:Tablet-A":  "Tablet-A   Operit",
			"empty-val":       "   ",
			"   ":             "ignored",
			"bad\nkey":        "ignored",
			"long":            longName,
		},
	}); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"via:localhost":  "Tablet-A-Orca",
		"label:Tablet-A": "Tablet-A Operit",
		"long":           strings.Repeat("名", 64),
	}
	if got := Load().RemoteDeviceNames; !reflect.DeepEqual(got, want) {
		t.Fatalf("Load().RemoteDeviceNames = %v, want %v", got, want)
	}
	now := RemoteDeviceNamesNow()
	if !reflect.DeepEqual(now, want) {
		t.Fatalf("RemoteDeviceNamesNow = %v, want %v", now, want)
	}
	// Mutating the returned map must not affect cached reads.
	now["via:localhost"] = "mutated"
	if got := RemoteDeviceNamesNow()["via:localhost"]; got != "Tablet-A-Orca" {
		t.Fatalf("RemoteDeviceNamesNow shared backing map: got %q", got)
	}

	// Clearing all names omits the map on disk.
	if err := Save(Settings{}); err != nil {
		t.Fatal(err)
	}
	if got := Load().RemoteDeviceNames; got != nil {
		t.Fatalf("cleared Load().RemoteDeviceNames = %v, want nil", got)
	}
	raw, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("remoteDeviceNames")) {
		t.Fatalf("empty remoteDeviceNames should be omitted from settings.json: %s", raw)
	}
}

func TestSetRemoteDeviceNameValidationClearAndCorruptFile(t *testing.T) {
	remoteDeviceTestHome(t)

	for _, badKey := range []string{"", "   ", "via:\nlocalhost", strings.Repeat("k", 129)} {
		if _, _, _, err := SetRemoteDeviceName(badKey, "Tablet-A-Orca"); err == nil {
			t.Errorf("SetRemoteDeviceName(%q) succeeded, want error", badKey)
		}
	}

	k, n, aliases, err := SetRemoteDeviceName(" via:localhost ", "  Tablet-A-Orca ")
	if err != nil {
		t.Fatal(err)
	}
	if k != "via:localhost" || n != "Tablet-A-Orca" || aliases["via:localhost"] != "Tablet-A-Orca" {
		t.Fatalf("set result = (%q, %q, %v)", k, n, aliases)
	}

	_, _, aliases, err = SetRemoteDeviceName("computer:f535fcf4", "Tablet-A-Operit")
	if err != nil {
		t.Fatal(err)
	}
	_, _, aliases, err = SetRemoteDeviceName("label:Tablet-A", "Tablet-A-Operit")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 3 {
		t.Fatalf("aliases = %v, want 3 entries", aliases)
	}

	// Clearing removes primary key plus any alternate clearKeys.
	k, n, aliases, err = SetRemoteDeviceName("computer:f535fcf4", "   ", "label:Tablet-A")
	if err != nil {
		t.Fatal(err)
	}
	if k != "computer:f535fcf4" || n != "" {
		t.Fatalf("clear result = (%q, %q)", k, n)
	}
	wantRemaining := map[string]string{"via:localhost": "Tablet-A-Orca"}
	if !reflect.DeepEqual(aliases, wantRemaining) {
		t.Fatalf("aliases after clear = %v, want %v", aliases, wantRemaining)
	}
	if got := RemoteDeviceNamesNow(); !reflect.DeepEqual(got, wantRemaining) {
		t.Fatalf("persisted aliases = %v, want %v", got, wantRemaining)
	}

	// Corrupt settings.json must not be overwritten.
	corrupt := []byte(`{"theme":"dark","remoteDeviceNames":`)
	if err := os.WriteFile(Path(), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := SetRemoteDeviceName("via:localhost", "Other"); err == nil {
		t.Fatal("SetRemoteDeviceName succeeded on corrupt settings.json")
	}
	after, err := os.ReadFile(Path())
	if err != nil || !bytes.Equal(after, corrupt) {
		t.Fatalf("corrupt settings.json was modified: %q (%v)", after, err)
	}
}

func TestRemoteDeviceNamesKeepOwn(t *testing.T) {
	from := Settings{RemoteDeviceNames: map[string]string{"via:localhost": "Other"}}
	from.KeepOwn(Settings{RemoteDeviceNames: map[string]string{"via:localhost": "Tablet-A-Orca"}})
	if from.RemoteDeviceNames["via:localhost"] != "Tablet-A-Orca" {
		t.Fatalf("KeepOwn lost local RemoteDeviceNames: %v", from.RemoteDeviceNames)
	}
	from = Settings{RemoteDeviceNames: map[string]string{"via:localhost": "Other"}}
	from.KeepOwn(Settings{})
	if len(from.RemoteDeviceNames) != 0 {
		t.Fatalf("KeepOwn adopted another computer's RemoteDeviceNames: %v", from.RemoteDeviceNames)
	}
}
