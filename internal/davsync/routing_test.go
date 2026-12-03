package davsync

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

type routingMemFiles struct {
	blobs map[string][]byte
	ver   int
}

func (m *routingMemFiles) list(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(m.blobs))
	for k := range m.blobs {
		out[k] = fmt.Sprintf("v-%d-%d", m.ver, len(m.blobs[k]))
	}
	return out, nil
}

func (m *routingMemFiles) read(_ context.Context, name string) ([]byte, error) {
	b, ok := m.blobs[name]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func (m *routingMemFiles) write(_ context.Context, name string, data []byte) error {
	m.ver++
	cp := make([]byte, len(data))
	copy(cp, data)
	m.blobs[name] = cp
	return nil
}

func (m *routingMemFiles) remove(_ context.Context, name string) error {
	delete(m.blobs, name)
	return nil
}

func TestShareRoutingRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	_ = provider.Path()

	day := time.Now().Local().Format(time.DateOnly)
	if err := os.MkdirAll(gateway.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)
	line := `{"id":555,"time":"` + ts + `","agent":"Operit","model":"m","done":true,"status":200}` + "\n"
	if err := os.WriteFile(filepath.Join(gateway.HistoryDir(), day+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}

	mem := &routingMemFiles{blobs: map[string][]byte{}}
	cfg := Config{URL: "http://example.invalid/dav", Passphrase: "secret", Usage: true}
	rs := &routingState{}
	if err := shareRoutingWith(context.Background(), cfg, rs, mem); err != nil {
		t.Fatalf("upload shareRoutingWith: %v", err)
	}
	if len(mem.blobs) != 1 {
		t.Fatalf("expected 1 uploaded routing blob, got %d", len(mem.blobs))
	}

	// Simulate another computer seeing the uploaded routing file in a fresh home.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	_ = provider.Path()

	rs2 := &routingState{}
	if err := shareRoutingWith(context.Background(), cfg, rs2, mem); err != nil {
		t.Fatalf("download shareRoutingWith: %v", err)
	}
	if len(gateway.SharedRoutingKept()) != 1 {
		t.Fatalf("expected 1 downloaded shared routing file, got %v", gateway.SharedRoutingKept())
	}
	_, routes, _ := gateway.History(day)
	found := false
	for _, r := range routes {
		if r.ID == 555 {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("downloaded shared route id=555 missing from gateway.History")
	}
}

func TestRoutingSharesLocalContext(t *testing.T) {
	owner, peer := newComputer(t), newComputer(t)
	owner.use(t)
	id, _ := usage.Computer()
	at := time.Date(2026, 10, 1, 12, 0, 0, 0, time.Local)
	clock, reader := usage.Clock, usage.LogCalls
	t.Cleanup(func() { usage.Clock, usage.LogCalls = clock, reader })
	usage.Clock = func() time.Time { return at }
	usage.LogCalls = func(time.Time) []sessions.Call {
		return []sessions.Call{{
			Agent: "stepcode", Session: "step-local", Time: at, Model: "gpt-5.4",
			Tokens: sessions.Tokens{Input: 100, CacheRead: 200, Output: 10},
		}}
	}
	mem := &routingMemFiles{blobs: map[string][]byte{}}
	cfg := Config{URL: "http://example.invalid/dav", Passphrase: "secret", Usage: true}
	ownerState, peerState := &routingState{}, &routingState{}
	sync := func(state *routingState) {
		t.Helper()
		if err := shareRoutingWith(t.Context(), cfg, state, mem); err != nil {
			t.Fatal(err)
		}
		state.At = at
	}
	sync(ownerState)
	day := at.Format(time.DateOnly)
	shard := id + "-" + day + routingExt
	if len(mem.blobs[shard]) == 0 || ownerState.Sent[day] == "" {
		t.Fatal("owner did not publish the context day")
	}
	peer.use(t)
	usage.LogCalls = func(time.Time) []sessions.Call { return nil }
	sync(peerState)
	_, routes, _ := gateway.History(day)
	found := false
	for _, r := range routes {
		if r.Session == "step-local" && r.Prompt != nil && r.Prompt.Tokens == 300 && r.ID < 1<<53 {
			found = true
		}
	}
	if !found {
		t.Fatalf("peer history missing the local context: %+v", routes)
	}

	owner.use(t)
	sync(ownerState)
	if _, exists := mem.blobs[shard]; exists {
		t.Fatal("WebDAV retained the owner's empty context shard")
	}
	if _, exists := ownerState.Sent[day]; exists {
		t.Fatal("sync kept the hash for the removed context shard")
	}
	peer.use(t)
	sync(peerState)
	if got := gateway.SharedRoutingKept(); len(got) != 0 {
		t.Fatalf("peer retained the deleted context day: %v", got)
	}
}

func (m *routingMemFiles) names() []string {
	var out []string
	for name := range m.blobs {
		out = append(out, name)
	}
	return out
}

func TestRoutingShareFiltersViaAndClearsPeerCache(t *testing.T) {
	a, b := newComputer(t), newComputer(t)
	a.use(t)
	now := time.Now().Local()
	day := now.Format(time.DateOnly)
	if err := os.MkdirAll(gateway.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(gateway.HistoryDir(), day+".jsonl")
	body := fmt.Sprintf("{\"id\":1,\"time\":%q,\"done\":true,\"archive\":\"local-only\"}\n{\"id\":2,\"time\":%q,\"done\":true}\n{\"id\":3,\"time\":%q,\"done\":true,\"via\":\"desk\"}\n", now.Format(time.RFC3339), now.Format(time.RFC3339), now.Format(time.RFC3339))
	if err := os.WriteFile(original, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{RouteID: 2, Time: now, Via: "desk", Provider: "api", Model: "m", Status: 200})
	fs := &routingMemFiles{blobs: map[string][]byte{}}
	ctx := context.Background()
	cfg := Config{Usage: true, Passphrase: "test key"}
	if err := shareRoutingWith(ctx, cfg, &routingState{}, fs); err != nil {
		t.Fatal(err)
	}
	for f := range fs.blobs {
		plain, err := readSealed(ctx, fs, f, cfg.Passphrase)
		if err != nil || strings.Contains(string(plain), `"id":2`) || strings.Contains(string(plain), `"id":3`) || strings.Contains(string(plain), "local-only") || !strings.Contains(string(plain), `"id":1`) {
			t.Fatalf("routing shard = %s (%v)", plain, err)
		}
	}
	b.use(t)
	if err := shareRoutingWith(ctx, cfg, &routingState{}, fs); err != nil {
		t.Fatal(err)
	}
	if len(gateway.SharedRoutingKept()) != 1 || len(fs.blobs) != 1 {
		t.Fatal("peer either did not mirror or re-uploaded a routing shard")
	}
	for f := range fs.blobs {
		delete(fs.blobs, f)
	}
	if err := shareRoutingWith(ctx, cfg, &routingState{}, fs); err != nil {
		t.Fatal(err)
	}
	if got := gateway.SharedRoutingKept(); len(got) != 0 {
		t.Fatalf("stale routing days: %v", got)
	}
}

func TestRoutingSyncIsIndependentOfUsageAndSetup(t *testing.T) {
	newComputer(t).use(t)
	fake := &usageDAV{fakeDAV: &fakeDAV{files: map[string][]byte{}, etags: map[string]string{}, dirs: map[string]bool{"/dav": true}, move: true}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := Config{URL: srv.URL + "/dav/", User: "me", Password: "pw", Passphrase: "test key", Usage: true, AutoEvery: 60}
	if err := Configure(c); err != nil {
		t.Fatal(err)
	}
	c, _ = Load()
	recent := time.Now()
	saveState(state{Key: stateKey(c), Last: recent, Usage: &usageState{At: recent}})
	if err := os.MkdirAll(gateway.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	day := recent.Format(time.DateOnly)
	line := fmt.Sprintf("{\"id\":47,\"time\":%q,\"done\":true}\n", recent.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(gateway.HistoryDir(), day+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	routingNow(context.Background())
	st := loadState()
	if st.Routing == nil || st.Routing.Error != "" || st.Routing.At.IsZero() || !st.Usage.At.Equal(recent) || !st.Last.Equal(recent) {
		t.Fatalf("routing did not run independently: %+v", st.Routing)
	}
	fake.mu.Lock()
	routes, moves, puts := 0, fake.moves, fake.backupPuts
	for f := range fake.files {
		if strings.HasSuffix(f, routingExt) {
			routes++
		}
	}
	fake.mu.Unlock()
	if routes != 1 || moves != 1 || puts != 0 {
		t.Fatalf("routing shards=%d, moves=%d, backup puts=%d", routes, moves, puts)
	}
}
