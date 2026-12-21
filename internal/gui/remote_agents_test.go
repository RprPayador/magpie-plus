package gui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// The Agents page's other computers (#8318, AGI_on_the_way on X): two
// Claude Codes on two computers under one shared key are two rows, each
// with its own device and the model it last used; a service calling with
// a key of its own is a read-only caller; this computer's own LAN address
// is no other computer, and a call older than 30 days isn't listed.
func TestRemoteAgentsByDevice(t *testing.T) {
	sandboxHome(t)
	names := map[string]string{"192.168.1.10": "studio", "192.168.1.20": "own-lan"}
	remoteName = func(addr string) (string, bool) { return names[addr], addr == "192.168.1.20" }
	t.Cleanup(func() { remoteName = defaultRemoteName })
	now := time.Now()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	for _, r := range []usage.Record{
		{Time: ago(30), Agent: "claude", Provider: "anthropic", Model: "claude-sonnet-4-5", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.10"},
		{Time: ago(20), Agent: "claude", Provider: "anthropic", Model: "claude-opus-4-5", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.10"},
		{Time: ago(10), Agent: "claude", Provider: "deepseek", Model: "deepseek-chat", CallerKeyID: "k1", CallerKeyName: "team", ClientIP: "192.168.1.11"},
		{Time: ago(5), Agent: "python-httpx", Provider: "openai", Model: "gpt-5-mini", CallerKeyID: "k2", CallerKeyName: "memory-svc", ClientIP: "192.168.1.11"},
		{Time: ago(1), Agent: "codex", Provider: "openai", Model: "gpt-5.1-codex", CallerKeyID: "k3", ClientIP: "192.168.1.20"},
		{Time: now.AddDate(0, 0, -31), Agent: "pi", Provider: "openai", Model: "gpt-5", CallerKeyID: "k4", ClientIP: "192.168.1.12"},
	} {
		r.Status, r.Input, r.Output = 200, 10, 5
		usage.Append(r)
	}

	w := httptest.NewRecorder()
	Handler(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/remote", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/agents/remote: %d %s", w.Code, w.Body)
	}
	var got remoteAgentsReply
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	type row struct {
		device, agent, name, key, model string
		readOnly                        bool
	}
	want := []row{
		{"192.168.1.11", "python-httpx", "python-httpx", "memory-svc", "gpt-5-mini", true},
		{"192.168.1.11", "claude", "Claude Code", "team", "deepseek-chat", false},
		{"studio", "claude", "Claude Code", "team", "claude-opus-4-5", false},
	}
	if got.Unknown != "" || len(got.Agents) != len(want) {
		t.Fatalf("got %+v, want %d rows", got, len(want))
	}
	for i, w := range want {
		g := got.Agents[i]
		if (row{g.Device, g.Agent, g.Name, g.KeyName, g.Model, g.ReadOnly}) != w {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
		if !w.readOnly && g.Icon == "" {
			t.Errorf("row %d (%s) has no icon", i, g.Agent)
		}
		if w.readOnly && g.Icon != "" {
			t.Errorf("row %d (%s) is read-only with an agent's icon %q", i, g.Agent, g.Icon)
		}
	}
}

func TestRemoteAgentsDeviceLabelOrcaMergeAndClassification(t *testing.T) {
	sandboxHome(t)
	remoteName = func(addr string) (string, bool) {
		if addr == "127.0.0.1" || addr == "::1" {
			return "", true
		}
		return "", false
	}
	t.Cleanup(func() { remoteName = defaultRemoteName })

	now := time.Now()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	records := []usage.Record{
		// Tablet-A direct loopback device with Device label
		{Time: ago(1), Agent: "Operit", Device: "Tablet-A", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
		// Laptop with both historical orca_desktop and orca -> merged into single non-readonly Orca
		{Time: ago(2), Agent: "orca_desktop", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.10", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "codex", Model: "gpt-6.3-astra"},
		{Time: ago(3), Agent: "orca", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.10", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "codex", Model: "gpt-6.2-sol"},
		// Noise/auxiliary callers on laptop
		{Time: ago(4), Agent: "memory", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
		{Time: ago(5), Agent: "curl", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "openai", Model: "gpt-5"},
		{Time: ago(6), Agent: "main-client", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "codex", Model: "codex-transcribe"},
		{Time: ago(7), Agent: "Mozilla", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-chat"},
		{Time: ago(8), Agent: "Python-urllib", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "openai", Model: "gpt-5-mini"},
		{Time: ago(9), Agent: "deepseek-chat", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-chat"},
		{Time: ago(10), Agent: "lobehub", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "openai", Model: "gpt-5"},
		// tablet-linux reporting via: "localhost"
		{Time: ago(11), Agent: "pi", Via: "localhost", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.11", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
		{Time: ago(12), Agent: "curl", Via: "localhost", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.11", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
	}
	for _, r := range records {
		r.Status, r.Input, r.Output = 200, 10, 5
		usage.Append(r)
	}

	w := httptest.NewRecorder()
	Handler(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/remote", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/agents/remote: %d %s", w.Code, w.Body)
	}
	var got remoteAgentsReply
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Agents) != 11 {
		t.Fatalf("got %d rows, want 11 (orca_desktop merged into orca): %+v", len(got.Agents), got.Agents)
	}
	byKey := map[string]remoteAgent{}
	for _, a := range got.Agents {
		byKey[a.Device+"/"+a.Agent] = a
	}
	tab, ok := byKey["Tablet-A/Operit"]
	if !ok {
		t.Fatalf("Tablet-A/Operit missing: %+v", got.Agents)
	}
	if tab.Computer != usage.DeviceComputerID("Tablet-A") || tab.Label != "Tablet-A" || tab.Kind != "client" || tab.Auxiliary {
		t.Errorf("Tablet-A/Operit = %+v", tab)
	}
	orca, ok := byKey["Dev-Laptop/orca"]
	if !ok {
		t.Fatalf("merged Orca missing: %+v", got.Agents)
	}
	if orca.Name != "Orca" || orca.Icon != "orca" || orca.ReadOnly || orca.Calls != 2 || orca.Model != "gpt-6.3-astra" || orca.Kind != "agent" || orca.Auxiliary {
		t.Errorf("merged Orca = %+v", orca)
	}
	if _, dup := byKey["Dev-Laptop/orca_desktop"]; dup {
		t.Errorf("unexpected duplicate orca_desktop row")
	}
	if lobe := byKey["Dev-Laptop/lobehub"]; lobe.Kind != "client" || lobe.Auxiliary {
		t.Errorf("lobehub = %+v, want kind=client auxiliary=false", lobe)
	}
	for _, noise := range []string{"memory", "curl", "main-client", "Mozilla", "Python-urllib", "deepseek-chat"} {
		row, ok := byKey["Dev-Laptop/"+noise]
		if !ok || row.Kind != "utility" || !row.Auxiliary {
			t.Errorf("%s = %+v (ok=%v), want kind=utility auxiliary=true", noise, row, ok)
		}
	}
	if pi := byKey["localhost/pi"]; pi.Kind != "agent" || pi.Auxiliary || pi.ReadOnly {
		t.Errorf("localhost/pi = %+v, want kind=agent auxiliary=false", pi)
	}
	if c := byKey["localhost/curl"]; c.Kind != "utility" || !c.Auxiliary {
		t.Errorf("localhost/curl = %+v, want kind=utility auxiliary=true", c)
	}
}

func TestRemoteAgentsServerAliasesMapping(t *testing.T) {
	cases := []struct {
		name    string
		aliases func(tabComputer string) map[string]string
	}{
		{
			name: "via and short computer prefix",
			aliases: func(tabComputer string) map[string]string {
				return map[string]string{
					"via:localhost":               "Tablet-A-Orca",
					"computer:" + tabComputer[:8]: "Tablet-A-Operit",
				}
			},
		},
		{
			name: "via and explicit label key",
			aliases: func(string) map[string]string {
				return map[string]string{
					"via:localhost": "Tablet-A-Orca",
					"label:Tablet-A": "Tablet-A-Operit",
				}
			},
		},
		{
			name: "via and bare label key",
			aliases: func(string) map[string]string {
				return map[string]string{
					"via:localhost": "Tablet-A-Orca",
					"Tablet-A":       "Tablet-A-Operit",
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sandboxHome(t)
			remoteName = func(addr string) (string, bool) {
				return "", addr == "127.0.0.1" || addr == "::1"
			}
			t.Cleanup(func() { remoteName = defaultRemoteName })

			now := time.Now()
			ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
			for _, r := range []usage.Record{
				{Time: ago(1), Agent: "Operit", Device: "Tablet-A", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
				{Time: ago(2), Agent: "pi", Via: "localhost", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.11", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-v4.1-flash"},
				{Time: ago(3), Agent: "codex", Via: "Dev-Laptop", ViaComputer: "aaaa1111bbbb2222", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "codex", Model: "gpt-6.3-astra"},
			} {
				r.Status, r.Input, r.Output = 200, 10, 5
				usage.Append(r)
			}

			tabComputer := usage.DeviceComputerID("Tablet-A")
			wantAliases := tc.aliases(tabComputer)
			if err := settings.Save(settings.Settings{RemoteDeviceNames: wantAliases}); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			Handler(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/remote", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/agents/remote: %d %s", w.Code, w.Body)
			}
			var got remoteAgentsReply
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Aliases) != len(wantAliases) {
				t.Fatalf("got.Aliases = %v, want %v", got.Aliases, wantAliases)
			}
			for k, v := range wantAliases {
				if got.Aliases[k] != v {
					t.Errorf("got.Aliases[%q] = %q, want %q", k, got.Aliases[k], v)
				}
			}
			byAgent := map[string]remoteAgent{}
			for _, a := range got.Agents {
				byAgent[a.Agent] = a
			}
			if pi := byAgent["pi"]; pi.Device != "localhost" || pi.DeviceLabel != "Tablet-A-Orca" {
				t.Errorf("localhost/pi = (device=%q, deviceLabel=%q), want (localhost, Tablet-A-Orca)", pi.Device, pi.DeviceLabel)
			}
			if op := byAgent["Operit"]; op.Device != "Tablet-A" || op.DeviceLabel != "Tablet-A-Operit" {
				t.Errorf("Tablet-A/Operit = (device=%q, deviceLabel=%q), want (Tablet-A, Tablet-A-Operit)", op.Device, op.DeviceLabel)
			}
			if cx := byAgent["codex"]; cx.Device != "Dev-Laptop" || cx.DeviceLabel != "" {
				t.Errorf("laptop/codex = (device=%q, deviceLabel=%q), want unaliased", cx.Device, cx.DeviceLabel)
			}
		})
	}
}

func TestRemoteAgentsRenameAPI(t *testing.T) {
	sandboxHome(t)
	remoteName = func(addr string) (string, bool) {
		return "", addr == "127.0.0.1" || addr == "::1"
	}
	t.Cleanup(func() { remoteName = defaultRemoteName })

	now := time.Now()
	for _, r := range []usage.Record{
		{Time: now.Add(-time.Minute), Agent: "Operit", Device: "Tablet-A", ClientIP: "127.0.0.1", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
		{Time: now.Add(-2 * time.Minute), Agent: "pi", Via: "localhost", ClientIP: "127.0.0.1", ClientFwd: "203.0.113.11", CallerKeyID: "k1", CallerKeyName: "main-client", Provider: "deepseek", Model: "deepseek-flash"},
	} {
		r.Status, r.Input, r.Output = 200, 10, 5
		usage.Append(r)
	}

	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		Handler(nil, nil).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agents/remote/rename", strings.NewReader(body)))
		return w
	}

	// Validation errors return 400.
	for _, bad := range []string{`{`, `{"key":"","name":"Tablet-A-Orca"}`, `{"key":"   ","name":"Tablet-A-Orca"}`, `{"key":"via:\nlocalhost","name":"Tablet-A-Orca"}`} {
		if w := post(bad); w.Code != http.StatusBadRequest {
			t.Errorf("POST %s = %d, want 400", bad, w.Code)
		}
	}

	// Rename via:localhost -> Tablet-A-Orca and computer:<prefix> -> Tablet-A-Operit.
	w := post(`{"key":"via:localhost","name":"  Tablet-A-Orca  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("rename via:localhost: %d %s", w.Code, w.Body)
	}
	var res remoteDeviceRenameReply
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Key != "via:localhost" || res.Name != "Tablet-A-Orca" || res.Aliases["via:localhost"] != "Tablet-A-Orca" {
		t.Fatalf("rename reply = %+v", res)
	}

	tabKey := "computer:" + usage.DeviceComputerID("Tablet-A")[:8]
	w = post(`{"key":"` + tabKey + `","name":"Tablet-A-Operit"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("rename Tablet-A: %d %s", w.Code, w.Body)
	}
	if got := settings.Load().RemoteDeviceNames; got["via:localhost"] != "Tablet-A-Orca" || got[tabKey] != "Tablet-A-Operit" {
		t.Fatalf("persisted RemoteDeviceNames = %v", got)
	}

	// GET /api/agents/remote immediately reflects both server aliases.
	gw := httptest.NewRecorder()
	Handler(nil, nil).ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "/api/agents/remote", nil))
	if gw.Code != http.StatusOK {
		t.Fatalf("GET /api/agents/remote: %d %s", gw.Code, gw.Body)
	}
	var list remoteAgentsReply
	if err := json.Unmarshal(gw.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byAgent := map[string]remoteAgent{}
	for _, a := range list.Agents {
		byAgent[a.Agent] = a
	}
	if byAgent["pi"].DeviceLabel != "Tablet-A-Orca" || byAgent["Operit"].DeviceLabel != "Tablet-A-Operit" {
		t.Fatalf("GET /api/agents/remote labels = pi:%q operit:%q", byAgent["pi"].DeviceLabel, byAgent["Operit"].DeviceLabel)
	}

	// Clearing via:localhost restores default and removes the key from settings.json.
	w = post(`{"key":"via:localhost","name":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear via:localhost: %d %s", w.Code, w.Body)
	}
	res = remoteDeviceRenameReply{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Name != "" || res.Aliases["via:localhost"] != "" || res.Aliases[tabKey] != "Tablet-A-Operit" {
		t.Fatalf("clear reply = %+v", res)
	}
	if got := settings.Load().RemoteDeviceNames; got["via:localhost"] != "" || got[tabKey] != "Tablet-A-Operit" {
		t.Fatalf("RemoteDeviceNames after clear = %v", got)
	}

	// Clearing last remaining alias returns an empty aliases object {} (not null).
	w = post(`{"key":"` + tabKey + `","name":"   "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear Tablet-A: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"aliases":{}`) {
		t.Fatalf("expected empty aliases object in response, got %s", w.Body.String())
	}
	if got := settings.Load().RemoteDeviceNames; got != nil {
		t.Fatalf("RemoteDeviceNames after clearing all = %v, want nil", got)
	}
}
