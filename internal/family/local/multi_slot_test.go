package local

import (
	"context"
	"database/sql"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/testenv"
)

func writeNativeDualCall(t *testing.T, cliDir, dbName, logName, login, model, respID string, at time.Time, inTok, outTok int) (string, string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(cliDir, "conversations"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cliDir, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(cliDir, "conversations", dbName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	field := func(num int, raw []byte) []byte {
		tag := binary.AppendUvarint(nil, uint64(num<<3|2))
		return append(binary.AppendUvarint(tag, uint64(len(raw))), raw...)
	}
	exec("CREATE TABLE steps(idx INTEGER PRIMARY KEY, metadata BLOB)")
	exec("CREATE TABLE gen_metadata(idx INTEGER PRIMARY KEY, data BLOB)")
	exec("INSERT INTO gen_metadata VALUES(1,?)", field(1, field(19, []byte(model))))
	u := binary.AppendUvarint([]byte{16}, uint64(inTok))
	u = binary.AppendUvarint(append(u, 24), uint64(outTok))
	u = append(u, field(11, []byte(respID))...)
	meta := field(1, binary.AppendUvarint([]byte{8}, uint64(at.Unix())))
	meta = append(meta, field(8, binary.AppendUvarint([]byte{8}, uint64(at.Unix()+1)))...)
	meta = append(meta, field(9, u)...)
	meta = append(meta, field(20, []byte{24, 1})...)
	exec("INSERT INTO steps VALUES(1,?)", meta)

	const prefix = "I1226 10:00:00.000000    100 "
	logText := prefix + "server_oauth.go:390] applyAuthResult: email=" + login + ", authMethod=consumer, quotaProject=\n" +
		prefix + "http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0xabc ResponseID: " + respID + "\n"
	logPath := filepath.Join(cliDir, "log", logName)
	if err := os.WriteFile(logPath, []byte(logText), 0600); err != nil {
		t.Fatal(err)
	}
	return dbPath, logPath
}

func TestDualAccountSwitchZeroCrossTalkAndLedgerPreserved(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	catalog.Reset()
	t.Cleanup(catalog.Reset)

	dir := t.TempDir()
	manager, err := family.NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	var policyCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/policy" {
			policyCalls.Add(1)
		}
		manager.ServeHTTP(rw, req)
	}))
	defer srv.Close()

	adminKeyRaw, err := os.ReadFile(filepath.Join(dir, "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	adminKey := string(adminKeyRaw)

	const (
		loginA = "acct-a@example.invalid"
		loginB = "acct-b@example.invalid"
		loginC = "acct-c@example.invalid"
	)

	res, err := family.Admin(t.Context(), srv.URL, adminKey, family.AdminRequest{Action: "list"})
	if err != nil {
		t.Fatalf("admin connect failed: %v", err)
	}
	famOne, famTwo := "Family-One", "Family-Two"
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: res.Revision, Name: famOne})
	if err != nil {
		t.Fatal(err)
	}
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: res.Revision, Name: famTwo})
	if err != nil {
		t.Fatal(err)
	}
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{
		Action: "add", Revision: res.Revision, Email: loginA, Family: &famOne,
		Source: "self", Intent: "active", Term: family.Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = family.Admin(t.Context(), "", "", family.AdminRequest{
		Action: "add", Revision: res.Revision, Email: loginB, Family: &famTwo,
		Source: "self", Intent: "active", Term: family.Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100},
	})
	if err != nil {
		t.Fatal(err)
	}

	invA, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "invite", Revision: res.Revision, Email: loginA})
	if err != nil {
		t.Fatal(err)
	}
	invB, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "invite", Revision: invA.Revision, Email: loginB})
	if err != nil {
		t.Fatal(err)
	}

	splitInvite := func(full string) (string, string) {
		for i := 0; i < len(full); i++ {
			if full[i] == '#' {
				return full[:i], full[i+1:]
			}
		}
		t.Fatalf("invalid invite: %s", full)
		return "", ""
	}
	addrA, codeA := splitInvite(invA.Invite)
	addrB, codeB := splitInvite(invB.Invite)

	if err := family.Join(t.Context(), addrA, codeA, loginA); err != nil {
		t.Fatalf("join A failed: %v", err)
	}
	if err := family.Join(t.Context(), addrB, codeB, loginB); err != nil {
		t.Fatalf("join B failed: %v", err)
	}

	// Wait 3s after issuing invites so all synthetic calls have permit.From < began < completed <= time.Now().
	time.Sleep(3 * time.Second)
	now := time.Now().Truncate(time.Second)
	readAt := now
	resetAt := now.Add(5 * 24 * time.Hour)
	cards := func(user string, at time.Time) []provider.SubscriptionQuota {
		return []provider.SubscriptionQuota{{
			Provider: "agy-cli",
			User:     user,
			ReadAt:   &readAt,
			Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Gemini", Used: 20, ResetsAt: &resetAt},
				{Family: "Gemini", Pool: "Gemini", Model: "gemini-4-neon"},
				{Family: "Gemini", Pool: "Gemini", Model: "gemini-4-helium"},
			},
		}}
	}

	cliDir := sessions.AgyDir()
	// Call 1 for A: gemini-4-neon 100k in ($0.30) + 10k out ($0.15) = $0.45
	dbA1, logA1 := writeNativeDualCall(t, cliDir, "conv-a1.db", "cli-20261226_100001.log", loginA, "gemini-4-neon", "resp-dual-a-0001", now.Add(-2*time.Second), 100_000, 10_000)

	activeLogin := loginA
	identity := func() string { return activeLogin }

	// Step 1: Sync account A -> uploads $0.45 to Family-One and persists to family-verified-calls.json.
	readAt = time.Now().Truncate(time.Second)
	if err := syncUsage(t.Context(), identity, cards, nil); err != nil {
		t.Fatalf("sync A (1) failed: %v", err)
	}

	// Delete A's first session db & log from disk so A's history relies on family-verified-calls.json!
	if err := os.Remove(dbA1); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(logA1); err != nil {
		t.Fatal(err)
	}

	// Step 2: Switch to account B, add a call ($0.30 helium: 100k in $0.15 + 20k out $0.15 = $0.30), sync B.
	writeNativeDualCall(t, cliDir, "conv-b1.db", "cli-20261226_100002.log", loginB, "gemini-4-helium", "resp-dual-b-0001", now.Add(-2*time.Second), 100_000, 20_000)
	activeLogin = loginB
	readAt = time.Now().Truncate(time.Second)
	if err := syncUsage(t.Context(), identity, cards, nil); err != nil {
		t.Fatalf("sync B failed: %v", err)
	}

	// Step 3: Switch to unbound account C -> must return ErrDenied and send ZERO policy heartbeats!
	activeLogin = loginC
	beforePolicy := policyCalls.Load()
	if err := syncUsage(t.Context(), identity, cards, nil); err != family.ErrDenied {
		t.Fatalf("sync unbound C: got %v, want ErrDenied", err)
	}
	if policyCalls.Load() != beforePolicy {
		t.Fatalf("unbound account C leaked a /v1/policy heartbeat using another account's slot")
	}

	// Step 4: Switch back to account A, add a second call ($0.45 neon), sync A -> total must be $0.90!
	writeNativeDualCall(t, cliDir, "conv-a2.db", "cli-20261226_100003.log", loginA, "gemini-4-neon", "resp-dual-a-0002", now.Add(-time.Second), 100_000, 10_000)
	activeLogin = loginA
	readAt = time.Now().Truncate(time.Second)
	if err := syncUsage(t.Context(), identity, cards, nil); err != nil {
		t.Fatalf("sync A (2) failed: %v", err)
	}

	// Verify server reports: Family-One has $0.90 (only neon), Family-Two has $0.30 (only helium)!
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	adminReports, err := client.Reports(t.Context())
	if err != nil {
		t.Fatalf("admin Reports failed: %v", err)
	}
	byGroup := map[string]family.Pool{}
	for _, r := range adminReports.Reports {
		if len(r.Pools) == 1 {
			byGroup[r.Group] = r.Pools[0]
		}
	}
	if p1, ok := byGroup["Family-One"]; !ok || math.Abs(p1.Total.USD()-0.90) > 1e-4 || len(p1.Total.Models) != 1 || p1.Total.Models[0].Model != "gemini-4-neon" {
		t.Fatalf("Family-One accounting wrong after A->B->C->A: %+v", p1)
	}
	if p2, ok := byGroup["Family-Two"]; !ok || math.Abs(p2.Total.USD()-0.30) > 1e-4 || len(p2.Total.Models) != 1 || p2.Total.Models[0].Model != "gemini-4-helium" {
		t.Fatalf("Family-Two accounting wrong after A->B->C->A: %+v", p2)
	}

	// Verify per-slot SyncStatus isolation.
	stA := StatusFor(client, loginA)
	stB := StatusFor(client, loginB)
	stC := StatusFor(client, loginC)
	if stA.State != "sent" || stA.Sent == 0 || stB.State != "sent" || stB.Sent == 0 || stC.State != "identity" {
		t.Fatalf("unexpected per-slot status: A=%+v B=%+v C=%+v", stA, stB, stC)
	}

	// Verify activity.sample wakes on A -> B and B -> A switches, and stays quiet on A -> C.
	var seen activity
	cur := loginA
	sample := func() bool {
		return seen.sample(t.Context(), "", func() string { return cur }, func(context.Context, bool, bool) ([]int, error) {
			return []int{42}, nil
		})
	}
	if !sample() || sample() {
		t.Fatal("initial A wake mismatch")
	}
	cur = loginB
	if !sample() || sample() {
		t.Fatal("switching A -> B did not wake scheduler immediately")
	}
	cur = loginC
	if sample() {
		t.Fatal("switching B -> unbound C should not wake scheduler")
	}
	cur = loginA
	if !sample() || sample() {
		t.Fatal("switching C -> A did not wake scheduler immediately")
	}
}
