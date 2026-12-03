package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

func TestFreeCreditImmunitySeparatesWalletAndModelWindow(t *testing.T) {
	fresh(t)
	now := time.Now()
	end := now.Add(time.Hour)
	zero := 0.0
	wallet := provider.Limit{Name: "Total credits", Unit: "credits", Balance: &zero, Used: 100, Resets: end}
	byUser := map[string]provider.Allowance{"ordinary": {wallet}, "workbuddy": {wallet}}
	saved := allowances
	allowances = func(string) map[string]provider.Allowance { return byUser }
	t.Cleanup(func() { allowances = saved })
	free := func(id, user string) candidate {
		p := provider.PluginAccountForTest(id, id, user)
		p.Account.User, p.Account.Plan = user, "Free"
		return candidate{p: p, model: "free", rest: id}
	}
	ordinary, workbuddy := free("ordinary", "ordinary"), free("workbuddy", "workbuddy")
	// A vendor-declared zero-rate model and a credit model on the same plan
	// should see different windows. WorkBuddy retains the shared gate.
	for _, tt := range []struct {
		c               candidate
		free, exhausted bool
	}{
		{ordinary, true, false}, {ordinary, false, true}, {workbuddy, true, true},
	} {
		a := tt.c.modelAllowance(provider.Allowance{wallet}, tt.free)
		left, known := a.CreditBalance(tt.c.model, now)
		used, _ := a.For(tt.c.model, now)
		if (known && left == 0) != tt.exhausted || (used == 100) != tt.exhausted {
			t.Errorf("%s free=%v: balance %v known %v, used %v", tt.c.rest, tt.free, left, known, used)
		}
	}
	byUser["workbuddy"] = provider.Allowance{wallet}
	if r, held := workbuddy.creditHold(now); !held || r.Status != http.StatusPaymentRequired {
		t.Fatalf("WorkBuddy wallet sent upstream: %+v, held %v", r, held)
	}
	a := ordinary.modelAllowance(provider.Allowance{wallet, {Model: "free", Unit: "tokens", Used: 100, Resets: end}}, true)
	if actual := a.Full("free", 100, now); !actual.Equal(end) || !a.Full("paid", 100, now).IsZero() {
		t.Fatalf("model-specific quota was lost or leaked: %v", a)
	}
}

func TestCooldown402And403DurableBranches(t *testing.T) {
	fresh(t)
	s := New()
	key := keyedOpenAI(t)
	wb := candidate{p: provider.PluginAccountForTest("workbuddy", "workbuddy", "workbuddy"), model: "flash", rest: "workbuddy"}
	plain := candidate{p: provider.Provider{ID: "plain", Key: "key"}, model: "m", rest: "plain"}
	now := time.Now()
	for _, tt := range []struct {
		c       candidate
		status  int
		body    string
		headers http.Header
		durable bool
	}{
		{key, 402, openAICreditsGone, nil, true},
		{wb, 403, provider.WBRestrictedHint, nil, true},
		{plain, 402, openRouterInFlight, http.Header{"Retry-After": {"30"}}, false},
		{plain, 402, openRouterAfford, nil, false},
		{plain, 403, `{"error":{"message":"Forbidden"}}`, nil, false},
	} {
		s.Unrest(tt.c.restKey())
		r := s.restAfter(tt.c, tt.status, tt.headers, []byte(tt.body))
		if tt.durable && (r.DurableAt.IsZero() || r.Until.Before(now.Add(12*time.Hour))) ||
			!tt.durable && (!r.DurableAt.IsZero() || r.Until.After(now.Add(time.Hour))) {
			t.Errorf("HTTP %d %s: %+v, durable want %v", tt.status, tt.body, r, tt.durable)
		}
	}
	restartRests()
	for _, c := range []candidate{key, wb} {
		if _, ok := c.creditHold(time.Now()); !ok {
			t.Errorf("lost durable rest for %s after restart", c.rest)
		}
	}
	if r, ok := restingOf(plain); ok {
		t.Errorf("temporary rest survived restart: %+v", r)
	}
}

func TestCooldownClearsOnlyAfterPositiveCheckin(t *testing.T) {
	fresh(t)
	s := New()
	p := provider.PluginAccountForTest("workbuddy", "workbuddy", "workbuddy")
	c := candidate{p: p, model: "flash", rest: "workbuddy"}
	r := s.restAfter(c, 402, nil, []byte(openAICreditsGone))
	ag, user := p.Account.UsageAgent(), p.Account.User
	zero, positive := 0.0, 5.0
	liftReplenished(ag, user, provider.Allowance{{Balance: &positive}}, r.DurableAt)
	liftReplenished(ag, user, provider.Allowance{{Balance: &zero}}, r.DurableAt.Add(time.Second))
	if _, ok := restingOf(c); !ok {
		t.Fatal("stale or empty check-in cleared the rest")
	}
	liftReplenished(ag, user, provider.Allowance{{Balance: &positive}}, r.DurableAt.Add(time.Second))
	restartRests()
	if _, ok := restingOf(c); ok {
		t.Fatal("positive check-in did not durably clear the rest")
	}
}

func TestFreeCreditImmunityGatewayNeverSendsToEmptyWallet(t *testing.T) {
	fresh(t)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, req)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"chatcmpl-1","object":"chat.completion","model":"free-one","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}`)
	}))
	defer up.Close()
	p := provider.Provider{ID: "wallet", Name: "Wallet", Chat: up.URL + "/v1", Key: "test-key"}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	path := catalog.LivePath(p.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"models":[{"id":"free-one","free":true},{"id":"paid-one","cost":{"input":1,"output":2}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog.Reset()
	zero := 0.0
	old := keyAllowance
	keyAllowance = func(p provider.Provider) (provider.Allowance, bool) {
		if p.ID == "wallet" {
			return provider.Allowance{{Balance: &zero, Unit: "credits", Used: 100}}, true
		}
		return nil, false
	}
	t.Cleanup(func() { keyAllowance = old })
	s := New()
	ask := func(model string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
			strings.NewReader(`{"model":"wallet/`+model+`","messages":[{"role":"user","content":"hello"}]}`)))
		return rec
	}
	if rec := ask("paid-one"); rec.Code != 402 || calls.Load() != 0 {
		t.Fatalf("zero wallet: status %d, vendor calls %d: %s", rec.Code, calls.Load(), rec.Body.String())
	}
	if rec := ask("free-one"); rec.Code != 200 || calls.Load() != 1 {
		t.Fatalf("free model: status %d, vendor calls %d: %s", rec.Code, calls.Load(), rec.Body.String())
	}
}
