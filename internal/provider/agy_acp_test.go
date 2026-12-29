package provider

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/proc"
)

// orcaAcp is the command line Orca starts agy's ACP server with on
// Windows (#8429), one per chat, kept between messages.
const orcaAcp = `"C:\Users\u\AppData\Local\agy\agy.exe" acp --dangerously-skip-permissions`

// orcaT stands in for Orca's agy ACP servers: ps is what runs, and
// ending one (agyAcpEnd) takes it out, as the real end does.
type orcaT struct {
	mu    sync.Mutex
	ps    []proc.Kin
	ended []int
	stays bool // ending leaves it running
}

func orca(t *testing.T, ps ...proc.Kin) *orcaT {
	t.Helper()
	o := &orcaT{ps: ps}
	oldF, oldE, oldEnd, oldGone := agyFamily, agyEnvOf, agyAcpEnd, agyAcpGone
	agyFamily = func(context.Context) ([]proc.Kin, error) {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.Clone(o.ps), nil
	}
	agyEnvOf = func(context.Context, int, ...string) (map[string]string, error) {
		return nil, proc.ErrNoEnv // Windows tells no environment
	}
	agyAcpEnd = func(pid int) error {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.ended = append(o.ended, pid)
		if !o.stays {
			o.ps = slices.DeleteFunc(o.ps, func(p proc.Kin) bool { return p.PID == pid })
		}
		return nil
	}
	agyAcpGone = 200 * time.Millisecond
	agyAcpEnded.Store(0)
	t.Cleanup(func() {
		agyFamily, agyEnvOf, agyAcpEnd, agyAcpGone = oldF, oldE, oldEnd, oldGone
		agyAcpEnded.Store(0)
	})
	return o
}

func (o *orcaT) endedPIDs() []int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ended)
}

// acpLog writes the log agy's ACP server keeps in the user's folder,
// named as agy 1.5.21 names it, by its pid.
func acpLog(t *testing.T, pid int) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("I1201 16:13:24.000000 %d server_oauth.go:221] applyAuthResult: email=a@x.com\n", pid)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("acp-server-20261201_161324-%d.log", pid)), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// acpTurn writes a step into a conversation of agy's CLI, at when.
func acpTurn(t *testing.T, when time.Time) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wal := filepath.Join(dir, "c1.db-wal")
	if err := os.WriteFile(wal, []byte("step"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(wal, when, when); err != nil {
		t.Fatal(err)
	}
}

func agySpentA(t *testing.T) {
	t.Helper()
	if err := SetAutoSwitch(agyCLIID, true); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(time.Hour)
	agyUsage(t, map[string]SubscriptionQuota{
		"a@x.com": {Windows: []QuotaWindow{agyPoolWindow("Gemini", 100, soon)}},
		"b@x.com": {Windows: []QuotaWindow{agyPoolWindow("Gemini", 0, soon)}},
	})
}

func TestAgyAcpTarget(t *testing.T) {
	const slot = "0123456789abcdef0123456789abcdef"

	t.Run("classic no-dir-arg", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args string
			goos string
			home string
			want string
			ok   bool
		}{
			{
				name: "windows quoted exe",
				args: orcaAcp,
				goos: "windows",
				home: `C:\Users\u`,
				want: `C:\Users\u\.gemini\antigravity-cli`,
				ok:   true,
			},
			{
				name: "windows unquoted exe",
				args: `C:\Users\u\AppData\Local\agy\agy.exe acp`,
				goos: "windows",
				home: `C:\Users\u`,
				want: `C:\Users\u\.gemini\antigravity-cli`,
				ok:   true,
			},
			{
				name: "darwin standard",
				args: "/Users/u/.local/bin/agy acp --dangerously-skip-permissions",
				goos: "darwin",
				home: "/Users/u",
				want: "/Users/u/.gemini/antigravity-cli",
				ok:   true,
			},
			{
				name: "flag before subcommand",
				args: "/Users/u/.local/bin/agy --verbose acp",
				goos: "darwin",
				home: "/Users/u",
				want: "/Users/u/.gemini/antigravity-cli",
				ok:   true,
			},
			{name: "bare agy", args: "/Users/u/.local/bin/agy", goos: "darwin", home: "/Users/u"},
			{name: "agy chat", args: "/Users/u/.local/bin/agy chat", goos: "darwin", home: "/Users/u"},
			{name: "agy print", args: "/Users/u/.local/bin/agy -p hi", goos: "darwin", home: "/Users/u"},
			{name: "bg updater", args: `"C:\Users\u\AppData\Local\agy\agy.exe" --bg-updater`, goos: "windows", home: `C:\Users\u`},
			{name: "shell wrapper", args: "/bin/zsh -c agy acp", goos: "darwin", home: "/Users/u"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := agyAcpTargetOn(tc.args, tc.goos, tc.home, "", "")
				if ok != tc.ok || got != tc.want {
					t.Fatalf("agyAcpTargetOn(%q) = (%q, %v), want (%q, %v)", tc.args, got, ok, tc.want, tc.ok)
				}
			})
		}
	})

	t.Run("orca host slots and fail-closed exclusions", func(t *testing.T) {
		t.Setenv("ORCA_USER_DATA_PATH", "")
		t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
		t.Setenv("ORCA_USER_DATA", "")
		for _, tc := range []struct {
			name      string
			args      string
			goos      string
			home      string
			appData   string
			xdgConfig string
			want      string
			ok        bool
		}{
			{
				name: "darwin quoted Application Support relative path",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/.gemini" --app-data-dir "../Library/Application Support/Orca/agy-sessions/` + slot + `"`,
				goos: "darwin",
				home: "/Users/u",
				want: "/Users/u/Library/Application Support/Orca/agy-sessions/" + slot,
				ok:   true,
			},
			{
				name: "darwin equals with quoted spaces and underscores",
				args: `/Users/u/.local/bin/agy acp -gemini_dir="/Users/u/.gemini" --app_data_dir="../Library/Application Support/orca-dev/agy-sessions/` + slot + `"`,
				goos: "darwin",
				home: "/Users/u",
				want: "/Users/u/Library/Application Support/orca-dev/agy-sessions/" + slot,
				ok:   true,
			},
			{
				name:      "linux xdg config equals form",
				args:      `/home/u/.local/bin/agy acp --gemini-dir=/home/u/.gemini --app-data-dir=../.config/orca/agy-sessions/` + slot,
				goos:      "linux",
				home:      "/home/u",
				xdgConfig: "/home/u/.config",
				want:      "/home/u/.config/orca/agy-sessions/" + slot,
				ok:        true,
			},
			{
				name: "linux orcad dot-orca root",
				args: `/home/u/.local/bin/agy acp -gemini-dir /home/u/.gemini -app-data-dir ../.orca/agy-sessions/` + slot,
				goos: "linux",
				home: "/home/u",
				want: "/home/u/.orca/agy-sessions/" + slot,
				ok:   true,
			},
			{
				name:    "windows appdata roaming relative slot",
				args:    `"C:\Users\u\AppData\Local\agy\agy.exe" acp --gemini-dir "C:\Users\u\.gemini" --app-data-dir "..\AppData\Roaming\Orca\agy-sessions\` + slot + `"`,
				goos:    "windows",
				home:    `C:\Users\u`,
				appData: `C:\Users\u\AppData\Roaming`,
				want:    `C:\Users\u\AppData\Roaming\Orca\agy-sessions\` + slot,
				ok:      true,
			},
			{
				name:    "windows cross-drive fallback sessions/<32-hex>",
				args:    `"C:\Users\u\AppData\Local\agy\agy.exe" acp --gemini-dir "C:\Users\u\.gemini" --app-data-dir "sessions\` + slot + `"`,
				goos:    "windows",
				home:    `C:\Users\u`,
				appData: `D:\OrcaData`,
				want:    `C:\Users\u\.gemini\sessions\` + slot,
				ok:      true,
			},
			{
				name: "t3 code isolated profile rejected",
				args: "/Users/u/.local/bin/agy acp --gemini-dir /Users/u/.t3/userdata/providers/antigravity/p1 --app-data-dir antigravity-acp",
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "windows gemini_dir only rejected",
				args: `"C:\Users\u\AppData\Local\agy\agy.exe" acp --gemini_dir=D:\g`,
				goos: "windows",
				home: `C:\Users\u`,
			},
			{
				name: "orca non-google antigravity-agy-chat rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/Library/Application Support/Orca/antigravity-agy-chat" --app-data-dir antigravity-acp`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "orca non-google antigravity-chat rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/Library/Application Support/Orca/antigravity-chat" --app-data-dir antigravity-acp`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "naming temp home rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir /tmp/orca-chat-naming-123 --app-data-dir antigravity-acp`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "discovery temp home rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir /tmp/orca-agy-discovery-456 --app-data-dir antigravity-acp`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "non-32-hex slot rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/.gemini" --app-data-dir "../Library/Application Support/Orca/agy-sessions/not-a-hex-slot"`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "uppercase hex slot rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/.gemini" --app-data-dir "../Library/Application Support/Orca/agy-sessions/0123456789ABCDEF0123456789ABCDEF"`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "untrusted sibling root rejected",
				args: `/Users/u/.local/bin/agy acp --gemini-dir "/Users/u/.gemini" --app-data-dir "../other/agy-sessions/` + slot + `"`,
				goos: "darwin",
				home: "/Users/u",
			},
			{
				name: "windows sessions fallback rejected on linux",
				args: `/home/u/.local/bin/agy acp --gemini-dir /home/u/.gemini --app-data-dir sessions/` + slot,
				goos: "linux",
				home: "/home/u",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := agyAcpTargetOn(tc.args, tc.goos, tc.home, tc.appData, tc.xdgConfig)
				if ok != tc.ok || got != tc.want {
					t.Fatalf("agyAcpTargetOn(%q) = (%q, %v), want (%q, %v)", tc.args, got, ok, tc.want, tc.ok)
				}
			})
		}
	})

	t.Run("symlinked home resolves cleanly", func(t *testing.T) {
		base := t.TempDir()
		realHome := filepath.Join(base, "real-home")
		linkHome := filepath.Join(base, "link-home")
		if err := os.MkdirAll(filepath.Join(realHome, ".gemini"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realHome, linkHome); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Setenv("HOME", linkHome)
		t.Setenv("USERPROFILE", linkHome)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(linkHome, ".config"))
		t.Setenv("ORCA_USER_DATA_PATH", "")
		t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
		t.Setenv("ORCA_USER_DATA", "")

		relAppData := filepath.Join("..", ".orca", "agy-sessions", slot)
		args := fmt.Sprintf(`/usr/local/bin/agy acp --gemini-dir "%s" --app-data-dir "%s"`, filepath.Join(realHome, ".gemini"), relAppData)
		got, ok := agyAcpTarget(args)
		if !ok {
			t.Fatalf("agyAcpTarget(%q) = (%q, false), want true", args, got)
		}
		want := filepath.Join(realHome, ".orca", "agy-sessions", slot)
		if !agySamePath(runtime.GOOS, got, want) {
			t.Fatalf("agyAcpTarget = %q, want %q", got, want)
		}
	})

	t.Run("non-windows slot roots normalize host backslashes", func(t *testing.T) {
		t.Setenv("ORCA_USER_DATA_PATH", "")
		t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
		t.Setenv("ORCA_USER_DATA", "")

		darwinRoots := agyOrcaSlotRootsOn("darwin", `\Users\u`, "", "")
		wantDarwin := "/Users/u/Library/Application Support/Orca/agy-sessions"
		if !slices.Contains(darwinRoots, wantDarwin) {
			t.Fatalf("darwin slot roots = %v, missing %q", darwinRoots, wantDarwin)
		}
		linuxRoots := agyOrcaSlotRootsOn("linux", `\home\u`, "", `\home\u\.config`)
		wantLinux := "/home/u/.config/orca/agy-sessions"
		if !slices.Contains(linuxRoots, wantLinux) {
			t.Fatalf("linux slot roots = %v, missing %q", linuxRoots, wantLinux)
		}
	})
}

// Orca keeps agy's ACP server running between messages, one per chat,
// and magpie's switch by itself waited for them to quit, for good
// (Yanzhongixuy on X, #8429). Idle, they are ended and the switch made.
func TestAgyAutoSwitchEndsIdleAcp(t *testing.T) {
	w := agyWorld(t, true)
	agySpentA(t)
	o := orca(t, proc.Kin{PID: 4100, PPID: 900, Args: orcaAcp}, proc.Kin{PID: 4200, PPID: 900, Args: orcaAcp})
	acpLog(t, 4100)
	acpLog(t, 4200)
	acpTurn(t, time.Now().Add(-5*time.Minute)) // a turn long finished
	to, waiting, err := SwitchAgyWhenSpent(context.Background())
	if err != nil || waiting || to != "b@x.com" || agyFirst(t) != "b@x.com" || len(w.kr.writes) == 0 {
		t.Fatalf("SwitchAgyWhenSpent with Orca's idle agy = %q, %v, %v; first %q, %d writes", to, waiting, err, agyFirst(t), len(w.kr.writes))
	}
	if got := o.endedPIDs(); !slices.Equal(got, []int{4100, 4200}) {
		t.Fatalf("ended %v, want Orca's two", got)
	}
	if got := AgyWaiting(); got != nil {
		t.Fatalf("AgyWaiting after the switch = %+v", got)
	}
}

// What is never ended for it: an ACP server in a turn, or written to
// within agyQuietBeforeQuit; one whose log isn't in the user's folder
// (its conversations aren't the ones looked at); one beside agy in a
// terminal, the app or the plugin's agy; one on a folder of its own.
func TestAgyAutoSwitchLeavesBusyAcp(t *testing.T) {
	for _, c := range []struct {
		name  string
		ps    []proc.Kin
		logs  []int
		turn  time.Duration // ago; 0 for none
		stays bool
	}{
		{name: "in a turn", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}}, logs: []int{4100}, turn: time.Second},
		{name: "thinking between steps", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}}, logs: []int{4100}, turn: 90 * time.Second},
		{name: "no log", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}, {PID: 4200, PPID: 900, Args: orcaAcp}}, logs: []int{4100}},
		{name: "agy in a terminal", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}, {PID: 20, PPID: 1, Args: `"C:\Users\u\AppData\Local\agy\agy.exe"`}}, logs: []int{4100, 20}},
		{name: "the app", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}, {PID: 10, PPID: 1, Args: `"C:\Users\u\AppData\Local\Programs\antigravity\Antigravity.exe"`}}, logs: []int{4100}},
		{name: "a folder of its own", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp + ` --gemini-dir C:\t3\p1`}}, logs: []int{4100}},
		{name: "doesn't end", ps: []proc.Kin{{PID: 4100, PPID: 900, Args: orcaAcp}}, logs: []int{4100}, stays: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := agyWorld(t, true)
			agySpentA(t)
			o := orca(t, c.ps...)
			o.stays = c.stays
			for _, pid := range c.logs {
				acpLog(t, pid)
			}
			if c.turn > 0 {
				acpTurn(t, time.Now().Add(-c.turn))
			}
			to, waiting, err := SwitchAgyWhenSpent(context.Background())
			if err != nil || !waiting || to != "" || len(w.kr.writes) != 0 {
				t.Fatalf("SwitchAgyWhenSpent = %q, %v, %v; %d writes", to, waiting, err, len(w.kr.writes))
			}
			if got := o.endedPIDs(); len(got) > 0 && !c.stays {
				t.Fatalf("ended %v", got)
			}
			if got := AgyWaiting(); got == nil || got.To != "b@x.com" {
				t.Fatalf("AgyWaiting = %+v", got)
			}
		})
	}
}

// The gateway's loop, waiting on Orca's agy, makes the switch at its next
// look once it is idle rather than at the next full look, and not again
// within loginSwitchEvery of one it ended: an editor that starts it again
// at once doesn't have agy's usage read every agyWaitEvery.
func TestAgyAcpOnlyHolds(t *testing.T) {
	agyWorld(t, true)
	orca(t)
	acpLog(t, 4100)
	idle := AgyRunning{PIDs: []int{4100}, Acp: []int{4100}}
	if !agyAcpOnlyHolds(idle) {
		t.Fatal("Orca's idle agy holds the switch back to the full look")
	}
	if r := (AgyRunning{App: true, PIDs: []int{4100}, Acp: []int{4100}}); agyAcpOnlyHolds(r) {
		t.Fatal("the app beside it is quit for magpie's own switch")
	}
	agyAcpEnded.Store(time.Now().UnixNano())
	if agyAcpOnlyHolds(idle) {
		t.Fatal("tried again within loginSwitchEvery of an end")
	}
}

// The user's pick ends Orca's idle agy and is made as asked; one in a
// turn is held, and made by the next look once the turn is over.
func TestAgyPickEndsIdleAcp(t *testing.T) {
	t.Run("idle", func(t *testing.T) {
		w := agyWorld(t, true)
		o := orca(t, proc.Kin{PID: 4100, PPID: 900, Args: orcaAcp})
		acpLog(t, 4100)
		pick, err := SwitchLoginHow(agyCLIID, "b@x.com")
		if err != nil || pick != nil || agyFirst(t) != "b@x.com" || len(w.kr.writes) == 0 {
			t.Fatalf("SwitchLoginHow with Orca's idle agy = %+v, %v; first %q", pick, err, agyFirst(t))
		}
		if got := o.endedPIDs(); !slices.Equal(got, []int{4100}) {
			t.Fatalf("ended %v", got)
		}
		if agyPickWaiting() {
			t.Fatal("a pick made is still held")
		}
	})
	t.Run("in a turn", func(t *testing.T) {
		w := agyWorld(t, true)
		o := orca(t, proc.Kin{PID: 4100, PPID: 900, Args: orcaAcp})
		acpLog(t, 4100)
		acpTurn(t, time.Now())
		pick, err := SwitchLoginHow(agyCLIID, "b@x.com")
		if err != nil || pick == nil || !pick.Waiting {
			t.Fatalf("SwitchLoginHow with Orca's agy in a turn = %+v, %v", pick, err)
		}
		retryAgyPick(context.Background())
		if len(w.kr.writes) != 0 || len(o.endedPIDs()) != 0 {
			t.Fatalf("switched in the turn: %d writes, ended %v", len(w.kr.writes), o.endedPIDs())
		}
		acpTurn(t, time.Now().Add(-5*time.Minute))
		retryAgyPick(context.Background())
		if agyFirst(t) != "b@x.com" || agyPickWaiting() || !slices.Equal(o.endedPIDs(), []int{4100}) {
			t.Fatalf("once the turn finished: first %q, held %v, ended %v", agyFirst(t), agyPickWaiting(), o.endedPIDs())
		}
	})
}

// The command line says what to quit, and ends nothing.
func TestAgySwitchLoginLeavesAcp(t *testing.T) {
	agyWorld(t, true)
	o := orca(t, proc.Kin{PID: 4100, PPID: 900, Args: orcaAcp})
	acpLog(t, 4100)
	if err := SwitchLogin(agyCLIID, "b@x.com"); err == nil || agyFirst(t) == "b@x.com" {
		t.Fatalf("SwitchLogin with Orca's agy = %v, first %q", err, agyFirst(t))
	}
	if got := o.endedPIDs(); len(got) != 0 {
		t.Fatalf("ended %v", got)
	}
}

func TestAgyOrcaSlotPIDBoundIdleAndAutoSwitch(t *testing.T) {
	w := agyWorld(t, true)
	agySpentA(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	orcaData := filepath.Join(home, ".orca")
	t.Setenv("ORCA_USER_DATA_PATH", orcaData)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("ORCA_USER_DATA", "")

	const slot1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const slot2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	slotDir1 := filepath.Join(orcaData, "agy-sessions", slot1)
	slotDir2 := filepath.Join(orcaData, "agy-sessions", slot2)
	if err := os.MkdirAll(filepath.Join(slotDir1, "log"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(slotDir2, "log"), 0o700); err != nil {
		t.Fatal(err)
	}

	args1 := fmt.Sprintf(`/usr/local/bin/agy acp --gemini-dir "%s" --app-data-dir "%s"`,
		filepath.Join(home, ".gemini"), filepath.Join("..", ".orca", "agy-sessions", slot1))
	o := orca(t, proc.Kin{PID: 5100, PPID: 900, Args: args1})

	// Put PID 5100's log in slot2 (WRONG slot): agyAcpIdle must reject it.
	wrongLog := filepath.Join(slotDir2, "log", "acp-server-20261201_161324-5100.log")
	if err := os.WriteFile(wrongLog, []byte("I1201 16:13:24.000000 5100 server_oauth.go:221] applyAuthResult: email=a@x.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := agyRunningNow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Acp, []int{5100}) || r.AcpDirs[5100] != slotDir1 {
		t.Fatalf("agyRunningNow = Acp:%v AcpDirs:%v, want [5100] -> %q", r.Acp, r.AcpDirs, slotDir1)
	}
	if agyAcpIdle(r) {
		t.Fatal("agyAcpIdle returned true when PID log was only in another slot")
	}

	// Put PID 5100's log in its bound slot1, plus an active WAL in slot1: must stay busy.
	boundLog := filepath.Join(slotDir1, "log", "acp-server-20261201_161324-5100.log")
	if err := os.WriteFile(boundLog, []byte("I1201 16:13:24.000000 5100 server_oauth.go:221] applyAuthResult: email=a@x.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(slotDir1, "conversations", "c1.db-wal")
	if err := os.MkdirAll(filepath.Dir(walPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(walPath, []byte("streaming"), 0o600); err != nil {
		t.Fatal(err)
	}
	if agyAcpIdle(r) {
		t.Fatal("agyAcpIdle returned true while bound slot has active non-empty .db-wal")
	}

	// Age the WAL past agyQuietBeforeQuit: now idle and auto-switch completes.
	old := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(walPath, old, old); err != nil {
		t.Fatal(err)
	}
	if !agyAcpIdle(r) {
		t.Fatal("agyAcpIdle returned false for idle Orca host slot")
	}
	to, waiting, err := SwitchAgyWhenSpent(context.Background())
	if err != nil || waiting || to != "b@x.com" || len(w.kr.writes) == 0 {
		t.Fatalf("SwitchAgyWhenSpent = %q, %v, %v; writes %d", to, waiting, err, len(w.kr.writes))
	}
	if got := o.endedPIDs(); !slices.Equal(got, []int{5100}) {
		t.Fatalf("ended %v, want [5100]", got)
	}
}

func TestAgyOrcaSlotQuotaScanCrossAccountAntiBleed(t *testing.T) {
	agyWorld(t, true)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	orcaData := filepath.Join(home, ".orca")
	t.Setenv("ORCA_USER_DATA_PATH", orcaData)
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	t.Setenv("ORCA_USER_DATA", "")

	writeSlotLog := func(slot string, pid int, authEmail string, ago time.Duration, quota bool) string {
		t.Helper()
		dir := filepath.Join(orcaData, "agy-sessions", slot, "log")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		stamp := func(sev string, d time.Duration) string {
			return sev + time.Now().Add(-d).Format("0102 15:04:05.000000")
		}
		var text string
		if authEmail != "" {
			text += fmt.Sprintf("%s %7d server_oauth.go:221] applyAuthResult: email=%s, authMethod=consumer, quotaProject=\n", stamp("I", ago+time.Minute), 15, authEmail)
		}
		text += fmt.Sprintf("%s %7d server.go:230] ACP Request received: session/prompt\n", stamp("I", ago+time.Second), 267)
		if quota {
			text += fmt.Sprintf("%s %7d errorreport.go:282] %s\n", stamp("E", ago), 253, agyQuotaWords)
		}
		p := filepath.Join(dir, fmt.Sprintf("acp-server-20261201_161324-%d.log", pid))
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(orcaData, "agy-sessions", slot)
	}

	const (
		slotOther = "11111111111111111111111111111111"
		slotNoHdr = "22222222222222222222222222222222"
		slotHost  = "33333333333333333333333333333333"
	)

	// Other account's 429 and headerless 429 must not trigger a@x.com.
	otherDir := writeSlotLog(slotOther, 6100, "other@x.com", 30*time.Second, true)
	noHdrDir := writeSlotLog(slotNoHdr, 6101, "", 30*time.Second, true)
	if kind, ok := agyQuotaSpent("a@x.com", time.Time{}, time.Now()); ok {
		t.Fatalf("cross-account / headerless 429 leaked to a@x.com: kind=%q", kind)
	}
	if agyAcpRefused([]int{6100}, map[int]string{6100: otherDir}) {
		t.Fatal("agyAcpRefused accepted another account's 429")
	}
	if agyAcpRefused([]int{6101}, map[int]string{6101: noHdrDir}) {
		t.Fatal("agyAcpRefused accepted a 429 without applyAuthResult email")
	}
	if agyTurnRefused() {
		t.Fatal("agyTurnRefused accepted another account's / headerless 429")
	}

	// Host account a@x.com (case-insensitive) in slotHost is detected.
	hostDir := writeSlotLog(slotHost, 6102, "A@X.COM", 15*time.Second, true)
	if kind, ok := agyQuotaSpent("a@x.com", time.Time{}, time.Now()); !ok || kind != "individual" {
		t.Fatalf("agyQuotaSpent = (%q, %v), want (individual, true)", kind, ok)
	}
	if !agyAcpRefused([]int{6102}, map[int]string{6102: hostDir}) {
		t.Fatal("agyAcpRefused did not recognize host slot 429")
	}
	if !agyTurnRefused() {
		t.Fatal("agyTurnRefused did not recognize host slot 429")
	}

	// Recording a switch after the 429 filters out the stale refusal.
	if err := writePrivateQuiet(agySwitchedPath(), []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		t.Fatal(err)
	}
	if kind, ok := agyQuotaSpent("a@x.com", AgySwitchedAt(), time.Now()); ok {
		t.Fatalf("stale 429 before switch leaked: kind=%q", kind)
	}
	if agyAcpRefused([]int{6102}, map[int]string{6102: hostDir}) {
		t.Fatal("agyAcpRefused accepted a 429 logged before AgySwitchedAt")
	}
	if agyTurnRefused() {
		t.Fatal("agyTurnRefused accepted a 429 logged before AgySwitchedAt")
	}
}
