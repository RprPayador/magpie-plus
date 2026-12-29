//go:build windows

package main

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixture(test *testing.T, path string, value any) {
	test.Helper()
	text, ok := value.(string)
	if !ok {
		data, err := json.Marshal(value)
		if err != nil {
			test.Fatal(err)
		}
		text = string(data)
	}
	if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte(text), 0600) != nil {
		test.Fatal("fixture write")
	}
}

func testPaths(test *testing.T) paths {
	test.Helper()
	test.Setenv("ORCA_USER_DATA", "")
	test.Setenv("ORCA_USER_DATA_PATH", "")
	test.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	test.Setenv("T3CODE_HOME", "")
	return paths{home: test.TempDir(), config: test.TempDir(), cache: test.TempDir(), roaming: test.TempDir(), data: test.TempDir(), folder: test.TempDir()}
}

func makeStep(test *testing.T, dir, id string, at time.Time) {
	test.Helper()
	folder := filepath.Join(dir, "conversations")
	if err := os.MkdirAll(folder, 0700); err != nil {
		test.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(folder, "test.db"))
	if err != nil {
		test.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		test.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			test.Fatal(err)
		}
	}
	field := func(num int, raw []byte) []byte {
		tag := binary.AppendUvarint(nil, uint64(num<<3|2))
		return append(binary.AppendUvarint(tag, uint64(len(raw))), raw...)
	}
	exec("CREATE TABLE steps(idx INTEGER PRIMARY KEY,metadata BLOB)")
	exec("CREATE TABLE gen_metadata(idx INTEGER PRIMARY KEY,data BLOB)")
	exec("INSERT INTO gen_metadata VALUES(0,?)", field(1, field(19, []byte("gemini-4-neon-d"))))
	counts := binary.AppendUvarint([]byte{16}, 100000)
	counts = binary.AppendUvarint(append(counts, 24), 30000)
	counts = binary.AppendUvarint(append(counts, 40), 1000000)
	counts = append(counts, field(11, []byte(id))...)
	raw := field(1, binary.AppendUvarint([]byte{8}, uint64(at.Unix())))
	raw = append(raw, field(8, binary.AppendUvarint([]byte{8}, uint64(at.Unix()+1)))...)
	raw = append(raw, field(9, counts)...)
	raw = append(raw, field(20, []byte{16, 1})...)
	exec("INSERT INTO steps VALUES(1,?)", raw)
	exec("INSERT INTO steps VALUES(2,?)", raw)
}

const prefix = "I1212 09:05:22.330498   7340 "
const endpointLog = "http_helpers.go:92] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: trace-id ResponseID: "
const authentication = prefix + "server_oauth.go:215] applyAuthResult: email=" + account + ", authMethod=consumer, quotaProject=\r\n"

func TestVerifiedCLIAndOrca(test *testing.T) {
	dirs := testPaths(test)
	now := time.Now().Truncate(time.Second)
	at := now.Add(-10 * time.Minute)
	grant := testPermit(now)
	member := membership{Scope: scope{CLI: true}, redemption: redemption{Permit: grant}}
	slot := filepath.Join(dirs.roaming, "orca", "agy-sessions")
	for index, dir := range []string{filepath.Join(dirs.home, ".gemini", "antigravity-cli"), filepath.Join(slot, "first"), filepath.Join(slot, "second"), filepath.Join(slot, "private")} {
		name := "acp-server-20261212_090522-7340.log"
		if index == 0 {
			name = "cli-20261212_090522.log"
		}
		id := []string{"response-terminal", "response-first", "response-second", "response-private"}[index]
		log := authentication + prefix + endpointLog + id + "\r\n"
		if index == 0 {
			log = authentication + strings.Replace(prefix, "7340", "1855", 1) + endpointLog + id + "\r\n"
		}
		if index == 3 {
			log = strings.Replace(log, account, "b@example.invalid", 1)
		}
		fixture(test, filepath.Join(dir, "log", name), log)
		makeStep(test, dir, id, at)
	}
	fixture(test, filepath.Join(dirs.cache, "models.json"), `{"google":{"models":{"gemini-4-neon":{"cost":{"input":3,"output":15,"cache_read":0.15}}}}}`)
	var card cachedCard
	card.At = now.Add(-time.Minute)
	card.Quota.Provider, card.Quota.User = "agy-cli", account
	used := 100.0
	card.Quota.Windows = []quotaLine{{Name: "7 days", Pool: "Gemini", Used: &used, ResetsAt: now.Add(3 * 24 * time.Hour)}, {Family: "Gemini", Pool: "Gemini"}}
	card.Spans = []span{{Span: 7 * 24 * time.Hour}, {Model: "gemini-4-neon-high"}}
	save := func() {
		fixture(test, filepath.Join(dirs.config, "quotas.json"), map[string]cachedCard{"agy-cli/" + account: card})
	}
	save()
	verify := func(want float64) {
		test.Helper()
		report, err := dirs.collect(test.Context(), member, account, nil, nil, now)
		if err != nil || len(report.Windows) != 1 {
			test.Fatalf("missing verified weekly snapshot: %v", err)
		}
		line := report.Windows[0]
		if math.Abs(line.total()-want) > 1e-8 || line.Used != 100 || !line.Incomplete || line.Unpriced != 0 || line.Read != card.At.UnixMilli() || line.Reset != card.Quota.Windows[0].ResetsAt.UnixMilli() || line.AtRead != line.total() {
			test.Fatalf("wrong weekly totals: %+v", line)
		}
		if len(line.Models) != 1 || line.Models[0].Model != "gemini-4-neon" {
			test.Fatalf("missing model breakdown: %+v", line.Models)
		}
		raw, _ := json.Marshal(report)
		for _, forbidden := range []string{"@", "response-", `"pid"`, "token", "private", "example.invalid", "server_oauth", "GOOGLE"} {
			if strings.Contains(string(raw), forbidden) {
				test.Fatalf("payload contains %q", forbidden)
			}
		}
	}
	verify(2.70)
	member.Scope.Gateway = true
	row := transaction{call: call{At: at, ID: "response-terminal", Model: "gemini-4-neon", tokens: tokens{Input: 100000, Output: 30000, Read: 1000000}}, ClientIP: "127.0.0.1", Status: 200, Provider: "agy-cli", ProviderAccount: account}
	data, _ := json.Marshal(row)
	fixture(test, filepath.Join(dirs.config, "usage.jsonl"), string(data)+"\n"+string(data)+"\n")
	verify(2.70)
	row.ProviderAccount = "b@example.invalid"
	fixture(test, filepath.Join(dirs.config, "usage.jsonl"), row)
	verify(1.80)
	// Repeated same-account applyAuthResult: (e.g. OAuth token refresh) must be accepted.
	fixture(test, filepath.Join(slot, "second", "log", "acp-server-20261212_090522-7340.log"), authentication+prefix+endpointLog+"response-second\n"+authentication)
	verify(1.80)
	// Foreign-account applyAuthResult: must trigger authConflict and evict response-second.
	foreignAuth := strings.Replace(authentication, account, "b@example.invalid", 1)
	fixture(test, filepath.Join(slot, "second", "log", "acp-server-20261212_090522-7340.log"), authentication+prefix+endpointLog+"response-second\n"+foreignAuth)
	verify(.90)
	member.Scope.CLI = false
	if _, err := dirs.collect(test.Context(), member, account, nil, nil, now); err != noEvidence {
		test.Fatal("unverified or out-of-scope charge")
	}
	member.Scope.CLI = true
	card.Quota.From = "remote"
	save()
	if _, err := dirs.collect(test.Context(), member, account, nil, nil, now); err != noQuota {
		test.Fatal("remote quota accepted")
	}
	card.Quota.From = ""
	card.At = time.UnixMilli(grant.From - 1)
	save()
	if _, err := dirs.collect(test.Context(), member, account, nil, nil, now); err != noQuota {
		test.Fatal("stale quota accepted")
	}
}

func TestLogOwnership(test *testing.T) {
	owned := prefix + endpointLog + "response-member-1\n"
	path := filepath.Join(test.TempDir(), "cli.log")

	// Repeated same-account applyAuthResult: must be accepted with no authConflict.
	fixture(test, path, authentication+owned+authentication)
	if ids, valid, conflict := scanCLILog(path, account); !valid || conflict || len(ids) != 1 || ids[0] != "response-member-1" {
		test.Fatalf("repeated same-account auth rejected: ids=%v valid=%v conflict=%v", ids, valid, conflict)
	}

	// Explicit foreign / non-consumer / quotaProject conflicts must set authConflict=true.
	for _, text := range []string{
		strings.Replace(authentication, "quotaProject=", "quotaProject=x", 1) + owned,
		strings.Replace(authentication, "authMethod=consumer", "authMethod=enterprise", 1) + owned,
		strings.Replace(authentication, account, "b@example.invalid", 1) + owned,
		authentication + owned + strings.Replace(authentication, account, "b@example.invalid", 1),
	} {
		fixture(test, path, text)
		if ids, valid, conflict := scanCLILog(path, account); valid || !conflict || len(ids) == 0 {
			test.Fatalf("expected explicit authConflict rejection, got ids=%v valid=%v conflict=%v", ids, valid, conflict)
		}
	}

	// Unauthenticated, invalid URL, or unterminated EOF lines must be rejected without authConflict.
	for _, text := range []string{owned, owned + authentication,
		authentication + strings.Replace(owned, ".googleapis.com", ".googleapis.com.invalid", 1),
		authentication + owned + "partial"} {
		fixture(test, path, text)
		if ids, valid, conflict := scanCLILog(path, account); (valid && len(ids) > 0) || conflict {
			test.Fatalf("unverified log response mishandled: ids=%v valid=%v conflict=%v", ids, valid, conflict)
		}
	}
}

func TestAuthorizationAndPoolBoundaries(test *testing.T) {
	dirs := testPaths(test)
	now := time.Now().Truncate(time.Second)
	grant := testPermit(now)
	grant.FullLedger = true
	member := membership{Scope: scope{Gateway: true}, redemption: redemption{Permit: grant}}
	start := now.Add(-30 * time.Minute)
	read := now.Add(-15 * time.Minute)
	pool := reading{Pool: "Gemini", Reset: start.UnixMilli() + week, Read: read.UnixMilli(), Models: []string{"gemini-4-neon"}, Used: 100}
	fixture(test, filepath.Join(dirs.cache, "models.json"), `{"google":{"models":{"gemini-4-neon":{"cost":{"input":1}}}}}`)
	row := transaction{call: call{Model: "gemini-4-neon", tokens: tokens{Input: 1000000}}, ClientIP: "127.0.0.1", Status: 200, Provider: "agy-cli", ProviderAccount: account}
	var records strings.Builder
	for index, at := range []time.Time{time.UnixMilli(grant.From - 1), start.Add(-time.Millisecond), start, read, now, now.Add(time.Millisecond)} {
		row.Route = int64(index + 1)
		row.At = at
		if err := json.NewEncoder(&records).Encode(row); err != nil {
			test.Fatal(err)
		}
	}
	fixture(test, filepath.Join(dirs.config, "usage.jsonl"), records.String())
	collect := func(pools ...reading) (snapshot, error) {
		return dirs.collect(test.Context(), member, account, pools, nil, now)
	}
	report, err := collect(pool)
	if err != nil || len(report.Windows) != 1 {
		test.Fatalf("expected exactly one verified pool, got %v", err)
	}
	line := report.Windows[0]
	if line.Input != 3 || line.AtRead != 2 || line.Last != now.UnixMilli() || line.Incomplete || line.Used != 100 {
		test.Fatalf("incorrect cutoff or extrapolation risk: %+v", line)
	}
	member.Permit.From = start.UnixMilli() + 1
	report, err = collect(pool)
	if err != nil || len(report.Windows) != 1 || report.Windows[0].Input != 2 || report.Windows[0].AtRead != 1 {
		test.Fatal("counted a transaction before authorization began")
	}
	ambiguous := pool
	ambiguous.Pool = "Second pool"
	if _, err := collect(pool, ambiguous); err != noEvidence {
		test.Fatal("assigned a transaction to an ambiguous pool")
	}
	conflict := pool
	conflict.Used = 0
	if _, err := collect(pool, conflict); err != noQuota {
		test.Fatal("accepted contradictory quota readings at the same instant")
	}
	pool.Reset = now.UnixMilli()
	if _, err := collect(pool); err != noQuota {
		test.Fatal("stale week was reused")
	}
}

func TestDesktopRequiresContinuousObservation(test *testing.T) {
	root := test.TempDir()
	var watch desktopWatch
	ledger := evidence{}
	start := time.Date(2026, 12, 31, 23, 59, 55, 0, time.Local)
	const active = "auth_status_telemetry.go:58] [auth-status] rpc=get_auth_status valid=true"
	var text string
	observe := func(seconds int, login, event string) {
		at := start.Add(time.Duration(seconds) * time.Second)
		text += "ERROR: logging before google.Init: I" + at.Format("0102 15:04:05.000000") + "   7340 " + event + "\n"
		fixture(test, filepath.Join(root, "app_storage.json"), map[string]string{"agy.onboarding.lastLoginUsername": login})
		fixture(test, filepath.Join(root, "logs", "language_server.log"), text)
		watch.sample(root, account, at.Add(time.Second), ledger)
	}
	observe(0, account, active)
	observe(4, account, endpointLog+"response-member")
	observe(6, "b@example.invalid", endpointLog+"response-private")
	observe(8, account, active)
	observe(11, account, endpointLog+"response-again")
	observe(22, account, endpointLog+"response-late")
	check := func(id string, seconds int) bool {
		at := start.Add(time.Duration(seconds) * time.Second)
		return ledger.accepts(call{ID: id, Began: at.Add(-time.Second), End: at.Add(time.Second)})
	}
	if !check("response-member", 4) || !check("response-again", 11) || check("response-private", 6) || check("response-late", 22) || check("response-member", 11) {
		test.Fatal("wrong desktop ownership interval")
	}
}

func TestWeeklyQuota(test *testing.T) {
	now := time.Now().Truncate(time.Second)
	at := now.UnixMilli()
	grant := testPermit(now)
	raw := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"displayName":"Gemini Models","description":"Models within this group: Gemini Neon, Gemini 3.8 Flash, Orchestrator (Neon)","buckets":[{"bucketId":"gemini-5h","remainingFraction":1},{"bucket_id":"gemini-weekly","window":"weekly","remaining_fraction":0,"reset_time":"` + now.Add(time.Hour).Format(time.RFC3339) + `"}]}]}}}`
	result := parseUsage([]byte(raw), account, grant, at)
	if len(result) != 1 || result[0].Used != 100 || result[0].Pool != "Gemini" ||
		!slices.Equal(result[0].Models, []string{"gemini-4-neon", "gemini-3.8-flash", "gemini-4-hydrogen"}) {
		test.Fatalf("spent week lost: %+v", result)
	}
	for _, change := range []string{strings.Replace(raw, `"remaining_fraction":0,`, "", 1), strings.Replace(raw, `"weekly"`, `"5h"`, 1), strings.Replace(raw, `"data":{`, `"data":{"email":"b@example.invalid",`, 1)} {
		if len(parseUsage([]byte(change), account, grant, at)) != 0 {
			test.Fatal("ambiguous quota read accepted")
		}
	}
	line := result[0]
	if line.current(grant, line.Reset) {
		test.Fatal("expired week rolled over")
	}
	left := 20.0
	line.Used = 50
	line.history([]point{{At: now.Add(-time.Minute), ResetsAt: time.UnixMilli(line.Reset), Left: &left}}, grant.From)
	if !line.Recovered {
		test.Fatal("refill forgotten")
	}
}

func TestOverlapAndPrices(test *testing.T) {
	now := time.Now()
	one := call{At: now, End: now.Add(time.Second), Model: "gemini-4-neon-high", tokens: tokens{Input: 100, Read: 40, Output: 20}}
	gatewayRow := transaction{call: one, Route: 1}
	gatewayRow.Input -= 40
	native := map[string]call{"one": one, "two": one}
	for count := 1; count <= 3; count++ {
		merged := mergeCalls(native, slices.Repeat([]transaction{gatewayRow}, count))
		if len(merged) != max(count, 2) || slices.ContainsFunc(merged, func(row call) bool { return !row.Overlap }) {
			test.Fatal("overlap counted twice or left unmarked")
		}
	}
	var bill amount
	bill.add(one, nil)
	if bill.Unpriced != 1 || bill.total() != 0 {
		test.Fatal("missing price became a zero charge")
	}
	if len(bill.Models) != 1 || bill.Models[0].Model != "gemini-4-neon" || bill.Models[0].Unpriced != 1 || bill.Models[0].total() != 0 {
		test.Fatalf("unpriced call lost model name: %+v", bill.Models)
	}
	one.Model = "gemini-4-carbon"
	bill.add(one, catalog{"gemini-4-carbon": {rate: rate{Input: 2, Read: .1, Output: 10}}})
	if math.Abs(bill.total()-.00202) > 1e-9 {
		test.Fatalf("missing native AGY carbon 2.5x price floor: got %v, want 0.00202", bill.total())
	}
	var argonBill amount
	argonCall := one
	argonCall.Model = "gemini-4-argon"
	argonBill.add(argonCall, catalog{"gemini-4-argon": {rate: rate{Input: 2, Read: .1, Output: 10}}})
	if math.Abs(argonBill.total()-.000808) > 1e-9 {
		test.Fatalf("argon floor changed unexpectedly: got %v, want 0.000808", argonBill.total())
	}
	bundled := loadPrices(test.TempDir())
	for _, variant := range []string{"gemini-4-carbon", "gemini-4-carbon-high", "gemini-4-carbon-treatment", "gemini-4-carbon-preview"} {
		r := bundled.forCall(call{Model: variant})
		if r.Input != 10 || r.Output != 50 || r.Read != 0.5 {
			test.Fatalf("bundled %q rate = %+v, want 10/50/0.5", variant, r)
		}
	}
	for _, variant := range []string{"gemini-4-helium", "gemini-helium", "gemini-4-helium-high", "gemini-4-hydrogen", "gemini-4-hydrogen-tiered-high"} {
		if r := bundled.forCall(call{Model: variant}); r.Input != 1.5 || r.Output != 7.5 || r.Read != 0.075 {
			test.Fatalf("bundled %q rate = %+v, want 1.5/7.5/0.075 (unchanged)", variant, r)
		}
	}
	if r := bundled.forCall(call{Model: "gemini-4-argon"}); r.Input != 4 || r.Output != 20 || r.Read != 0.2 {
		test.Fatalf("bundled gemini-4-argon rate = %+v, want 4/20/0.2", r)
	}
}

func TestBundledPricesNormalizationAndZeroCostProtection(test *testing.T) {
	cache := test.TempDir()
	// Zero-cost models.json entry must NOT wipe bundled gemini-helium price.
	fixture(test, filepath.Join(cache, "models.json"), `{"google":{"models":{"gemini-helium":{"cost":{}},"gemini-4-neon":{"cost":{"input":3,"output":15}}}}}`)
	prices := loadPrices(cache)
	for raw, wantFamily := range map[string]string{
		"gemini-4-hydrogen-tiered-high":      "gemini-4-hydrogen",
		"gemini-3.8-flash-tiered":            "gemini-3.8-flash",
		"gemini-4-argon-trial":               "gemini-4-argon",
		"gemini-helium-high":                 "gemini-4-helium",
		"gemini-pro-orchestrator-neon":       "gemini-4-neon",
		"gemini-pro-orchestrator":            "gemini-4-carbon",
		"gemini-flash-worker-agy-extra-high": "gemini-4-hydrogen",
		"claude-opus-5-6-high":               "claude-opus-5-6",
		"gpt-oss-120b-medium":                "gpt-oss-120b",
		"Gemini 4 Neon (XHigh)":              "gemini-4-neon",
		"gemini-4-neon-control":              "gemini-4-neon",
		"gemini-4-neon-control-high":         "gemini-4-neon",
		"gemini-4-neon-high-control":         "gemini-4-neon",
		"gemini-4-neon-tiered-control":       "gemini-4-neon",
		"gemini-4-neon-treatment-a":          "gemini-4-neon",
		"gemini-4-neon-variant-1":            "gemini-4-neon",
		"gemini-4-neon-control-v2":           "gemini-4-neon",
		"gemini-4-carbon-treatment":          "gemini-4-carbon",
		"gemini-4-helium-canary":             "gemini-4-helium",
		"gemini-4-hydrogen-baseline":         "gemini-4-hydrogen",
		"gemini-3.5-flash-lite":              "gemini-3.5-flash-lite",
		"gemini-3.5-flash-lite-control":      "gemini-3.5-flash-lite",
	} {
		if got := familyID(raw); got != wantFamily {
			test.Errorf("familyID(%q) = %q, want %q", raw, got, wantFamily)
		}
		var b amount
		_, ok := b.addPart(call{Model: raw, tokens: tokens{Input: 1000, Output: 500, Read: 2000}}, prices)
		if !ok || b.Unpriced != 0 || b.total() <= 0 {
			test.Errorf("expected %q priced via bundled catalog, got ok=%v bill=%+v", raw, ok, b)
		}
	}
	if got := familyID("gemini-2.0-pro-exp-02-05"); got != "gemini-2.0-pro-exp-02-05" {
		test.Errorf("familyID(gemini-2.0-pro-exp-02-05) = %q, want exact key preserved", got)
	}
	var unknown amount
	_, ok := unknown.addPart(call{Model: "gemini-brand-new-unknown", tokens: tokens{Input: 1000, Output: 500}}, prices)
	if ok || unknown.Unpriced != 1 || len(unknown.Models) != 1 || unknown.Models[0].Model != "gemini-brand-new-unknown" || unknown.Models[0].Unpriced != 1 {
		test.Fatalf("expected unpriced unknown model preserved in Models, got ok=%v bill=%+v", ok, unknown)
	}
}

func TestHeadlessOrcadDotOrcaSlotDiscovered(test *testing.T) {
	dirs := testPaths(test)
	now := time.Now().Truncate(time.Second)
	at := now.Add(-10 * time.Minute)
	grant := testPermit(now)
	member := membership{Scope: scope{CLI: true}, redemption: redemption{Permit: grant}}

	slot := filepath.Join(dirs.home, ".orca", "agy-sessions", "0973262f3f88cce982e26fcfda6dae23")
	fixture(test, filepath.Join(slot, "log", "acp-server-20261223_032709-13266.log"),
		authentication+prefix+endpointLog+"response-orcad-dot-orca\n")
	makeStep(test, slot, "response-orcad-dot-orca", at)
	fixture(test, filepath.Join(dirs.cache, "models.json"), `{"google":{"models":{"gemini-4-neon":{"cost":{"input":3,"output":15,"cache_read":0.15}}}}}`)

	var card cachedCard
	card.At = now.Add(-time.Minute)
	card.Quota.Provider, card.Quota.User = "agy-cli", account
	used := 50.0
	card.Quota.Windows = []quotaLine{{Name: "7 days", Pool: "Gemini", Used: &used, ResetsAt: now.Add(3 * 24 * time.Hour)}, {Family: "Gemini", Pool: "Gemini"}}
	card.Spans = []span{{Span: 7 * 24 * time.Hour}, {Model: "gemini-4-neon-high"}}
	fixture(test, filepath.Join(dirs.config, "quotas.json"), map[string]cachedCard{"agy-cli/" + account: card})

	report, err := dirs.collect(test.Context(), member, account, nil, nil, now)
	if err != nil || len(report.Windows) != 1 {
		test.Fatalf("failed to collect ~/.orca/agy-sessions call: err=%v report=%+v", err, report)
	}
	line := report.Windows[0]
	if math.Abs(line.total()-0.90) > 1e-8 || line.Unpriced != 0 {
		test.Fatalf("unexpected ~/.orca/agy-sessions total: %+v", line)
	}
}
