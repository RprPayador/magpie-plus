package routes

import (
	"slices"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

func TestStackGrammarAndRegistration(t *testing.T) {
	const mode = "free+expiring+credit-cheap+rotate"
	if Served(mode) {
		t.Fatal("stack is served before Rotation registers it")
	}
	stop := RegisterStacks()
	t.Cleanup(stop)
	for _, valid := range []string{mode, "free+free-cheap", "expiring+ordered", "credit-cheap+weighted", "free+small", "free+free-expiring"} {
		if !Served(valid) || !provider.GroupRouting(valid) || !UsesRotation(valid) {
			t.Errorf("valid stack %q is unavailable", valid)
		}
	}
	for _, invalid := range []string{"+", "rotate+free", "free++fast", "free+free", "+free", "free+", "free+manual", "free+weighted+fast", "free+unknown"} {
		if Served(invalid) || provider.GroupRouting(invalid) || UsesRotation(invalid) {
			t.Errorf("accepted malformed stack %q", invalid)
		}
	}
	stop()
	if Served(mode) || !Served("") {
		t.Fatal("disabling Rotation should leave Quota first available")
	}
}

func TestStackBandsAreLocalToEachPreviousTier(t *testing.T) {
	tests := []struct {
		mode               string
		high, other, lower Seat
	}{
		{"free+fast+rotate", Seat{Free: true, TTFT: 108}, Seat{Free: true, TTFT: 112}, Seat{TTFT: 100}},
		{"expiring+credit-cheap+rotate", Seat{EffectivePriced: true, EffectiveCost: 1.04}, Seat{EffectivePriced: true, EffectiveCost: 1.08}, Seat{EffectivePriced: true, EffectiveCost: 1}},
		{"free+pace+rotate", Seat{Free: true, Pace: 100}, Seat{Free: true, Pace: 95}, Seat{Pace: 108}},
	}
	now := time.Now()
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			rules, _ := provider.RoutingRules(tt.mode)
			st := stackStrategy(rules)
			tt.high.Key, tt.other.Key, tt.lower.Key = "first", "second", "lower"
			tt.high.Lapse, tt.other.Lapse = now.Add(time.Hour), now.Add(2*time.Hour)
			seats := []Seat{tt.lower, tt.high, tt.other}
			for _, want := range [][]int{{1, 2, 0}, {2, 1, 0}, {1, 2, 0}} {
				got, decision := ApplyAt(st, t.Name(), seats, now)
				if !slices.Equal(got, want) || decision != provider.Rotate {
					t.Fatalf("order=%v rule=%q, want %v from rotate", got, decision, want)
				}
			}
		})
	}
}

func TestStackDecisivePriority(t *testing.T) {
	rules, ok := provider.RoutingRules("free+usage+order")
	if !ok {
		t.Fatal("valid stack rejected")
	}
	seats := []Seat{
		{Key: "paid", Known: true},
		{Key: "busy", Free: true, Known: true, Used: 60},
		{Key: "ready", Free: true, Known: true, Used: 10},
		{Key: "blocked", Free: true, Known: true, Spent: true},
	}
	for _, want := range []struct {
		order []int
		rule  string
	}{{[]int{2, 1, 0, 3}, "usage"}, {[]int{1, 0, 2, 3}, "free"}} {
		order, decision := ApplyAt(stackStrategy(rules), t.Name(), seats, time.Now())
		if !slices.Equal(order, want.order) || decision != want.rule {
			t.Fatalf("order=%v rule=%q, want %v %q", order, decision, want.order, want.rule)
		}
		seats[2].Resting = true
	}
}

func TestStackExpiryBoundariesAndEffectiveCost(t *testing.T) {
	now := time.Unix(1000000, 0)
	for _, tt := range []struct {
		after time.Duration
		tier  int
	}{
		{-time.Second, 4}, {0, 4}, {time.Nanosecond, 0}, {24 * time.Hour, 0}, {24*time.Hour + 1, 1},
		{7 * 24 * time.Hour, 1}, {7*24*time.Hour + 1, 2}, {30 * 24 * time.Hour, 2}, {30*24*time.Hour + 1, 3},
		{365 * 24 * time.Hour, 3}, {365*24*time.Hour + 1, 4},
	} {
		if got := ExpiryTier(Seat{Lapse: now.Add(tt.after)}, now); got != tt.tier {
			t.Errorf("expiry in %v tier %d, want %d", tt.after, got, tt.tier)
		}
	}
	seats := []Seat{
		{FreePlan: true, Lapse: now.Add(-time.Hour), EffectivePriced: true, EffectiveCost: .001},
		{Soon: []time.Time{now, now.Add(time.Hour)}, EffectivePriced: true, EffectiveCost: .25},
		{Lapse: now.Add(20 * time.Hour), EffectivePriced: true, EffectiveCost: .1},
		{Lapse: now.Add(2 * time.Hour)},
		{Spent: true, Free: true},
	}
	rules, _ := provider.RoutingRules("free+expiring+credit-cheap")
	got, rule := ApplyAt(stackStrategy(rules), t.Name(), seats, now)
	if want := []int{2, 1, 3, 0, 4}; !slices.Equal(got, want) || rule != provider.StackCreditCheap {
		t.Fatalf("order=%v rule=%q, want %v from credit-cheap", got, rule, want)
	}
}
