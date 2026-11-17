package davsync

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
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
