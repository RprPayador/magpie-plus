package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
)

func TestChatWholePromptBoundsDelayedCacheCounts(t *testing.T) {
	var first, last cUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":1200,"cached_tokens":38000,"prompt_tokens_details":{"cache_write_tokens":200},"credit":1.1,"credit_multiplier":0.11,"magpie_deferred":{"prompt_tokens":100,"cached_tokens":900,"cache_write_tokens":120}}`), &first); err != nil {
		t.Fatal(err)
	}
	last.PromptTokens = 100
	var p promptCount
	var total Usage
	total.add(first.streamed(&p))
	if total.Input != 0 || total.CacheWrite != 200 || total.CacheRead != 1000 || total.prompt() != 1200 {
		t.Fatalf("cumulative cache escaped current prompt: %+v", total)
	}
	if d := total.Deferred; d == nil || d.prompt() != 100 || d.CacheWrite != 100 || d.CacheRead != 0 {
		t.Fatalf("deferred split = %+v", d)
	}
	total.add(last.streamed(&p))
	if total.prompt() != 100 || total.CacheWrite != 100 || total.CacheRead != 0 ||
		total.CreditCharged == nil || *total.CreditCharged != 1.1 || total.CreditMultiplier != .11 {
		t.Fatalf("stream lost corrected prompt or credit receipt: %+v", total)
	}
}

func TestCreditMultiplierAcrossRelayProtocols(t *testing.T) {
	var wire rUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":150,"output_tokens":2,"input_tokens_details":{"cached_tokens":400,"cache_write_tokens":40},"credit_charged":2.8,"credit_multiplier":0.7}`), &wire); err != nil {
		t.Fatal(err)
	}
	u := wire.usage()
	if u.prompt() != 150 || u.CacheWrite != 40 || u.CacheRead != 110 {
		t.Fatalf("Responses prompt = %+v", u)
	}
	u = Usage{Input: 6000, Output: 20, cacheUnknown: true, Credits: u.Credits, CreditMultiplier: u.CreditMultiplier,
		CreditMultiplierSource: u.CreditMultiplierSource, relayMetadata: true}
	for _, tc := range []struct {
		encoded any
		decode  func([]byte) Usage
	}{
		{u.chat(), func(b []byte) Usage { var v cUsage; _ = json.Unmarshal(b, &v); return v.usage() }},
		{u.anthropic(), func(b []byte) Usage { var v aUsage; _ = json.Unmarshal(b, &v); return v.usage() }},
		{u.responses(), func(b []byte) Usage { var v rUsage; _ = json.Unmarshal(b, &v); return v.usage() }},
	} {
		b, _ := json.Marshal(tc.encoded)
		got := tc.decode(b)
		if got.CreditCharged == nil || *got.CreditCharged != 2.8 || got.CreditMultiplier != .7 ||
			got.CreditMultiplierSource != "receipt" || !got.cacheNotCounted() {
			t.Fatalf("credit metadata round trip through %s: %+v", b, got)
		}
	}
	var a aUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":100,"input_tokens":99,"cache_read_input_tokens":1000,"cache_creation_input_tokens":200}`), &a); err != nil {
		t.Fatal(err)
	}
	if got := a.usage(); got.prompt() != 100 || got.CacheWrite != 100 || got.CacheRead != 0 {
		t.Fatalf("whole Messages prompt = %+v", got)
	}
}

func TestCreditMultiplierForwardedAttributionUsesRemoteHeaders(t *testing.T) {
	h := http.Header{}
	stampForward(h, provider.Provider{ID: "trae-cn"}, 12345)
	remote := provider.Provider{ID: "office", Preset: provider.RemoteMagpiePreset}
	if got := tierThere(remote, h, nil); got.Get(forwardIDHeader) != "12345" || got.Get(supplierHeader) != "trae-cn" {
		t.Fatalf("remote attribution = %v", got)
	}
	if got := tierThere(provider.Provider{ID: "vendor"}, h, nil); got.Get(forwardIDHeader) != "" || got.Get(supplierHeader) != "" {
		t.Fatalf("accepted relay headers from a vendor: %v", got)
	}
}

func TestCreditMultiplierAndSupplierSurviveForwardedTranslation(t *testing.T) {
	vendor := strings.Replace(traeStream, `"magpie_cache_unknown":true`, `"magpie_cache_unknown":true,"credit":2.5,"credit_multiplier":0.5`, 1)
	setup(t, provider.Chat, &fake{reply: vendor})
	remote := httptest.NewServer(New().Handler())
	t.Cleanup(remote.Close)
	id, err := provider.Add(provider.Provider{ID: "office", Name: "Office", Preset: provider.RemoteMagpiePreset,
		Chat: strings.TrimPrefix(remote.URL, "http://")})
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
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"office/fake/m1","input":"hi","stream":true}`))
	r.Header.Set("User-Agent", "codex_cli_rs/0.1")
	w := httptest.NewRecorder()
	New().Handler().ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"response.completed"`) {
		t.Fatalf("forwarded request: %d %s", w.Code, w.Body.String())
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
	for _, r := range []usage.Record{serving, origin} {
		if r.CreditCharged == nil || *r.CreditCharged != 2.5 || r.CreditMultiplier != .5 || !r.CacheUnknown {
			t.Fatalf("forwarded usage lost the receipt: %+v", r)
		}
	}
	if serving.ViaComputer == "" || serving.ForwardID == "" || origin.ForwardID != serving.ForwardID || origin.Upstream != "fake" {
		t.Fatalf("gateway IDs or supplier missing: origin %+v, serving %+v", origin, serving)
	}
}
