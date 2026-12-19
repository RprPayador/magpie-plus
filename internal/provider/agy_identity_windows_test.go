package provider

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/proc"
)

func TestFamilyWindowsProcesses(t *testing.T) {
	if os.Getenv("MAGPIE_TEST_FAMILY_PROCESS") == "1" {
		_, _ = os.Stdin.Read(make([]byte, 1))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.exe")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probe, data, 0700); err != nil {
		t.Fatal(err)
	}
	for _, example := range []struct {
		name         string
		flag         string
		desktop, cli bool
	}{
		{`Antigravity\Antigravity.exe`, "", true, false},
		{`Antigravity\Antigravity.exe`, "--type=renderer", false, false},
		{`Antigravity IDE\Antigravity IDE.exe`, "", false, false},
		{`cli\agy.exe`, "acp", false, true},
		{`cli\agy.exe`, "--bg-updater", false, false},
	} {
		t.Run(example.name+example.flag, func(t *testing.T) {
			path := filepath.Join(dir, example.name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(probe, path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				deadline := time.Now().Add(3 * time.Second)
				for {
					err := os.Remove(path)
					if err == nil || os.IsNotExist(err) {
						return
					}
					if time.Now().After(deadline) {
						t.Error(err)
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := proc.CommandContext(ctx, path, "-test.run=^TestFamilyWindowsProcesses$", "--", example.flag)
			cmd.Env = append(os.Environ(), "MAGPIE_TEST_FAMILY_PROCESS=1")
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			check := func(desktop, cli, want bool) {
				t.Helper()
				ids, err := AgyProcessIDs(ctx, desktop, cli)
				if err != nil || slices.Contains(ids, cmd.Process.Pid) != want {
					t.Errorf("process detection desktop=%v cli=%v want=%v err=%v", desktop, cli, want, err)
				}
			}
			check(true, false, example.desktop)
			check(false, true, example.cli)
			check(false, false, false)
			input.Close()
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			check(true, true, false)
		})
	}
}
