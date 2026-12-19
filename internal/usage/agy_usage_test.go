package usage

import (
	"slices"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

func TestFamilyAgyAmbiguousOverlap(t *testing.T) {
	at := time.Now()
	const model = "gemini-4-neon"
	gateway := Record{Time: at, RouteID: 1, Model: "alias", Served: model + "-xhigh", Input: 100, Output: 20, CacheRead: 40}
	native := sessions.Call{Time: at, Millis: 500, Model: model, Tokens: sessions.Tokens{Input: 100, Output: 20, CacheRead: 40}}
	for _, test := range []struct {
		name                          string
		gateways, calls, want, marked int
		change                        func([]Record, []sessions.Call)
	}{
		{"one each", 1, 1, 1, 1, nil},
		{"no identifiers", 2, 1, 1, 1, func(rows []Record, calls []sessions.Call) { rows[0].RouteID, rows[1].RouteID = 0, 0 }},
		{"anonymous gateway alone", 1, 0, 0, 0, func(rows []Record, calls []sessions.Call) { rows[0].RouteID = 0 }},
		{"two native", 1, 2, 2, 2, nil},
		{"two routed", 2, 1, 2, 2, nil},
		{"concurrent", 3, 3, 3, 3, nil},
		{"different model", 1, 1, 2, 0, func(rows []Record, calls []sessions.Call) { rows[0].Served = "gemini-4-argon" }},
		{"different usage", 1, 1, 2, 0, func(rows []Record, calls []sessions.Call) { calls[0].Output++ }},
		{"end outside step", 1, 1, 2, 0, func(rows []Record, calls []sessions.Call) { rows[0].Millis = 2501 }},
		{"end on boundary", 1, 1, 1, 1, func(rows []Record, calls []sessions.Call) { rows[0].Millis = 2500 }},
		{"alternate cache split", 2, 1, 2, 2, func(rows []Record, calls []sessions.Call) { rows[0].Input -= rows[0].CacheRead }},
		{"independent clusters", 3, 3, 4, 4, func(rows []Record, calls []sessions.Call) {
			rows[0].Time = at.Add(time.Hour)
			calls[0].Time, calls[1].Time = rows[0].Time, rows[0].Time
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows := slices.Repeat([]Record{gateway}, test.gateways)
			calls := slices.Repeat([]sessions.Call{native}, test.calls)
			if test.change != nil {
				test.change(rows, calls)
			}
			for range 2 {
				count, marked := 0, 0
				visitAgyCandidates(rows, calls, func(call Record, overlap bool) {
					count++
					if overlap {
						marked++
					}
				})
				if count != test.want || marked != test.marked {
					t.Fatalf("counted %d, marked %d", count, marked)
				}
				slices.Reverse(rows)
				slices.Reverse(calls)
			}
		})
	}
}

func TestFamilyAgyPriceSplit(t *testing.T) {
	price := catalog.Price{Input: 3, Output: 15, CacheRead: .3, CacheWrite: 3.75, CacheWrite1h: 6,
		Tiers: []catalog.Tier{{Above: 200000, Input: 6, Output: 22.5, CacheRead: .6, CacheWrite: 7.5, CacheWrite1h: 12}}}
	call := Record{Input: 100000, Output: 20000, Reasoning: 5000, CacheRead: 100000, CacheWrite: 20000, CacheWrite1h: 10000}
	split := agyCost(call, &price)
	if split.Unpriced || !near(split.Input, .6) || !near(split.Output, .45) || !near(split.Cache, .255) ||
		!near(split.Input+split.Output+split.Cache, call.CostAt(price)) {
		t.Fatalf("wrong API tier or duplicate cache/reasoning %+v", split)
	}
	call = Record{Input: 80000, Output: 5000, CacheUnknown: true}
	split = agyCost(call, &price)
	if split.Unpriced || split.Cache <= 0 || !near(split.Input+split.Output+split.Cache, call.CostAt(price)) {
		t.Fatalf("cache estimate differs from ledger %+v", split)
	}
	if !agyCost(call, nil).Unpriced || !agyCost(Record{Input: 10, CacheRead: 2}, &catalog.Price{Input: 1}).Unpriced {
		t.Fatal("missing price counted as free")
	}
}

func TestFamilyAgyAccounts(t *testing.T) {
	holdsHome(t)
	now := time.Now().Truncate(time.Second)
	read := now.Add(-time.Minute)
	end := now.Add(2 * time.Hour)
	prev := now.Add(-time.Hour)
	const model = "claude-sonnet-4-6"
	const providerID = "agy-cli-plugin"
	card := func(user string) provider.SubscriptionQuota {
		return provider.SubscriptionQuota{Provider: providerID, User: user, ReadAt: &read, Windows: []provider.QuotaWindow{
			{Name: "5 hours", Used: 25, ResetsAt: &end},
			{Name: "5 hours", Used: 0, ResetsAt: &end},
			{Name: "Weekly", Pool: "Claude", Used: 25, ResetsAt: &end},
			{Name: "Model", Pool: "Claude", Model: model, Family: "Claude"},
			{Name: "Model", Pool: "Claude", Model: "claude-opus-4-7", Family: "Claude"},
			{Name: "5 hours", Used: 25, ResetsAt: &prev},
		}}
	}
	cards := []provider.SubscriptionQuota{card("member1"), card("member2"), card("MEMBER1")}
	original := LogCalls
	t.Cleanup(func() { LogCalls = original })
	native := sessions.Call{Agent: "agy", Time: prev, RequestID: "paired", Model: model, Tokens: sessions.Tokens{Input: 100000}}
	logs := []sessions.Call{native}
	LogCalls = func(time.Time) []sessions.Call { return logs }
	base := Record{Time: prev, Agent: "agy", ClientIP: "127.0.0.1", RequestID: "paired", Provider: providerID, ProviderAccount: "member1", Model: model, Input: 100000, Status: 200}
	Append(base)
	Append(base)
	copy := base
	copy.ResponseID = "paired-response"
	Append(copy)
	copy.RequestID, copy.RouteID = "", 5000
	Append(copy)
	copy.ResponseID = ""
	Append(copy)
	for index, change := range []func(*Record){
		func(row *Record) { row.Agent = "orchestrator"; row.Subagent = "child"; row.Served = "claude-opus-4-7" },
		func(row *Record) { row.ProviderAccount = "member2" },
		func(row *Record) { row.ProviderAccount = ""; row.Host = "local as member1" },
		func(row *Record) { row.Provider = "other" },
		func(row *Record) { row.HandedOn = true },
		func(row *Record) { row.Via = "remote" },
		func(row *Record) { row.Device = "remote" },
		func(row *Record) { row.ClientIP = "192.0.2.3" },
		func(row *Record) { row.ClientIP = "" },
		func(row *Record) { row.Source = SourceReported },
		func(row *Record) { row.Host = "local as member2" },
		func(row *Record) { row.RequestID = "conflicting" },
		func(row *Record) { row.RequestID = "conflicting"; row.ProviderAccount = "member2" },
	} {
		row := base
		row.RequestID = ""
		row.RouteID = int64(index + 1)
		change(&row)
		Append(row)
	}
	costs, accounts := OwnAgyUsage(now.Add(-10*24*time.Hour), now, cards, "member1")
	if len(costs) != 2 || len(accounts) != 1 {
		t.Fatalf("got %d calls and %d accounts", len(costs), len(accounts))
	}
	var total float64
	for _, cost := range costs {
		if cost.Pool != "Claude" {
			t.Fatal("wrong pool")
		}
		total += cost.Input
	}
	if !near(total, .8) {
		t.Fatalf("served model not priced correctly: %g", total)
	}
	logs = append(logs, sessions.Call{Agent: "antigravity", Time: prev, Model: model, Tokens: sessions.Tokens{Input: 12345}})
	costs, accounts = OwnAgyUsage(now.Add(-10*24*time.Hour), now, cards, "member1")
	if len(costs) != 2 || len(accounts) != 1 {
		t.Fatal("unattributed native usage must stay local")
	}
}
