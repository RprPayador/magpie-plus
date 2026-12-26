package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
	"github.com/yetone/magpie/internal/usage"
)

func TestMain(main *testing.M) { testenv.Main(main) }

func TestFamilyAutomaticRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		const failures = 7
		var attempts atomic.Int32
		go schedule(ctx, wake, func() error {
			if attempts.Add(1) <= failures {
				return errors.New("offline")
			}
			return nil
		})
		time.Sleep(time.Hour)
		if attempts.Load() != 0 {
			t.Fatal("attempt before enrollment")
		}
		wake <- struct{}{}
		synctest.Wait()
		for index, seconds := range []int{15, 30, 60, 120, 240, 300, 300, 900} {
			time.Sleep(time.Duration(seconds)*time.Second - time.Millisecond)
			synctest.Wait()
			if got := attempts.Load(); got != int32(index+1) {
				t.Fatalf("wrong attempt count before %ds: %d", seconds, got)
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if attempts.Load() != int32(index+2) {
				t.Fatalf("missed retry after %ds", seconds)
			}
		}
		wake <- struct{}{}
		synctest.Wait()
		cancel()
		synctest.Wait()
		time.Sleep(time.Hour)
		if got := attempts.Load(); got != 10 {
			t.Fatalf("expected one exit sync and no activity after cancel, got %d", got)
		}
	})
}

func TestFamilyPoolCoverage(t *testing.T) {
	now := time.Now()
	start := now.Add(-time.Hour)
	costs := []usage.AgyCost{
		{Time: start.Add(-time.Second), Pool: "Gemini", Input: 100},
		{Time: start, Pool: "Gemini", Input: 20},
		{Time: start.Add(time.Second), Pool: "Claude", Input: 3},
		{Time: now, Pool: "Claude", Input: 7},
	}
	total, cut, _ := sum(costs, "Claude", start.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if total.Incomplete || total.Overlap || total.Input != 3 || cut != 3 {
		t.Fatal("wrong pool or end boundary")
	}
	total, cut, _ = sum(costs, "Gemini", start.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if total.Incomplete || total.Input != 20 || cut != 20 {
		t.Fatal("did not include exact reset")
	}
	costs[1].Overlap = true
	total, cut, _ = sum(costs, "Gemini", start.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if !total.Overlap || !total.Incomplete || total.Input != 20 || cut != 20 {
		t.Fatal("an otherwise complete period must disclose uncertain overlap")
	}
	costs[1].Overlap = false
	costs[2].Uncertain = true
	total, _, _ = sum(costs, "Claude", start.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if !total.Overlap || !total.Incomplete || total.Input != 3 {
		t.Fatal("uncertain attribution must disclose overlap")
	}
	costs[2].Uncertain = false
	costs = append(costs, usage.AgyCost{Time: start.Add(2 * time.Second), Pool: "", Input: 5})
	total, _, _ = sum(costs, "Claude", start.UnixMilli(), now.UnixMilli(), now.UnixMilli())
	if !total.Overlap || !total.Incomplete || total.Input != 3 {
		t.Fatal("unattributed native usage must disclose overlap")
	}

	// Verify 30-minute bucket aggregation is sorted ascending with exact USD and token sums.
	base := time.Unix((start.Unix()/family.BucketSeconds+1)*family.BucketSeconds, 0)
	bCosts := []usage.AgyCost{
		{Time: base.Add(35 * time.Minute), Pool: "Gemini", Input: 2, Output: 4, Cache: 1, InputTokens: 200, OutputTokens: 100, CacheTokens: 500},
		{Time: base.Add(5 * time.Minute), Pool: "Gemini", Input: 1, Output: 2, Cache: 0.5, InputTokens: 100, OutputTokens: 50, CacheTokens: 250},
		{Time: base.Add(15 * time.Minute), Pool: "Gemini", Input: 0.5, Output: 1, Cache: 0.25, InputTokens: 50, OutputTokens: 25, CacheTokens: 125},
	}
	_, _, _, buckets := sumWithBuckets(bCosts, "Gemini", base.UnixMilli(), base.Add(time.Hour).UnixMilli(), base.Add(time.Hour).UnixMilli(), true)
	if len(buckets) != 2 || buckets[0].At != base.Unix() || buckets[1].At != base.Unix()+family.BucketSeconds {
		t.Fatalf("unexpected buckets: %+v", buckets)
	}
	if buckets[0].Input != 1.5 || buckets[0].Output != 3 || buckets[0].InputTokens != 150 || buckets[1].Input != 2 || buckets[1].OutputTokens != 100 {
		t.Fatalf("bucket aggregation mismatch: %+v", buckets)
	}
}

func TestFamilyScheduler(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := os.MkdirAll(filepath.Dir(catalog.CachePath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"anthropic":{"id":"anthropic","models":{"claude-sonnet-4-6":{"id":"claude-sonnet-4-6","cost":{"input":3,"output":15,"cache_read":0.3}}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	makeKey := func() (string, string) {
		var random [32]byte
		rand.Read(random[:])
		token := hex.EncodeToString(random[:])
		sum := sha256.Sum256([]byte(token))
		return token, hex.EncodeToString(sum[:])
	}
	view, viewHash := makeKey()
	service, err := family.NewServer([]byte(`[{"name":"home","members":[{"name":"one"}],"viewers":["`+viewHash+`"]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const login = "one@example.invalid"
	const other = "private@example.invalid"
	const model = "claude-sonnet-4-6"
	now := time.Now().Truncate(time.Second)
	start := now.Add(-time.Hour)
	early := now.Add(-20 * time.Minute)
	former := start.Add(family.Week)
	current := early.Add(family.Week)
	var issued atomic.Bool
	service.Now = func() time.Time {
		if issued.Load() {
			return time.Now()
		}
		return start.Add(-time.Hour)
	}
	invite, err := service.Invite("home", "one", login, true)
	if err != nil {
		t.Fatal(err)
	}
	var offline, lost atomic.Bool
	var uploads atomic.Int32
	received := make(chan struct{}, 12)
	awaitUpload := func() {
		t.Helper()
		select {
		case <-received:
		case <-time.After(5 * time.Second):
			t.Fatal("no upload")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if offline.Load() {
			rw.WriteHeader(503)
			return
		}
		if req.Method == "POST" {
			data, err := io.ReadAll(req.Body)
			metadata := data
			if req.URL.Path == "/v1/usage" {
				metadata = bytes.ReplaceAll(data, []byte(`"model":"`+model+`"`), nil)
			}
			if err != nil || bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte(login)) || bytes.Contains(data, []byte(view)) ||
				bytes.Contains(metadata, []byte(model)) || bytes.Contains(data, []byte(invite)) || req.URL.RawQuery != "" {
				t.Error("unexpected upload metadata")
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
			if req.URL.Path == "/v1/usage" {
				uploads.Add(1)
				defer func() { received <- struct{}{} }()
				if lost.Swap(false) {
					result := httptest.NewRecorder()
					service.ServeHTTP(result, req)
					if result.Code != 204 {
						t.Error("lost ack not committed")
					}
					rw.WriteHeader(503)
					return
				}
			}
		}
		service.ServeHTTP(rw, req)
	}))
	defer srv.Close()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), []byte(`{"server":"`+srv.URL+`","view":"`+view+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := family.Join(t.Context(), srv.URL, invite, login); err != nil {
		t.Fatal(err)
	}
	issued.Store(true)
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	account := func() string { return login }
	var seen activity
	active := login
	var ids []int
	inspect := func() bool {
		t.Helper()
		return seen.sample(t.Context(), "", func() string { return active }, func(context.Context, bool, bool) ([]int, error) {
			if active != login {
				t.Fatal("looked for processes on an unrelated account")
			}
			return ids, nil
		})
	}
	if !inspect() || inspect() {
		t.Fatal("expected just one enrollment wake")
	}
	for _, next := range [][]int{{11}, {11, 12}, {12}, {13}, nil} {
		ids = next
		if !inspect() || inspect() {
			t.Fatal("missed or repeated a process start, exit or restart")
		}
	}
	active = other
	if inspect() {
		t.Fatal("private switch woke the uploader")
	}
	active = login
	if !inspect() {
		t.Fatal("no catch-up on return to the authorized account")
	}
	card := func(at, reset time.Time, share float64) []provider.SubscriptionQuota {
		return []provider.SubscriptionQuota{
			{Provider: "agy-cli", User: login, ReadAt: &at, Windows: []provider.QuotaWindow{
				{Name: "7 days", Pool: "Claude", Used: share, ResetsAt: &reset},
				{Family: "Claude", Pool: "Claude", Model: model},
				{Family: "Claude", Pool: "Claude", Model: "private-model"},
			}},
			{Provider: "agy-cli", User: other, ReadAt: &at, Windows: []provider.QuotaWindow{{Name: "7 days", Pool: "Gemini", Used: 95, ResetsAt: &reset}}},
		}
	}
	cards := func(user string, at time.Time) []provider.SubscriptionQuota {
		if user != login {
			t.Error("unverified account queried")
		}
		if at.Before(early) {
			return card(at, former, 80)
		}
		return card(at, current, 20)
	}
	add := func(at time.Time, id int64, user, served string, millions int) {
		usage.Append(usage.Record{Time: at, ClientIP: "127.0.0.1", RouteID: id, Status: 200, Agent: "private-agent", Provider: "agy-cli", ProviderAccount: user, Model: served, Input: millions * 1000000})
	}
	add(start.Add(-3*time.Hour), 1, login, model, 50)
	add(start.Add(-time.Minute), 2, login, model, 1)
	add(start, 3, login, model, 1)
	add(start.Add(time.Minute), 4, other, model, 500)
	add(start.Add(time.Minute), 5, other, "private-model", 500)
	add(start.Add(time.Minute), 6, "", model, 500)
	add(start.Add(time.Minute), 7, "", "private-model", 500)
	check := func(want float64) family.Pool {
		t.Helper()
		report, err := client.Report(t.Context())
		if err != nil || len(report.Pools) != 1 || report.Pools[0].Total.USD() != want || report.Pools[0].Total.Unpriced != 0 ||
			want > 0 && (len(report.Pools[0].Members) != 1 || len(report.Pools[0].Members[0].Codes) != 1) {
			t.Fatalf("unexpected report %+v %v", report, err)
		}
		models := report.Pools[0].Total.Models
		if want > 0 && (len(models) != 1 || models[0].Model != model || models[0].USD() != want) {
			t.Fatalf("unexpected model totals %+v, want %s at %v", models, model, want)
		}
		return report.Pools[0]
	}
	if err := send(t.Context(), client, start.Add(2*time.Minute), account, cards); err != nil {
		t.Fatal(err)
	}
	awaitUpload()
	check(3)
	offline.Store(true)
	add(start.Add(4*time.Minute), 8, login, model, 2)
	if err := send(t.Context(), client, start.Add(5*time.Minute), account, cards); err == nil {
		t.Fatal("offline")
	}
	offline.Store(false)
	client, err = family.Load()
	if err != nil {
		t.Fatal(err)
	}
	lost.Store(true)
	if err := send(t.Context(), client, start.Add(6*time.Minute), account, cards); err == nil {
		t.Fatal("lost ack")
	}
	awaitUpload()
	check(9)
	if err := send(t.Context(), client, start.Add(7*time.Minute), account, cards); err != nil {
		t.Fatal(err)
	}
	awaitUpload()
	check(9)
	offline.Store(true)
	add(early.Add(-time.Second), 9, login, model, 1)
	add(early, 10, login, model, 2)
	history, _ := json.Marshal(map[string]map[string][]provider.QuotaPoint{"agy-cli|" + login: {
		(provider.QuotaWindow{Name: "7 days", Pool: "Claude"}).LineName(): {{At: early.Add(-time.Minute), ResetsAt: &former, Left: 20}},
	}})
	if err := provider.MergeQuotaHistory(history, now); err != nil {
		t.Fatal(err)
	}
	offline.Store(false)
	if err := send(t.Context(), client, early.Add(time.Minute), account, cards); err != nil {
		t.Fatal(err)
	}
	awaitUpload()
	if check(0).Reason != "boundary" {
		t.Fatal("unconfirmed reset")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); run(ctx, account, cards) }()
	select {
	case <-received:
	case <-ctx.Done():
		t.Error("no scheduled upload")
	}
	cancel()
	<-done
	pool := check(6)
	if len(pool.History) != 1 || pool.History[0].USD() != 12 || pool.History[0].Incomplete {
		t.Fatalf("offline close %+v", pool)
	}
	history, _ = json.Marshal(map[string]map[string][]provider.QuotaPoint{"agy-cli|" + login: {
		(provider.QuotaWindow{Name: "7 days", Pool: "Claude"}).LineName(): {
			{At: early.Add(3 * time.Minute), ResetsAt: &current, Left: 20},
			{At: early.Add(10 * time.Minute), ResetsAt: &current, Left: 100},
		},
	}})
	if err := provider.MergeQuotaHistory(history, now); err != nil {
		t.Fatal(err)
	}
	later := time.Now()
	if err := send(t.Context(), client, later, account, cards); err != nil {
		t.Fatal(err)
	}
	awaitUpload()
	if pool := check(6); pool.Reason != "recovered" || pool.Estimate <= 0 || pool.EstimateBasis == family.EstimateBasisAligned || pool.EstimateBias == family.EstimateBiasNormal || len(pool.History) != 1 {
		t.Fatal("missed offline recovery")
	}
	before := uploads.Load()
	count := 0
	switchLogin := func() string {
		count++
		if count == 1 {
			return login
		}
		return other
	}
	if send(t.Context(), client, now, switchLogin, cards) == nil || send(t.Context(), client, now, func() string { return other }, cards) == nil {
		t.Fatal("personal login accepted")
	}
	if err := send(t.Context(), client, now, account, func(string, time.Time) []provider.SubscriptionQuota { return nil }); err != ErrNoQuota {
		t.Fatal("missing quota did not surface")
	}
	if err := family.StopUploads(); err != nil {
		t.Fatal(err)
	}
	if inspect() || seen.matched {
		t.Fatal("process observer still active after stopping")
	}
	if err := send(t.Context(), client, now, account, cards); err != family.ErrDenied || uploads.Load() != before {
		t.Fatal("a previously loaded client uploaded after opt out")
	}
	if current, err := family.Load(); err != nil || current.CanUpload() || !current.CanView() {
		t.Fatal("stopping should preserve only viewing permission")
	}
	if err := service.Revoke("home", "one"); err != nil {
		t.Fatal(err)
	}
	if send(t.Context(), client, now, account, cards) == nil || uploads.Load() != before {
		t.Fatal("unauthorized upload")
	}
	t.Log("offline $3 -> $9, lost ack and retry $9, prior $12 after early reset, restart $6, switched or revoked uploads 0")
}

func TestSumWithBucketsPreservesUnpricedModels(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	start := now.Add(-time.Hour).UnixMilli()
	end := now.Add(time.Hour).UnixMilli()
	read := now.UnixMilli()

	costs := []usage.AgyCost{
		{
			Time:         now.Add(-10 * time.Minute),
			Model:        "gemini-4-neon",
			Pool:         "Gemini",
			Input:        3.0,
			Output:       1.5,
			Cache:        0.15,
			InputTokens:  1000000,
			OutputTokens: 100000,
			CacheTokens:  1000000,
		},
		{
			Time:         now.Add(-5 * time.Minute),
			Model:        "gemini-unpriced-alpha",
			Pool:         "Gemini",
			InputTokens:  50000,
			OutputTokens: 2000,
			CacheTokens:  10000,
			Unpriced:     true,
		},
		{
			Time:         now.Add(-4 * time.Minute),
			Model:        "gemini-unpriced-alpha",
			Pool:         "Gemini",
			InputTokens:  25000,
			OutputTokens: 1000,
			Unpriced:     true,
		},
		{
			Time:         now.Add(-3 * time.Minute),
			Model:        "",
			Pool:         "Gemini",
			InputTokens:  1000,
			OutputTokens: 500,
			Unpriced:     true,
		},
	}

	total, cutUSD, _, _ := sumWithBuckets(costs, "Gemini", start, end, read, true)
	if total.Unpriced != 3 {
		t.Fatalf("total.Unpriced = %d, want 3", total.Unpriced)
	}
	if cutUSD != 4.65 {
		t.Fatalf("cutUSD = %v, want 4.65", cutUSD)
	}
	byModel := map[string]family.ModelAmount{}
	for _, m := range total.Models {
		byModel[m.Model] = m
	}
	if m, ok := byModel["gemini-unpriced-alpha"]; !ok || m.Unpriced != 2 || m.USD() != 0 || m.InputTokens != 75000 {
		t.Fatalf("expected gemini-unpriced-alpha unpriced=2 $0 in Models, got %+v (all=%+v)", m, total.Models)
	}
	if m, ok := byModel["unknown"]; !ok || m.Unpriced != 1 || m.USD() != 0 {
		t.Fatalf("expected unknown unpriced=1 $0 for empty model name, got %+v (all=%+v)", m, total.Models)
	}
}

func TestCollectHeadlessOrcadDotOrcaPricingAndLedger(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	catalog.Reset()
	t.Cleanup(catalog.Reset)

	const login = "member@example.invalid"
	now := time.Now().Truncate(time.Second)
	issuedAt := now.Add(-2 * time.Hour)
	callAt := now.Add(-15 * time.Minute)
	readAt := now.Add(-1 * time.Minute)
	resetAt := now.Add(4 * 24 * time.Hour)

	var random [32]byte
	rand.Read(random[:])
	viewSum := sha256.Sum256(random[:])
	service, err := family.NewServer([]byte(`[{"name":"home","members":[{"name":"one"}],"viewers":["`+hex.EncodeToString(viewSum[:])+`"]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.Now = func() time.Time { return issuedAt }
	invite, err := service.Invite("home", "one", login, false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(service)
	defer srv.Close()
	if err := family.Join(t.Context(), srv.URL, invite, login); err != nil {
		t.Fatal(err)
	}
	service.Now = func() time.Time { return now }
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	permit, err := client.Check(t.Context(), login, now)
	if err != nil {
		t.Fatal(err)
	}

	// Write a real headless Linux orcad slot under ~/.orca/agy-sessions/<slot>
	// with gemini-4-helium, gemini-4-neon, and gemini-3.5-flash-lite calls.
	slot := filepath.Join(home, ".orca", "agy-sessions", "aca13fe2b0e47a27f0a014ae5fa5dbec")
	if err := os.MkdirAll(filepath.Join(slot, "conversations"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(slot, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(slot, "conversations", "orcad-conv.db")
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
	type spec struct {
		idx                        int
		model, respID              string
		inTok, outTok, cacheReadTk int
	}
	specs := []spec{
		// gemini-4-helium: $1.5/1M in + $7.5/1M out + $0.075/1M cache = $0.15 + $0.15 + $0.015 = $0.315
		{1, "gemini-4-helium", "resp-orcad-local-01", 100_000, 20_000, 200_000},
		// gemini-4-neon: $3/1M in + $15/1M out + $0.15/1M cache = $0.30 + $0.15 + $0.015 = $0.465
		{2, "gemini-4-neon", "resp-orcad-local-02", 100_000, 10_000, 100_000},
		// gemini-3.5-flash-lite: $0.3/1M in + $2.5/1M out + $0.03/1M cache = $0.03 + $0.025 + $0.003 = $0.058
		{3, "gemini-3.5-flash-lite", "resp-orcad-local-03", 100_000, 10_000, 100_000},
	}
	const prefix = "I1223 05:21:59.521010      84 "
	logText := prefix + "server_oauth.go:390] applyAuthResult: email=" + login + ", authMethod=consumer, quotaProject=\n"
	for _, s := range specs {
		exec("INSERT INTO gen_metadata VALUES(?,?)", s.idx, field(1, field(19, []byte(s.model))))
		u := binary.AppendUvarint([]byte{16}, uint64(s.inTok))
		u = binary.AppendUvarint(append(u, 24), uint64(s.outTok))
		u = binary.AppendUvarint(append(u, 40), uint64(s.cacheReadTk))
		u = append(u, field(11, []byte(s.respID))...)
		meta := field(1, binary.AppendUvarint([]byte{8}, uint64(callAt.Unix())))
		meta = append(meta, field(8, binary.AppendUvarint([]byte{8}, uint64(callAt.Unix()+1)))...)
		meta = append(meta, field(9, u)...)
		meta = append(meta, field(20, append([]byte{24}, byte(s.idx)))...)
		exec("INSERT INTO steps VALUES(?,?)", s.idx, meta)
		logText += prefix + "http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0xdeadbeef ResponseID: " + s.respID + "\n"
	}
	if err := os.WriteFile(filepath.Join(slot, "log", "acp-server-20261223_052159-20154.log"), []byte(logText), 0600); err != nil {
		t.Fatal(err)
	}

	cards := []provider.SubscriptionQuota{{
		Provider: "agy-cli",
		User:     login,
		ReadAt:   &readAt,
		Windows: []provider.QuotaWindow{
			{Name: "7 days", Pool: "Gemini", Used: 25, ResetsAt: &resetAt},
			{Family: "Gemini", Pool: "Gemini", Model: "gemini-4-helium"},
			{Family: "Gemini", Pool: "Gemini", Model: "gemini-4-neon"},
			{Family: "Gemini", Pool: "Gemini", Model: "gemini-3.5-flash-lite"},
		},
	}}

	snap := Collect(permit, login, now, cards)
	if len(snap.Windows) != 1 {
		t.Fatalf("expected 1 pool window, got %+v", snap.Windows)
	}
	w := snap.Windows[0]
	wantUSD := 0.315 + 0.465 + 0.058
	if w.Unpriced != 0 || math.Abs(w.Amount.USD()-wantUSD) > 1e-6 {
		t.Fatalf("unexpected collected amount: unpriced=%d usd=%.6f (want %.6f) models=%+v", w.Unpriced, w.Amount.USD(), wantUSD, w.Models)
	}
	if len(w.Models) != 3 {
		t.Fatalf("expected 3 priced models in snapshot, got %+v", w.Models)
	}
	ledgerPath := filepath.Join(appdir.Config(), "family-verified-calls.json")
	rawLedger, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatalf("expected family-verified-calls.json to be written at %s: %v", ledgerPath, err)
	}
	var ledger struct {
		Accounts map[string]map[string]struct {
			Model string `json:"model"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(rawLedger, &ledger); err != nil {
		t.Fatalf("invalid family-verified-calls.json: %v", err)
	}
	totalStored := 0
	for _, calls := range ledger.Accounts {
		totalStored += len(calls)
	}
	if totalStored != 3 {
		t.Fatalf("expected 3 calls in family-verified-calls.json, got %d (%+v)", totalStored, ledger.Accounts)
	}
}
