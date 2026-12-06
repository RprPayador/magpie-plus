package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

type keepaliveSniffer struct {
	http.ResponseWriter
	once sync.Once
	seen chan struct{}
}

func (s *keepaliveSniffer) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte(": keepalive")) {
		s.once.Do(func() { close(s.seen) })
	}
	return s.ResponseWriter.Write(b)
}

func (s *keepaliveSniffer) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func TestForwardedIDSurvivesKeepAliveOnSlowStream(t *testing.T) {
	noRests()
	t.Cleanup(noRests)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	k, w := keepHeldAfter, watchEvery
	keepHeldAfter, watchEvery = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { keepHeldAfter, watchEvery = k, w })

	vendor := strings.Replace(traeStream, `"magpie_cache_unknown":true`, `"magpie_cache_unknown":true,"credit":2.5,"credit_multiplier":0.5`, 1)
	remoteKeepaliveSent := make(chan struct{})
	originKeepaliveSent := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		for _, ch := range []chan struct{}{remoteKeepaliveSent, originKeepaliveSent} {
			select {
			case <-ch:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, vendor)
	}))
	t.Cleanup(up.Close)

	if err := provider.Save(provider.Provider{
		ID:     "fake",
		Name:   "Fake",
		Key:    "k",
		Models: []string{"m1"},
		Chat:   up.URL + "/v1",
	}); err != nil {
		t.Fatal(err)
	}

	remoteHandler := New().Handler()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHandler.ServeHTTP(&keepaliveSniffer{ResponseWriter: w, seen: remoteKeepaliveSent}, r)
	}))
	t.Cleanup(remote.Close)

	id, err := provider.Add(provider.Provider{
		ID:     "office",
		Name:   "Office",
		Preset: provider.RemoteMagpiePreset,
		Chat:   strings.TrimPrefix(remote.URL, "http://"),
	})
	if err != nil {
		t.Fatal(err)
	}
	office, err := provider.Find(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := office.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Origin receives Anthropic /v1/messages, translates to /v1/chat/completions
	// for the remote magpie whose upstream waits until both hops trigger keepAlive.
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"office/fake/m1","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("User-Agent", "claude-cli/2.1.0")
	rec := httptest.NewRecorder()
	New().Handler().ServeHTTP(&keepaliveSniffer{ResponseWriter: rec, seen: originKeepaliveSent}, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"message_stop"`) {
		t.Fatalf("slow forwarded request failed: %d %s", rec.Code, rec.Body.String())
	}
	select {
	case <-remoteKeepaliveSent:
	default:
		t.Fatal("test did not trigger remote keepAlive before upstream answered")
	}
	select {
	case <-originKeepaliveSent:
	default:
		t.Fatal("test did not trigger origin keepAlive before upstream answered")
	}
	// Ordinary agents must never receive internal forwarding headers.
	if got := rec.Header().Get(forwardIDHeader); got != "" {
		t.Fatalf("leaked %s=%q to agent", forwardIDHeader, got)
	}
	if got := rec.Header().Get(supplierHeader); got != "" {
		t.Fatalf("leaked %s=%q to agent", supplierHeader, got)
	}

	var serving, origin usage.Record
	for _, r := range usage.Load(time.Time{}) {
		switch r.Provider {
		case id:
			origin = r
		case "fake":
			serving = r
		}
	}
	if serving.ForwardID == "" {
		t.Fatalf("serving row missing ForwardID: %+v", serving)
	}
	if origin.ForwardID != serving.ForwardID {
		t.Fatalf("origin ForwardID=%q, want serving ForwardID=%q (keepAlive dropped %s)", origin.ForwardID, serving.ForwardID, forwardIDHeader)
	}
	if origin.Upstream != "fake" {
		t.Fatalf("origin Upstream=%q, want fake (keepAlive dropped %s)", origin.Upstream, supplierHeader)
	}
}

func TestKeepAliveForwardHeaderVisibility(t *testing.T) {
	// Ordinary agent: keepAlive after receiving 200 headers from a remote magpie
	// must strip internal forwarding headers from h.header.
	rec := httptest.NewRecorder()
	hw := newHoldWriter(rec, true)
	hw.alive = &keptAlive{proto: provider.Anthropic, at: time.Now().Add(-time.Hour)}
	hw.heardUpstream(http.Header{
		forwardIDHeader: {"98765"},
		supplierHeader:  {"trae-cn"},
		"X-Request-Id":  {"req_1"},
	})
	hw.Header().Set("Content-Type", "text/event-stream")
	hw.WriteHeader(http.StatusOK)
	hw.mu.Lock()
	hw.keepAlive()
	hw.mu.Unlock()
	if got := rec.Header().Get(forwardIDHeader); got != "" {
		t.Fatalf("keepAlive leaked %s=%q to ordinary agent", forwardIDHeader, got)
	}
	if got := rec.Header().Get(supplierHeader); got != "" {
		t.Fatalf("keepAlive leaked %s=%q to ordinary agent", supplierHeader, got)
	}
	if got := rec.Header().Get("X-Request-Id"); got != "req_1" {
		t.Fatalf("keepAlive dropped X-Request-Id: got %q", got)
	}

	// Pause between tries (pauseAlive): temporary holdWriter has no tierStamp,
	// but keptAlive.forwardID still emits X-Magpie-Forward-Id to a calling magpie.
	rec2 := httptest.NewRecorder()
	hw2 := newHoldWriter(rec2, true)
	hw2.alive = &keptAlive{proto: provider.Chat, at: time.Now().Add(-time.Hour), forwardID: "54321"}
	hw2.mu.Lock()
	hw2.keepAlive()
	hw2.mu.Unlock()
	if got := rec2.Header().Get(forwardIDHeader); got != "54321" {
		t.Fatalf("pauseAlive keepAlive %s=%q, want 54321", forwardIDHeader, got)
	}
}
