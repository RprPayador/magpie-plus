package usage

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestRemoteCallersUseStableComputer(t *testing.T) {
	pageHome(t)
	now := time.Now()
	for index, owner := range []string{"aaaaaaaa", "bbbbbbbb", "aaaaaaaa"} {
		via := "office"
		if index == 2 {
			via = "studio"
		}
		Append(Record{Time: now.Add(time.Duration(index) * time.Minute), Via: via, ViaComputer: owner,
			Device: "Tablet", ClientIP: "192.168.1.12", Agent: "codex", Provider: "openai", Model: "gpt", Input: 1, Status: 200})
	}
	got, known := RemoteCallers(time.Time{})
	if !known || len(got) != 2 || got[0].Calls != 2 || got[0].Via != "studio" || got[0].Label != "Tablet" ||
		got[0].Computer != deviceComputerID("aaaaaaaa", "Tablet") || got[0].Computer == got[1].Computer {
		t.Fatalf("same labels or renamed gateway lost their identity: %+v", got)
	}
}

// Two Claude Codes on two computers, calling under one shared key, are two
// callers, each with the model its own newest answered call went to
// (#8318, AGI_on_the_way on X: ~20 agents on 6 computers sharing one
// gateway, some keys shared). A device is the magpie that passed calls on
// when one did, else the client a proxy named, else the address; what
// isn't another computer's (loopback, no address kept, synced, turned
// away, magpie's own, reported) isn't counted.
func TestRemoteCallersByDeviceAgentAndKey(t *testing.T) {
	pageHome(t)
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ok := func(r Record) Record {
		r.Status = 200
		r.Input, r.Output = 10, 5
		return r
	}
	// host A's Claude Code: its newest answered call was opus, a later
	// failure leaves its model as it was and its last seen moved
	Append(ok(Record{Time: at(0), Agent: "claude", Provider: "anthropic", Model: "claude-sonnet-4-5", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.10"}))
	Append(ok(Record{Time: at(5), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.10"}))
	Append(Record{Time: at(6), Agent: "claude", Provider: "anthropic", Model: "claude-haiku-4-5", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.10", Status: 529, Error: "overloaded"})
	// host B's Claude Code, the same key, another model
	Append(ok(Record{Time: at(3), Agent: "claude", Provider: "deepseek", Model: "deepseek-chat", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.11"}))
	// a service on host B calling with a key of its own
	Append(ok(Record{Time: at(4), Agent: "python-httpx", Provider: "openai", Model: "gpt-5-mini", CallerKeyID: "k2", CallerKeyName: "memory-svc", ClientIP: "192.168.1.11"}))
	// another magpie passing on its Codex's calls, over two addresses
	Append(ok(Record{Time: at(1), Agent: "codex", Provider: "openai", Model: "gpt-5.1-codex", CallerKeyID: "k3", CallerKeyName: "laptop", ClientIP: "100.64.0.7", Via: "laptop"}))
	Append(ok(Record{Time: at(2), Agent: "codex", Provider: "openai", Model: "gpt-5.2-codex", CallerKeyID: "k3", CallerKeyName: "laptop", ClientIP: "100.64.0.8", Via: "laptop"}))
	// a client a tunnel on this computer passed on
	Append(ok(Record{Time: at(7), Agent: "opencode", Provider: "openai", Model: "gpt-5.1", CallerKeyID: "k4", CallerKeyName: "vps", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.9"}))
	// none of these is another computer's caller
	Append(ok(Record{Time: at(8), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5", ClientIP: "127.0.0.1"}))
	Append(ok(Record{Time: at(8), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5", ClientIP: "::1"}))
	Append(ok(Record{Time: at(8), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5"}))
	Append(Record{Time: at(8), Agent: "pi", ClientIP: "192.168.1.13", Status: 401, Rejected: true})
	Append(ok(Record{Time: at(8), Agent: "magpie-router", Provider: "openai", Model: "gpt-5-nano", ClientIP: "192.168.1.14"}))
	Append(ok(Record{Time: at(8), Agent: "hermes", Provider: "openai", Model: "gpt-5", ClientIP: "192.168.1.15", Source: SourceReported}))

	// another computer's own calls, brought here by sync: that gateway's
	// callers, not this one's
	if err := KeepShared(SharedDay{Computer: "c0ffee01", Name: "studio", Day: t0.Format(time.DateOnly), Calls: []SharedCall{
		{Record: ok(Record{Time: at(8), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5", CallerKeyID: "k1", ClientIP: "192.168.1.12"})},
	}}); err != nil {
		t.Fatal(err)
	}

	got, known := RemoteCallers(time.Time{})
	if !known {
		t.Fatal("the log read as unknown")
	}
	type row struct{ via, addr, fwd, agent, key, keyName, model string }
	want := []row{
		{"", "127.0.0.1", "203.0.113.9", "opencode", "k4", "vps", "gpt-5.1"},
		{"", "192.168.1.10", "", "claude", "k1", "team", "claude-opus-4-5"},
		{"", "192.168.1.11", "", "python-httpx", "k2", "memory-svc", "gpt-5-mini"},
		{"", "192.168.1.11", "", "claude", "k1", "team", "deepseek-chat"},
		{"laptop", "100.64.0.8", "", "codex", "k3", "laptop", "gpt-5.2-codex"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d callers, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if (row{g.Via, g.Addr, g.Fwd, g.Agent, g.KeyID, g.KeyName, g.Model}) != w {
			t.Errorf("caller %d = %+v, want %+v", i, g, w)
		}
	}
	if a := got[1]; !a.Last.Equal(at(6)) || a.Calls != 3 {
		t.Errorf("host A's Claude Code: last %v, %d calls; want %v, 3 (a failed call is still seen)", a.Last, a.Calls, at(6))
	}
	if since, _ := RemoteCallers(at(5)); len(since) != 2 {
		t.Errorf("since %v: %d callers, want the 2 seen since: %+v", at(5), len(since), since)
	}

	// a call after the first read is counted on from it
	Append(ok(Record{Time: at(9), Agent: "claude", Provider: "anthropic", Model: "claude-sonnet-4-5", CallerKeyID: "k1", CallerKeyName: "team-renamed", ClientIP: "192.168.1.11"}))
	got, _ = RemoteCallers(time.Time{})
	if b := got[0]; b.Addr != "192.168.1.11" || b.Agent != "claude" || b.Model != "claude-sonnet-4-5" || b.KeyName != "team-renamed" || b.Calls != 2 {
		t.Errorf("host B's Claude Code after a new call = %+v", b)
	}
}

// A usage log that is there but can't be read is unknown, never "no
// callers from other computers".
func TestRemoteCallersUnreadLogIsUnknown(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a file's read can't be refused here by its mode")
	}
	pageHome(t)
	if m, ok := RemoteCallers(time.Time{}); !ok || len(m) != 0 {
		t.Fatalf("no log yet: %v, %v; want none, known", m, ok)
	}
	now := holdClock(t, time.Date(2026, 9, 30, 12, 0, 0, 0, time.Local))
	writeFoldLog(t, now, 50)
	if err := os.Chmod(Path(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(Path(), 0o600) })
	if m, ok := RemoteCallers(time.Time{}); ok {
		t.Fatalf("an unreadable log answered %v as known", m)
	}
}

// Counted on from the log's full blocks, the callers are the ones counted
// afresh, as calls come in over a block's edge.
func TestRemoteCallersCountedOnIsAfresh(t *testing.T) {
	pageHome(t)
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for i := range 2*logBlockRows + 50 {
		Append(Record{Time: t0.Add(time.Duration(i) * time.Second), Agent: "claude", Provider: "anthropic", Model: "m" + string(rune('a'+i%5)), Status: 200, Input: 1, CallerKeyID: "k", ClientIP: "10.0.0." + string(rune('1'+i%3))})
	}
	check := func(step string) {
		t.Helper()
		got, ok := RemoteCallers(time.Time{})
		want := map[remoteKey]RemoteCaller{}
		foldRemote(readLogSnapshot().blocks, want)
		if !ok || len(got) != len(want) {
			t.Fatalf("%s: %d callers (%v), afresh %d", step, len(got), ok, len(want))
		}
		for _, g := range got {
			w := want[remoteKey{g.device(), g.Agent, g.KeyID}]
			last := g.Last.Equal(w.Last)
			g.Last, g.modelAt, w.Last, w.modelAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
			if !last || g != w {
				t.Fatalf("%s: counted on %+v, afresh %+v", step, g, w)
			}
		}
	}
	check("first")
	for i := range logBlockRows {
		Append(Record{Time: t0.Add(time.Hour + time.Duration(i)*time.Second), Agent: "codex", Provider: "openai", Model: "gpt", Status: 200, Input: 1, CallerKeyID: "k", ClientIP: "10.0.0.9"})
	}
	check("over a block's edge")
}

func TestRemoteCallersDirectDeviceLabel(t *testing.T) {
	pageHome(t)
	now := time.Now()
	Append(Record{
		Time: now.Add(-2 * time.Minute), Agent: "Operit", Device: "Tablet-A",
		ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client",
		Provider: "deepseek", Model: "deepseek-flash", Input: 10, Output: 5, Status: 200,
	})
	Append(Record{
		Time: now.Add(-1 * time.Minute), Agent: "Operit", Device: "Tablet-A",
		ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client",
		Provider: "deepseek", Model: "deepseek-v4.1-flash", Input: 12, Output: 6, Status: 200,
	})
	// Loopback calls without Device stay excluded.
	Append(Record{
		Time: now, Agent: "claude", ClientIP: "127.0.0.1",
		Provider: "anthropic", Model: "claude-opus-4-5", Input: 5, Output: 2, Status: 200,
	})
	got, ok := RemoteCallers(time.Time{})
	if !ok {
		t.Fatal("RemoteCallers returned unknown")
	}
	if len(got) != 1 {
		t.Fatalf("got %d callers, want 1: %+v", len(got), got)
	}
	wantID := DeviceComputerID("Tablet-A")
	if got[0].Computer != wantID || got[0].Label != "Tablet-A" || got[0].Agent != "Operit" || got[0].Calls != 2 || got[0].Model != "deepseek-v4.1-flash" {
		t.Fatalf("Tablet-A caller = %+v, want computer=%s label=Tablet-A agent=Operit calls=2", got[0], wantID)
	}
}

func TestRemoteCallersCanonicalizesOrcaDesktop(t *testing.T) {
	pageHome(t)
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	Append(Record{
		Time: t0, Agent: "orca", Via: "laptop", ViaComputer: "aaaa1111bbbb2222",
		ClientIP: "127.0.0.1", ClientFwd: "203.0.113.10", CallerKeyID: "k1", CallerKeyName: "main-client",
		Provider: "codex", Model: "gpt-6.2-sol", Input: 10, Output: 5, Status: 200,
	})
	Append(Record{
		Time: t0.Add(5 * time.Minute), Agent: "orca_desktop", Via: "laptop", ViaComputer: "aaaa1111bbbb2222",
		ClientIP: "127.0.0.1", ClientFwd: "203.0.113.10", CallerKeyID: "k1", CallerKeyName: "main-client",
		Provider: "codex", Model: "gpt-6.3-astra", Input: 10, Output: 5, Status: 200,
	})
	Append(Record{
		Time: t0.Add(6 * time.Minute), Agent: "orca_desktop/0.172.0", Via: "laptop", ViaComputer: "aaaa1111bbbb2222",
		ClientIP: "127.0.0.1", ClientFwd: "203.0.113.10", CallerKeyID: "k1", CallerKeyName: "main-client",
		Provider: "codex", Model: "gpt-6.3-astra", Status: 500, Error: "err",
	})
	got, ok := RemoteCallers(time.Time{})
	if !ok || len(got) != 1 {
		t.Fatalf("got %d callers (ok=%v), want 1 merged orca caller: %+v", len(got), ok, got)
	}
	if got[0].Agent != "orca" || got[0].Calls != 3 || got[0].Model != "gpt-6.3-astra" || !got[0].Last.Equal(t0.Add(6*time.Minute)) {
		t.Fatalf("merged orca caller = %+v", got[0])
	}
}
