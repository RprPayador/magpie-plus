package sessions

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestFamilyDesktopSwitch(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	const member = "member@example.invalid"
	const private = "other@example.invalid"
	const active = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=true"
	const logout = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=false"
	const direct = "http_helpers.go:816] URL: https://cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: tid ResponseID: "
	base := time.Date(2026, 12, 31, 23, 59, 55, 0, time.Local)
	var observer AgyDesktopObserver
	var text string
	log := filepath.Join(root, "logs", "language_server.log")
	write := func(offset int, event string) {
		text += "ERROR: logging before google.Init: I" + base.Add(time.Duration(offset)*time.Second).Format("0102 15:04:05.000000") + "   12 " + event + "\n"
		if err := os.WriteFile(log, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sample := func(offset int, account string) {
		if err := os.WriteFile(filepath.Join(root, "app_storage.json"), []byte(`{"agy.onboarding.lastLoginUsername":"`+account+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := observer.Observe(root, base.Add(time.Duration(offset)*time.Second), func(login string) bool { return login == member }); err != nil {
			t.Fatal(err)
		}
	}
	write(-3, active)
	write(-1, direct+"prior-response")
	sample(0, member)
	write(3, direct+"first-response")
	write(4, direct+"second-response")
	sample(6, member)
	write(7, logout)
	write(8, active)
	write(9, direct+"private-response")
	sample(10, private)
	write(11, logout)
	write(12, active)
	sample(13, member)
	write(14, direct+"relogin-response")
	write(15, logout)
	write(16, active)
	sample(17, member)
	write(18, direct+"return-response")
	sample(20, member)
	sample(22, member)
	if err := observer.Flush(); err != nil {
		t.Fatal(err)
	}
	beforeExit, err := readDesktopLedger()
	if err != nil || beforeExit[desktopKey("return-response")].Until != base.Add(22*time.Second).UnixNano() {
		t.Fatal("exit did not persist the final observed completion boundary")
	}
	write(24, direct+"missing-response")
	sample(35, member)
	ledger, err := readDesktopLedger()
	if err != nil || len(ledger) != 3 {
		t.Fatalf("expected three responses, got %d, error %v", len(ledger), err)
	}
	for _, test := range []struct {
		id         string
		begin, end int
		want       bool
	}{
		{"first-response", 1, 5, true},
		{"second-response", 2, 5, true},
		{"second-response", 2, 8, false},
		{"return-response", 9, 19, false},
		{"return-response", 18, 19, true},
		{"return-response", 18, 21, true},
		{"return-response", 18, 23, false},
		{"prior-response", -2, 0, false},
		{"private-response", 8, 10, false},
		{"relogin-response", 13, 15, false},
		{"missing-response", 22, 26, false},
	} {
		step := agAppCall{response: test.id, began: base.Add(time.Duration(test.begin) * time.Second), completed: base.Add(time.Duration(test.end) * time.Second)}
		if ledger.accepts(step, member) != test.want || ledger.accepts(step, private) {
			t.Errorf("incorrect ownership for %+v", test)
		}
	}
	data, err := os.ReadFile(desktopLedgerPath())
	if err != nil || bytes.Contains(data, []byte("@")) || bytes.Contains(data, []byte("-response")) {
		t.Fatal("desktop evidence leaked identifiers")
	}
}

func TestFamilyAgyProcessEvidence(t *testing.T) {
	const account = "member@example.invalid"
	const auth = "I1212 13:02:01.217036    655 server_oauth.go:243] applyAuthResult: email=member@example.invalid, authMethod=consumer, quotaProject=\n"
	const response = "I1212 13:02:05.135003   1007 http_helpers.go:54] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: test-only ResponseID: private-response-00001\n"
	path := filepath.Join(t.TempDir(), "acp-server-20261212_130201-2332.log")
	private := strings.Replace(auth, account, "private@example.invalid", 1)
	for _, test := range []struct {
		name, body string
		want       bool
	}{
		{"own", auth + response, true},
		{"another sign-in", private + response, false},
		{"mixed before response", auth + private + response, false},
		{"mixed after response", auth + response + private, false},
		{"no auth", response, false},
		{"late auth", response + auth, false},
		{"wrong auth mode", strings.Replace(auth, "consumer", "vertex", 1) + response, false},
		{"nonempty project", strings.TrimSuffix(auth, "\n") + "company\n" + response, false},
		{"other endpoint", auth + strings.Replace(response, "googleapis.com", "googleapis.com.invalid", 1), false},
		{"unrelated log", auth + strings.Replace(response, "http_helpers.go", "errorreport.go", 1), false},
		{"quoted event", auth + "text " + response, false},
		{"torn response", auth + strings.TrimSuffix(response, "\n"), false},
		{"overlong record", auth + strings.Repeat("x", 70000) + "\n" + response, true},
		{"repeated same auth", auth + response + auth, true},
		{"repeated same auth case-insensitive", auth + strings.Replace(auth, "member@", "MEMBER@", 1) + response, true},
		{"repeated auth then other account", auth + response + private, false},
		{"oversized oauth line", auth + "I1212 13:02:02.000000    655 server_oauth.go:243] applyAuthResult: email=" + strings.Repeat("a", 70000) + "\n" + response, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
			ids, ok := agyLogResponses(path, account)
			if (ok && len(ids) == 1 && ids[0] == "private-response-00001") != test.want {
				t.Fatal("incorrect native account attribution")
			}
		})
	}
}

func makeVerifiedTestDB(t *testing.T, dbPath, model string, at time.Time, id string, inTok, outTok, cacheReadTok int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE IF NOT EXISTS steps(idx INTEGER PRIMARY KEY, metadata BLOB)")
	exec("CREATE TABLE IF NOT EXISTS gen_metadata(idx INTEGER PRIMARY KEY, data BLOB)")
	field := func(num int, data []byte) []byte {
		tag := binary.AppendUvarint(nil, uint64(num<<3|2))
		return append(binary.AppendUvarint(tag, uint64(len(data))), data...)
	}
	exec("INSERT OR REPLACE INTO gen_metadata VALUES(1,?)", field(1, field(19, []byte(model))))
	usageBytes := binary.AppendUvarint([]byte{16}, uint64(inTok))
	usageBytes = binary.AppendUvarint(append(usageBytes, 24), uint64(outTok))
	if cacheReadTok > 0 {
		usageBytes = binary.AppendUvarint(append(usageBytes, 40), uint64(cacheReadTok))
	}
	usageBytes = append(usageBytes, field(11, []byte(id))...)
	data := field(1, binary.AppendUvarint([]byte{8}, uint64(at.Unix())))
	data = append(data, field(8, binary.AppendUvarint([]byte{8}, uint64(at.Unix()+1)))...)
	data = append(data, field(9, usageBytes)...)
	data = append(data, field(20, []byte{24, 1})...)
	exec("INSERT INTO steps VALUES(?,?)", 1, data)
}

func writeVerifiedTestLog(t *testing.T, dir, name, account string, ids ...string) {
	t.Helper()
	const prefix = "I1222 20:05:22.330498   7340 "
	text := prefix + "server_oauth.go:215] applyAuthResult: email=" + account + ", authMethod=consumer, quotaProject=\n"
	for _, id := range ids {
		text += prefix + "http_helpers.go:92] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: trace-id ResponseID: " + id + "\n"
	}
	if err := os.MkdirAll(filepath.Join(dir, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "log", name), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifiedAgyCallsLedgerDeleteSafeAndIsolated(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Join(root, "orca"))
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	const loginA = "alice@example.invalid"
	const loginB = "bob@example.invalid"
	// Pricing for gemini-4-neon: $3/1M input, $15/1M output, $0.15/1M cache_read.
	// Session A: 200_000 in ($0.60) + 170_000 out ($2.55) + 533_333 cache ($0.08) = $3.2300.
	// Session B: 190_000 in ($0.57) + 200_000 out ($3.00) + 0 cache ($0.00)       = $3.5700.
	// Combined: $6.8000.
	priceNeon := func(c Call) float64 {
		return float64(c.Tokens.Input)*3.0/1e6 + float64(c.Tokens.Output)*15.0/1e6 + float64(c.Tokens.CacheRead)*0.15/1e6
	}

	now := time.Now().Truncate(time.Second)
	start := now.Add(-2 * time.Hour)
	atA := now.Add(-45 * time.Minute)
	atB := now.Add(-15 * time.Minute)

	cliDir := AgyDir()
	dbA := filepath.Join(cliDir, "conversations", "conv-secret-alpha.db")
	logA := filepath.Join(cliDir, "log", "cli-20261222_200522.log")
	makeVerifiedTestDB(t, dbA, "gemini-4-neon-d", atA, "resp-alpha-000001", 200_000, 170_000, 533_333)
	writeVerifiedTestLog(t, cliDir, "cli-20261222_200522.log", loginA, "resp-alpha-000001")

	// 1. Initial scan captures Session A ($3.23) and writes family-verified-calls.json.
	calls1 := VerifiedAgyCalls(start, now, loginA)
	if len(calls1) != 1 || calls1[0].ResponseID != "resp-alpha-000001" || calls1[0].Model != "gemini-4-neon" {
		t.Fatalf("initial scan mismatch: %+v", calls1)
	}
	if usd := priceNeon(calls1[0]); math.Abs(usd-3.23) > 1e-4 {
		t.Fatalf("session A price mismatch: got %.4f, want 3.2300", usd)
	}

	// Verify 0 PII in persisted ledger and no disk churn on identical re-scan.
	ledgerPath := verifiedCallsPath()
	rawLedger, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("expected ledger at %s: %v", ledgerPath, err)
	}
	for _, forbidden := range []string{"@", "alice", "example.invalid", "conv-secret-alpha", cliDir, "conversations"} {
		if bytes.Contains(rawLedger, []byte(forbidden)) {
			t.Fatalf("verified-call ledger leaked PII/path %q: %s", forbidden, string(rawLedger))
		}
	}
	oldMod := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(ledgerPath, oldMod, oldMod); err != nil {
		t.Fatal(err)
	}
	callsRepeat := VerifiedAgyCalls(start, now, loginA)
	if len(callsRepeat) != 1 {
		t.Fatalf("repeat scan double-counted: %+v", callsRepeat)
	}
	if fi, err := os.Stat(ledgerPath); err != nil || !fi.ModTime().Equal(oldMod) {
		t.Fatalf("unchanged scan churned ledger file on disk")
	}

	// 2. Delete Session A's .db and process log from disk, then add Session B ($3.57).
	if err := os.Remove(dbA); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logA); err != nil {
		t.Fatal(err)
	}
	dbB := filepath.Join(cliDir, "conversations", "conv-secret-beta.db")
	makeVerifiedTestDB(t, dbB, "gemini-4-neon-d", atB, "resp-beta-000002", 190_000, 200_000, 0)
	writeVerifiedTestLog(t, cliDir, "cli-20261222_203522.log", loginA, "resp-beta-000002")

	calls2 := VerifiedAgyCalls(start, now, loginA)
	if len(calls2) != 2 {
		t.Fatalf("expected 2 calls after deleting session A and adding B, got %d: %+v", len(calls2), calls2)
	}
	var totalUSD float64
	models := map[string]int{}
	for _, c := range calls2 {
		totalUSD += priceNeon(c)
		models[c.Model]++
	}
	if math.Abs(totalUSD-6.80) > 1e-4 {
		t.Fatalf("delete-safe total mismatch: got $%.4f, want $6.8000", totalUSD)
	}
	if models["gemini-4-neon"] != 2 {
		t.Fatalf("model breakdown lost: %+v", models)
	}

	// 3. Live scan wins for existing ResponseID (streaming multi-step update, zero double counting).
	if err := os.Remove(dbB); err != nil {
		t.Fatal(err)
	}
	makeVerifiedTestDB(t, dbB, "gemini-4-neon-d", atB, "resp-beta-000002", 290_000, 200_000, 0) // +$0.30
	calls3 := VerifiedAgyCalls(start, now, loginA)
	if len(calls3) != 2 {
		t.Fatalf("streaming update caused duplicate: %+v", calls3)
	}
	totalUSD = 0
	for _, c := range calls3 {
		totalUSD += priceNeon(c)
	}
	if math.Abs(totalUSD-7.10) > 1e-4 {
		t.Fatalf("streaming update total mismatch: got $%.4f, want $7.1000", totalUSD)
	}

	// 4. Switching login account isolates buckets without wiping loginA (0 calls leak A -> B,
	// and switching back B -> A preserves loginA's deleted-on-disk calls!).
	callsB := VerifiedAgyCalls(start, now, loginB)
	if len(callsB) != 0 {
		t.Fatalf("account switch leaked calls from loginA to loginB: %+v", callsB)
	}
	var switched verifiedCallsLedger
	dataAfterSwitch, err := os.ReadFile(ledgerPath)
	if err != nil || json.Unmarshal(dataAfterSwitch, &switched) != nil {
		t.Fatalf("failed to read ledger after account switch: %v", err)
	}
	if len(switched.Accounts[verifiedCallsBinding(loginA)]) != 2 {
		t.Fatalf("account switch wiped loginA bucket: %+v", switched)
	}
	if len(switched.Accounts[verifiedCallsBinding(loginB)]) != 0 {
		t.Fatalf("account switch leaked calls into loginB bucket: %+v", switched)
	}

	// Add a verified call for loginB, then delete loginB's files too and switch B -> A -> B.
	dbC := filepath.Join(cliDir, "conversations", "conv-secret-gamma.db")
	logC := filepath.Join(cliDir, "log", "cli-20261222_210522.log")
	makeVerifiedTestDB(t, dbC, "gemini-4-helium", atB.Add(2*time.Minute), "resp-gamma-000003", 100_000, 10_000, 0)
	writeVerifiedTestLog(t, cliDir, "cli-20261222_210522.log", loginB, "resp-gamma-000003")
	callsB2 := VerifiedAgyCalls(start, now, loginB)
	if len(callsB2) != 1 || callsB2[0].ResponseID != "resp-gamma-000003" {
		t.Fatalf("expected 1 call for loginB, got %+v", callsB2)
	}
	if err := os.Remove(dbC); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logC); err != nil {
		t.Fatal(err)
	}
	// Delete loginB's live files and loginA's remaining live file, then verify round-trip A <-> B <-> A.
	if err := os.Remove(dbB); err != nil {
		t.Fatal(err)
	}
	callsAReturn := VerifiedAgyCalls(start, now, loginA)
	if len(callsAReturn) != 2 {
		t.Fatalf("switching B -> A lost loginA verified calls: %+v", callsAReturn)
	}
	for _, c := range callsAReturn {
		if c.ResponseID == "resp-gamma-000003" {
			t.Fatalf("loginB call leaked into loginA: %+v", callsAReturn)
		}
	}
	callsBReturn := VerifiedAgyCalls(start, now, loginB)
	if len(callsBReturn) != 1 || callsBReturn[0].ResponseID != "resp-gamma-000003" {
		t.Fatalf("switching A -> B lost loginB verified calls: %+v", callsBReturn)
	}
}

func TestVerifiedAgyCallsMigratesLegacySingleAccountLedger(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Join(root, "orca"))
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	const loginA = "legacy-a@example.invalid"
	const loginB = "new-b@example.invalid"
	now := time.Now().Truncate(time.Second)
	start := now.Add(-2 * time.Hour)
	atA := now.Add(-30 * time.Minute)
	atB := now.Add(-10 * time.Minute)

	// Seed a legacy single-slot family-verified-calls.json owned by loginA.
	legacyPath := verifiedCallsPath()
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0700); err != nil {
		t.Fatal(err)
	}
	legacyRaw, err := json.Marshal(map[string]any{
		"binding": verifiedCallsBinding(loginA),
		"calls": map[string]any{
			"resp-legacy-a-0001": map[string]any{
				"at":     atA.UnixNano(),
				"model":  "gemini-4-neon",
				"input":  100_000,
				"output": 20_000,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, legacyRaw, 0600); err != nil {
		t.Fatal(err)
	}

	// Switch to loginB FIRST (before ever scanning loginA under the new code):
	// loginA's legacy calls must migrate safely and NOT be wiped by loginB!
	cliDir := AgyDir()
	makeVerifiedTestDB(t, filepath.Join(cliDir, "conversations", "conv-b.db"), "gemini-4-helium", atB, "resp-new-b-0002", 50_000, 5_000, 0)
	writeVerifiedTestLog(t, cliDir, "cli-20261226_120000.log", loginB, "resp-new-b-0002")

	callsB := VerifiedAgyCalls(start, now, loginB)
	if len(callsB) != 1 || callsB[0].ResponseID != "resp-new-b-0002" {
		t.Fatalf("unexpected loginB calls during legacy migration: %+v", callsB)
	}

	// Now switch back to loginA: legacy call must still be intact!
	callsA := VerifiedAgyCalls(start, now, loginA)
	if len(callsA) != 1 || callsA[0].ResponseID != "resp-legacy-a-0001" || callsA[0].Model != "gemini-4-neon" {
		t.Fatalf("legacy loginA call was lost during migration: %+v", callsA)
	}
}

func TestAgyVerifiedStepsZeroByteWALFreshShmMtime(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	start := now.Add(-30 * time.Minute)
	callAt := now.Add(-10 * time.Minute)
	staleMod := start.Add(-2 * time.Hour)

	dbPath := filepath.Join(dir, "session.db")
	makeVerifiedTestDB(t, dbPath, "gemini-4-neon-d", callAt, "resp-checkpointed-wal", 100_000, 20_000, 0)

	// Freeze .db mtime before start, create a 0-byte -wal (checkpointed) with stale mtime,
	// and touch -shm with a fresh mtime after start.
	if err := os.WriteFile(dbPath+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-shm", []byte("shm"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dbPath, staleMod, staleMod); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dbPath+"-wal", staleMod, staleMod); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dbPath+"-shm", callAt, callAt); err != nil {
		t.Fatal(err)
	}

	acceptAll := func(step agAppCall) bool { return step.response == "resp-checkpointed-wal" }
	calls := agyVerifiedSteps(dbPath, acceptAll, start, now)
	if len(calls) != 1 || calls[0].ResponseID != "resp-checkpointed-wal" {
		t.Fatalf("expected call with 0-byte WAL and fresh -shm mtime, got %+v", calls)
	}

	// When all three (.db, -wal, -shm) are older than start, it is skipped.
	if err := os.Chtimes(dbPath+"-shm", staleMod, staleMod); err != nil {
		t.Fatal(err)
	}
	if skipped := agyVerifiedSteps(dbPath, acceptAll, start, now); len(skipped) != 0 {
		t.Fatalf("expected stale db+wal+shm to be skipped, got %+v", skipped)
	}
}

func TestVerifiedAgyCallsHeadlessOrcadDotOrca(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	const member = "member@example.invalid"
	const foreign = "other@example.invalid"
	now := time.Now().Truncate(time.Second)
	start := now.Add(-2 * time.Hour)

	// Headless Linux orcad writes slots under ~/.orca/agy-sessions/<32-hex-slot>.
	slotA := filepath.Join(root, ".orca", "agy-sessions", "0973262f3f88cce982e26fcfda6dae23")
	slotB := filepath.Join(root, ".orca", "agy-sessions", "aca13fe2b0e47a27f0a014ae5fa5dbec")
	slotForeign := filepath.Join(root, ".orca", "agy-sessions", "f851d79c70598c47e7c24e19fe91e721")

	makeVerifiedTestDB(t, filepath.Join(slotA, "conversations", "conv-helium.db"), "gemini-4-helium", now.Add(-30*time.Minute), "resp-orcad-helium-01", 100_000, 10_000, 200_000)
	writeVerifiedTestLog(t, slotA, "acp-server-20261223_032709-13266.log", member, "resp-orcad-helium-01")

	makeVerifiedTestDB(t, filepath.Join(slotB, "conversations", "conv-neon.db"), "gemini-4-neon", now.Add(-20*time.Minute), "resp-orcad-neon-0002", 50_000, 5_000, 0)
	makeVerifiedTestDB(t, filepath.Join(slotB, "conversations", "conv-lite.db"), "gemini-3.5-flash-lite", now.Add(-10*time.Minute), "resp-orcad-lite-0003", 80_000, 8_000, 100_000)
	writeVerifiedTestLog(t, slotB, "acp-server-20261223_052159-20154.log", member, "resp-orcad-neon-0002", "resp-orcad-lite-0003")

	// Foreign account in another ~/.orca/agy-sessions slot must stay fail-closed.
	makeVerifiedTestDB(t, filepath.Join(slotForeign, "conversations", "conv-foreign.db"), "gemini-4-neon", now.Add(-15*time.Minute), "resp-orcad-foreign-4", 99_000, 9_000, 0)
	writeVerifiedTestLog(t, slotForeign, "acp-server-20261222_190223-19693.log", foreign, "resp-orcad-foreign-4")

	calls := VerifiedAgyCalls(start, now, member)
	if len(calls) != 3 {
		t.Fatalf("expected 3 verified calls from ~/.orca/agy-sessions, got %d: %+v", len(calls), calls)
	}
	byID := map[string]Call{}
	for _, c := range calls {
		byID[c.ResponseID] = c
	}
	if byID["resp-orcad-helium-01"].Model != "gemini-4-helium" ||
		byID["resp-orcad-neon-0002"].Model != "gemini-4-neon" ||
		byID["resp-orcad-lite-0003"].Model != "gemini-3.5-flash-lite" {
		t.Fatalf("unexpected models from ~/.orca/agy-sessions: %+v", byID)
	}
	if _, leaked := byID["resp-orcad-foreign-4"]; leaked {
		t.Fatalf("foreign account call leaked from ~/.orca/agy-sessions")
	}

	// Pointing ORCA_USER_DATA_PATH at ~/.orca must deduplicate instead of triggering self-conflict.
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Join(root, ".orca"))
	callsDedup := VerifiedAgyCalls(start, now, member)
	if len(callsDedup) != 3 {
		t.Fatalf("ORCA_USER_DATA_PATH=~/.orca caused conflict or duplication: got %d (%+v)", len(callsDedup), callsDedup)
	}

	// Verify family-verified-calls.json persisted all 3 calls with 0 PII.
	rawLedger, err := os.ReadFile(verifiedCallsPath())
	if err != nil {
		t.Fatalf("missing verified calls ledger: %v", err)
	}
	var ledger verifiedCallsLedger
	if err := json.Unmarshal(rawLedger, &ledger); err != nil {
		t.Fatalf("invalid ledger JSON: %v", err)
	}
	if len(ledger.Accounts[verifiedCallsBinding(member)]) != 3 {
		t.Fatalf("expected 3 calls in family-verified-calls.json for member, got %d: %+v", len(ledger.Accounts[verifiedCallsBinding(member)]), ledger.Accounts)
	}
	for _, forbidden := range []string{"@", "member", "example.invalid", ".orca", "conv-helium"} {
		if bytes.Contains(rawLedger, []byte(forbidden)) {
			t.Fatalf("family-verified-calls.json leaked %q", forbidden)
		}
	}
}
