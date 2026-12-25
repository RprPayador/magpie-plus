package family

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCxLiPrejoinIncidentReproAndUsageSinceAntiRebound(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	adminCall := func(req AdminRequest) AdminResult {
		t.Helper()
		if req.Action != "list" {
			req.Revision = manager.book.Revision
		}
		res, err := manager.handle(req)
		if err != nil {
			t.Fatalf("admin %s failed: %v", req.Action, err)
		}
		return res
	}

	const groupName = "Ultra-095"
	ownerEmail := "owner095@example.invalid"
	adminCall(AdminRequest{Action: "create", Name: groupName, OwnerEmail: &ownerEmail})
	adminCall(AdminRequest{Action: "capacity", Name: groupName, Pool: "Gemini", CapacityX: new(20.0)})

	fam := groupName
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 20000, Product: "20x-Ultra"}
	addMember := func(email, alias string, exempt bool, limitX float64) {
		t.Helper()
		a := alias
		ex := exempt
		req := AdminRequest{
			Action:   "add",
			Email:    email,
			Source:   "self",
			Intent:   "active",
			Family:   &fam,
			Alias:    &a,
			ViewOnly: &ex,
			Term:     term,
		}
		if limitX > 0 {
			req.QuotaLimitX = &limitX
		}
		adminCall(req)
	}

	addMember(ownerEmail, "095", false, 0)
	addMember("ldd@example.invalid", "ldd", false, 5)
	addMember("yuhan@example.invalid", "yuhan", false, 5)
	addMember("basilia@example.invalid", "Basilia", true, 0) // exempt member must NOT paralyze audit!
	addMember("cxli@example.invalid", "cx li", false, 5)

	srv := httptest.NewServer(manager)
	defer srv.Close()

	// Anchor cycle start 50 hours before cx li joins (matching 12-20 21:40 -> 12-22 23:40).
	cycleStart := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC) // 22:00 +08:00
	cycleReset := cycleStart.Add(Week)
	joinAt := cycleStart.Add(49*time.Hour + 40*time.Minute) // 2026-12-22 23:40 +08:00
	clock := cycleStart.Add(10 * time.Minute)
	manager.service.Now = func() time.Time { return clock }

	redeem := func(email string, history bool) redemption {
		t.Helper()
		inv := adminCall(AdminRequest{Action: "invite", Email: email, History: history}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], email))
		if history {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out redemption
		if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&out) != nil {
			t.Fatalf("redeem %s failed: status=%d", email, res.StatusCode)
		}
		return out
	}

	upload := func(token string, snap Snapshot) {
		t.Helper()
		raw, _ := json.Marshal(snap)
		req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload failed: status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	ownerCred := redeem(ownerEmail, true)
	lddCred := redeem("ldd@example.invalid", true)
	yuhanCred := redeem("yuhan@example.invalid", true)

	// Record 12 steady observations over the first 48h where total/used ≈ $2,100.
	// Step 1..12: owner climbs from $42 (2%) to $395, ldd=$6.26, yuhan=$10.69 -> total=$411.95 at 19.62% (~$2,100).
	for step := 1; step <= 12; step++ {
		clock = cycleStart.Add(time.Duration(step*4) * time.Hour)
		frac := float64(step) / 12.0
		ownerUSD := math.Round(395.0*frac*100) / 100
		lddUSD := math.Round(6.26*frac*100) / 100
		yuhanUSD := math.Round(10.69*frac*100) / 100
		usedPct := math.Round((ownerUSD+lddUSD+yuhanUSD)/2100.0*10000) / 100 // ~2100 steady baseline

		sOwner := weekly(clock, cycleReset, usedPct, ownerUSD)
		sOwner.Windows[0].Codes = []string{ownerCred.Permit.Code}
		upload(ownerCred.Upload, sOwner)

		if step <= 10 {
			// Leave ldd stale after step 10 to match stale=true in the real incident.
			sLdd := weekly(clock, cycleReset, usedPct, lddUSD)
			sLdd.Windows[0].Codes = []string{lddCred.Permit.Code}
			upload(lddCred.Upload, sLdd)
		}

		sYuhan := weekly(clock, cycleReset, usedPct, yuhanUSD)
		sYuhan.Windows[0].Codes = []string{yuhanCred.Permit.Code}
		upload(yuhanCred.Upload, sYuhan)
	}

	// Simulate quota recovery + official used = 21.83% shortly after cx li joins.
	clock = joinAt
	cxliCred := redeem("cxli@example.invalid", true)

	// Record Permit bytes before anything else to guarantee zero Permit mutation later.
	accessBeforeBytes, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Advance to 23:55 (15m after join). Owner uploads with recovered=true & used=21.83%.
	clock = joinAt.Add(15 * time.Minute)
	sOwnerFinal := weekly(clock, cycleReset, 21.83, 395.0)
	sOwnerFinal.Windows[0].Codes = []string{ownerCred.Permit.Code}
	sOwnerFinal.Windows[0].Recovered = true
	upload(ownerCred.Upload, sOwnerFinal)

	// cx li uploads 54 pre-join 30-min buckets ($673.74) + 1 post-join bucket (23:30..00:00, $0.29)
	// + 2009 unpriced calls + $574 polluted models!
	prejoinStart := cycleStart.Add(30 * time.Minute)
	buckets := make([]UsageBucket, 0, 55)
	perBucket := 673.74 / 54.0
	var preSum float64
	for i := range 54 {
		bAt := prejoinStart.Add(time.Duration(i) * 30 * time.Minute).Unix()
		amt := math.Round(perBucket*10000) / 10000
		if i == 53 {
			amt = math.Round((673.74-preSum)*10000) / 10000
		}
		preSum += amt
		buckets = append(buckets, UsageBucket{
			At:           bAt,
			Input:        amt * 0.5,
			Output:       amt * 0.4,
			Cache:        amt * 0.1,
			InputTokens:  10000,
			OutputTokens: 2000,
			CacheTokens:  50000,
		})
	}
	postBucketAt := (joinAt.Unix() / BucketSeconds) * BucketSeconds // 23:30:00 bucket (end = 00:00 > 23:40!)
	buckets = append(buckets, UsageBucket{
		At:           postBucketAt,
		Input:        0.10,
		Output:       0.15,
		Cache:        0.04,
		InputTokens:  1000,
		OutputTokens: 300,
		CacheTokens:  4000,
	})
	var totIn, totOut, totCache float64
	var totInTok, totOutTok, totCacheTok int64
	for _, b := range buckets {
		totIn += b.Input
		totOut += b.Output
		totCache += b.Cache
		totInTok += b.InputTokens
		totOutTok += b.OutputTokens
		totCacheTok += b.CacheTokens
	}
	usedNow := 21.83
	cxliSnap := Snapshot{
		Basis: Basis,
		At:    clock.UnixMilli(),
		Windows: []Window{{
			Pool:      "Gemini",
			Codes:     []string{cxliCred.Permit.Code},
			Read:      clock.UnixMilli(),
			Reset:     cycleReset.UnixMilli(),
			Used:      &usedNow,
			Recovered: true,
			Last:      clock.UnixMilli(),
			AtRead:    totIn + totOut + totCache,
			Buckets:   buckets,
			Amount: Amount{
				Input:        totIn,
				Output:       totOut,
				Cache:        totCache,
				InputTokens:  totInTok,
				OutputTokens: totOutTok,
				CacheTokens:  totCacheTok,
				Unpriced:     2009,
				Incomplete:   true,
				Models: []ModelAmount{{
					Model:  "gemini-4-neon",
					Amount: Amount{Input: 300, Output: 240, Cache: 34, Unpriced: 2009},
				}},
			},
		}},
	}
	upload(cxliCred.Upload, cxliSnap)

	// --- ASSERTIONS PART 1: Incident Reproduction (before usageSince cleanup) ---
	fetchAdminReports := func() AdminReports {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
		req.RemoteAddr = "127.0.0.1:41000"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Accept", auditMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/admin/reports failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminReports
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode admin reports: %v", err)
		}
		return out
	}

	adminReps := fetchAdminReports()
	if len(adminReps.Reports) != 1 || len(adminReps.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected admin reports: %+v", adminReps)
	}
	pool := adminReps.Reports[0].Pools[0]

	// Verify inflated estimate (~$4,970) gets EstimateBiasHigh (NEVER EstimateBiasLow!).
	if pool.Estimate < 4500 {
		t.Fatalf("expected inflated polluted estimate >$4,500, got %.2f", pool.Estimate)
	}
	if pool.EstimateBias != EstimateBiasHigh {
		t.Fatalf("expected estimateBias=%q under $4,976 pre-join pollution, got %q (note=%q)", EstimateBiasHigh, pool.EstimateBias, pool.EstimateNote)
	}
	if !strings.Contains(pool.EstimateNote, "偏高") || !strings.Contains(pool.EstimateNote, "旧账") {
		t.Fatalf("expected estimateNote to warn about high/pre-join old spend, got %q", pool.EstimateNote)
	}

	// Verify audit did NOT collapse to "limited" and surfaced all 3 structured anomaly signals.
	if pool.Audit == nil {
		t.Fatal("expected non-nil pool.Audit")
	}
	if pool.Audit.Status == "limited" {
		t.Fatalf("audit MUST NOT return status=limited under $4,976 anomaly: %+v", pool.Audit)
	}
	if pool.Audit.Status != "review" {
		t.Fatalf("expected audit.Status=review, got %q (%+v)", pool.Audit.Status, pool.Audit)
	}
	var hasEstAnomaly, hasPrejoin, hasUnpriced bool
	for _, sig := range pool.Audit.Signals {
		switch sig.Kind {
		case "estimate_anomaly":
			hasEstAnomaly = true
		case "prejoin_pollution":
			if sig.Member == "cxli@example.invalid" && strings.Contains(sig.Detail, "cx li") {
				hasPrejoin = true
			}
		case "unpriced_gap":
			if sig.Member == "cxli@example.invalid" {
				hasUnpriced = true
			}
		}
	}
	if !hasEstAnomaly || !hasPrejoin || !hasUnpriced {
		t.Fatalf("missing required audit signals: est=%v prejoin=%v unpriced=%v; signals=%+v",
			hasEstAnomaly, hasPrejoin, hasUnpriced, pool.Audit.Signals)
	}

	// Verify /v1/agent/overview alerts include estimate_anomaly, prejoin_pollution, and unpriced_gap.
	fetchOverviewAlerts := func() map[string]bool {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/overview", nil)
		req.RemoteAddr = "127.0.0.1:41001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/agent/overview failed: %d %s", rec.Code, rec.Body.String())
		}
		var env struct {
			OK   bool `json:"ok"`
			Data struct {
				Alerts []agentAlert `json:"alerts"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.OK {
			t.Fatalf("invalid overview response: %v %s", err, rec.Body.String())
		}
		codes := map[string]bool{}
		for _, a := range env.Data.Alerts {
			codes[a.Code] = true
		}
		return codes
	}
	alertCodes := fetchOverviewAlerts()
	for _, wantCode := range []string{"estimate_anomaly", "prejoin_pollution", "unpriced_gap"} {
		if !alertCodes[wantCode] {
			t.Fatalf("expected alert %q in /v1/agent/overview, got %v", wantCode, alertCodes)
		}
	}

	// Verify agy-usage 0.4.12 & legacy 0.4.6-0.4.11 strict DisallowUnknownFields decode even during anomaly,
	// and verify publicQuotaAudit anonymizes Member email -> alias ("cx li") with zero email leak!
	for _, metaHeader := range []bool{true, false} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+ownerCred.Upload)
		req.Header.Set("Accept", "application/vnd.magpie.family-report+json")
		req.Header.Set("X-Magpie-Family-Limits", "1")
		if metaHeader {
			req.Header.Set("X-Magpie-Family-Metrics", "1")
			req.Header.Set(hdrEstimateMeta, "1")
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/v1/check (meta=%v) failed: %d", metaHeader, rec.Code)
		}
		rawBody := rec.Body.Bytes()
		if bytes.Contains(rawBody, []byte("cxli@example.invalid")) {
			t.Fatalf("member /v1/check leaked member email in payload: %s", string(rawBody))
		}
		dec := json.NewDecoder(bytes.NewReader(rawBody))
		dec.DisallowUnknownFields()
		var rep memberReport
		if err := dec.Decode(&rep); err != nil {
			t.Fatalf("memberReport strict decode (meta=%v) failed: %v\nbody=%s", metaHeader, err, string(rawBody))
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			t.Fatalf("trailing data in memberReport: %v", err)
		}
		if metaHeader {
			if rep.Pools[0].EstimateBias != EstimateBiasHigh {
				t.Fatalf("expected member 0.4.12 EstimateBias=high, got %+v", rep.Pools[0])
			}
		} else {
			if rep.Pools[0].Audit == nil || rep.Pools[0].Audit.Status != "review" {
				t.Fatalf("expected anonymized audit status=review on limits check, got %+v", rep.Pools[0].Audit)
			}
			foundAliased := slices.ContainsFunc(rep.Pools[0].Audit.Signals, func(s QuotaSignal) bool {
				return s.Kind == "prejoin_pollution" && s.Member == "cx li"
			})
			if !foundAliased {
				t.Fatalf("expected publicQuotaAudit to map prejoin_pollution member to 'cx li', got %+v", rep.Pools[0].Audit.Signals)
			}
		}
	}

	// --- ASSERTIONS PART 2: PATCH /v1/agent/customers/5 usageSince (dryRun + live scrub + anti-rebound) ---
	patchUsageSince := func(usageSince int64, dryRun bool) (int, map[string]any) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{
			"usageSince":       usageSince,
			"expectedRevision": manager.currentRevision(),
			"dryRun":           dryRun,
		})
		req := httptest.NewRequest(http.MethodPatch, "/v1/agent/customers/5", bytes.NewReader(payload))
		req.RemoteAddr = "127.0.0.1:41002"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 2a. dryRun must NOT mutate book or ledger.
	code, dryResp := patchUsageSince(joinAt.UnixMilli(), true)
	if code != http.StatusOK || dryResp["ok"] != true {
		t.Fatalf("dryRun PATCH usageSince failed: %d %+v", code, dryResp)
	}
	if manager.book.Customers[4].UsageSince != 0 {
		t.Fatalf("dryRun mutated customer.UsageSince: %d", manager.book.Customers[4].UsageSince)
	}

	// 2b. Live PATCH sets usageSince and immediately scrubs ledger + quota-*.jsonl without touching access.json!
	code, liveResp := patchUsageSince(joinAt.UnixMilli(), false)
	if code != http.StatusOK || liveResp["ok"] != true {
		t.Fatalf("live PATCH usageSince failed: %d %+v", code, liveResp)
	}
	dataMap := liveResp["data"].(map[string]any)
	if dataMap["scrubbed"] != true {
		t.Fatalf("expected scrubbed=true on live PATCH usageSince, got %+v", dataMap)
	}

	// Verify access.json (and Permit) was NEVER modified!
	accessAfterBytes, err := os.ReadFile(filepath.Join(dir, "access.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(accessBeforeBytes, accessAfterBytes) {
		t.Fatalf("usageSince MUST NOT touch access.json / Permit!")
	}

	// Verify report IMMEDIATELY recovered BEFORE any new upload from cx li!
	cleanReps := fetchAdminReports()
	cleanPool := cleanReps.Reports[0].Pools[0]
	var cxliAfter Member
	for _, m := range cleanPool.Members {
		if m.Name == "cxli@example.invalid" {
			cxliAfter = m
			break
		}
	}
	if math.Abs(cxliAfter.USD()-0.29) > 1e-4 {
		t.Fatalf("expected cx li USD=0.29 immediately after usageSince scrub, got %.4f", cxliAfter.USD())
	}
	if cxliAfter.Unpriced != 0 || len(cxliAfter.Models) != 0 {
		t.Fatalf("expected cx li unpriced=0 and polluted models cleared, got unpriced=%d models=%+v", cxliAfter.Unpriced, cxliAfter.Models)
	}
	if cleanPool.Estimate < 1800 || cleanPool.Estimate > 2200 {
		t.Fatalf("expected Ultra-095 estimate restored to $1,800-$2,200, got %.2f (bias=%s note=%q)", cleanPool.Estimate, cleanPool.EstimateBias, cleanPool.EstimateNote)
	}
	if cleanPool.EstimateBias == EstimateBiasHigh {
		t.Fatalf("cleaned pool should no longer be EstimateBiasHigh: bias=%s note=%q", cleanPool.EstimateBias, cleanPool.EstimateNote)
	}
	cleanAlerts := fetchOverviewAlerts()
	if cleanAlerts["prejoin_pollution"] || cleanAlerts["estimate_anomaly"] || cleanAlerts["unpriced_gap"] {
		t.Fatalf("expected anomaly alerts cleared after scrub, still got %v", cleanAlerts)
	}

	// 2c. Anti-rebound: cx li sends another heartbeat 5 minutes later STILL carrying the 54 pre-join $673.74 buckets
	// plus an additional $0.16 in the post-join bucket ($0.45 post-join total) + 2009 unpriced!
	clock = clock.Add(5 * time.Minute)
	reboundSnap := cxliSnap
	reboundSnap.At = clock.UnixMilli()
	reboundSnap.Windows = slices.Clone(cxliSnap.Windows)
	reboundSnap.Windows[0].Read = clock.UnixMilli()
	reboundSnap.Windows[0].Last = clock.UnixMilli()
	reboundSnap.Windows[0].Buckets = slices.Clone(buckets)
	reboundSnap.Windows[0].Buckets[len(buckets)-1].Input += 0.16
	reboundSnap.Windows[0].Input += 0.16
	reboundSnap.Windows[0].AtRead += 0.16
	upload(cxliCred.Upload, reboundSnap)

	afterReboundReps := fetchAdminReports()
	afterReboundPool := afterReboundReps.Reports[0].Pools[0]
	var cxliRebound Member
	for _, m := range afterReboundPool.Members {
		if m.Name == "cxli@example.invalid" {
			cxliRebound = m
			break
		}
	}
	if math.Abs(cxliRebound.USD()-0.45) > 1e-4 {
		t.Fatalf("anti-rebound failed: expected cx li USD=0.45 after repeat upload, got %.4f", cxliRebound.USD())
	}
	if cxliRebound.Unpriced != 0 || cxliRebound.Retained {
		t.Fatalf("expected clean post-join state without retained/unpriced bounce, got unpriced=%d retained=%v", cxliRebound.Unpriced, cxliRebound.Retained)
	}
	if afterReboundPool.Estimate < 1800 || afterReboundPool.Estimate > 2200 {
		t.Fatalf("estimate bounced out of steady band after repeat upload: %.2f", afterReboundPool.Estimate)
	}

	// 2d. Verify clearing usageSince=0 succeeds.
	code, clearResp := patchUsageSince(0, false)
	if code != http.StatusOK || clearResp["ok"] != true || manager.book.Customers[4].UsageSince != 0 {
		t.Fatalf("failed to clear usageSince=0: code=%d resp=%+v", code, clearResp)
	}
}

func TestEstimateBiasDirectionMatrix(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }
	steadyObs := []QuotaObservation{
		{At: 1000, Used: 5, USD: fPtr(100)},  // $2000
		{At: 2000, Used: 10, USD: fPtr(202)}, // $2020
		{At: 3000, Used: 15, USD: fPtr(297)}, // $1980
		{At: 4000, Used: 20, USD: fPtr(400)}, // $2000 -> median = $2000
	}

	cases := []struct {
		name         string
		pool         Pool
		wantBias     string
		wantContains string
	}{
		{
			name: "baseline_drop_low_over_20pct",
			pool: Pool{
				Name:         "Gemini",
				Used:         fPtr(20),
				AtRead:       300, // $1500 vs $2000 (-25%)
				Reason:       "recovered",
				Coverage:     "partial",
				Issues:       []string{"stale"},
				Total:        Amount{Input: 300, Incomplete: true},
				Observations: steadyObs,
			},
			wantBias:     EstimateBiasLow,
			wantContains: "偏低",
		},
		{
			name: "baseline_spike_high_over_30pct_even_when_recovered_and_stale",
			pool: Pool{
				Name:         "Gemini",
				Used:         fPtr(20),
				AtRead:       560, // $2800 vs $2000 (+40%)
				Reason:       "recovered",
				Coverage:     "partial",
				Issues:       []string{"stale"},
				Total:        Amount{Input: 560, Incomplete: true},
				Observations: steadyObs,
			},
			wantBias:     EstimateBiasHigh,
			wantContains: "明显偏高",
		},
		{
			name: "single_member_missing_no_baseline_is_low",
			pool: Pool{
				Name:     "Gemini",
				Used:     fPtr(25),
				AtRead:   250,
				Reason:   "coverage",
				Coverage: "partial",
				Issues:   []string{"waiting"},
				Total:    Amount{Input: 250, Incomplete: true},
			},
			wantBias:     EstimateBiasLow,
			wantContains: "可能偏低",
		},
		{
			name: "recovered_only_no_baseline_is_uncertain_not_low",
			pool: Pool{
				Name:     "Gemini",
				Used:     fPtr(20),
				AtRead:   360,
				Reason:   "recovered",
				Coverage: "complete",
				Total:    Amount{Input: 360},
			},
			wantBias:     EstimateBiasUncertain,
			wantContains: "周期内额度曾回升",
		},
		{
			name: "pure_quota_behind_usage_live_total_is_high",
			pool: Pool{
				Name:             "Gemini",
				Used:             fPtr(20),
				Coverage:         "complete",
				QuotaBehindUsage: true,
				Total:            Amount{Input: 50},
			},
			wantBias:     EstimateBiasHigh,
			wantContains: "可能偏高",
		},
		{
			name: "steady_aligned_within_band_is_normal",
			pool: Pool{
				Name:         "Gemini",
				Used:         fPtr(20),
				AtRead:       405, // $2025 vs $2000 (+1.25%)
				Coverage:     "complete",
				Total:        Amount{Input: 405},
				Observations: steadyObs,
			},
			wantBias:     EstimateBiasNormal,
			wantContains: "",
		},
		{
			name: "recovered_near_steady_median_within_5pct_is_uncertain_reference",
			pool: Pool{
				Name:         "Gemini",
				Used:         fPtr(20),
				AtRead:       404, // $2020 (+1%)
				Reason:       "recovered",
				Coverage:     "partial",
				Issues:       []string{"stale"},
				Total:        Amount{Input: 404, Incomplete: true},
				Observations: steadyObs,
			},
			wantBias:     EstimateBiasUncertain,
			wantContains: "接近周期稳态",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := (*Server)(nil).resolvePoolEstimateLocal("Ultra-Test", &tc.pool)
			if res.Bias != tc.wantBias {
				t.Fatalf("got bias=%q note=%q, want bias=%q (contains %q)", res.Bias, res.Note, tc.wantBias, tc.wantContains)
			}
			if tc.wantContains == "" && res.Note != "" {
				t.Fatalf("expected empty note, got %q", res.Note)
			}
			if tc.wantContains != "" && !strings.Contains(res.Note, tc.wantContains) {
				t.Fatalf("note %q does not contain %q", res.Note, tc.wantContains)
			}
		})
	}
}

func TestExemptMemberDoesNotParalyzeQuotaAudit(t *testing.T) {
	dir := t.TempDir()
	srv, err := NewServer([]byte(`[{"name":"Ultra-Ex","members":[{"name":"alice"},{"name":"basilia","viewOnly":true}]}]`), dir)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := base.Add(Week)
	used := 10.0
	for i := 1; i <= 4; i++ {
		at := base.Add(time.Duration(i*5) * time.Minute)
		u := float64(i) * 10.0
		usd := float64(i) * 100.0
		entry := sample{
			At: at.UnixMilli(),
			Window: Window{
				Pool:   "Gemini",
				Codes:  []string{"0123456789abcdef"},
				Read:   at.UnixMilli(),
				Reset:  reset.UnixMilli(),
				Used:   &u,
				Last:   at.UnixMilli(),
				AtRead: usd,
				Amount: Amount{
					Input:  usd,
					Models: []ModelAmount{{Model: carbon, Amount: Amount{Input: usd}}},
				},
			},
		}
		if err := srv.recordQuota("Ultra-Ex", "alice", entry); err != nil {
			t.Fatal(err)
		}
		used = u
	}
	lastAt := base.Add(20 * time.Minute).UnixMilli()
	pool := &Pool{
		Name:  "Gemini",
		Start: base.UnixMilli(),
		Reset: reset.UnixMilli(),
		Read:  lastAt,
		Used:  &used,
		Members: []Member{
			{
				Name:     "alice",
				At:       lastAt,
				Codes:    []string{"0123456789abcdef"},
				Coverage: "complete",
				Amount:   Amount{Input: 400, Models: []ModelAmount{{Model: carbon, Amount: Amount{Input: 400}}}},
			},
			{
				Name:     "basilia",
				Coverage: "exempt",
				Reasons:  []string{"exempt"},
			},
		},
		Total: Amount{Input: 400},
	}

	qIn := srv.quotaInput("Ultra-Ex", pool, 10, 300)
	if qIn.Limited {
		t.Fatalf("exempt member should NOT force quotaInput.Limited=true: %+v", qIn)
	}
	if len(qIn.Members) != 1 || qIn.Members[0].Name != "alice" {
		t.Fatalf("expected only non-exempt member in quotaInput.Members, got %+v", qIn.Members)
	}
	audits := analyzeQuota([]QuotaInput{qIn})
	if len(audits) != 1 || audits[0].Status != "ok" || audits[0].Samples < 3 {
		t.Fatalf("expected exempt member not to paralyze audit calibration, got %+v", audits)
	}
}

func TestPartialEarlyCoverageObservationsDoNotPoisonBaseline(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }
	cycleStart := int64(1797600000000)
	cycleReset := cycleStart + weekMS
	ownerFirstAt := cycleStart + 40*3600*1000

	// 27 early observations before owner (095, $412) reported: only ldd+yuhan ($6-$16) at 15-20% -> $40-$84!
	obs := make([]QuotaObservation, 0, 40)
	for i := range 27 {
		at := cycleStart + int64(i+1)*3600*1000
		obs = append(obs, QuotaObservation{At: at, Used: 18.0 + float64(i)*0.1, USD: fPtr(15.0)})
	}
	// 10 steady observations after owner reported: $420-$447 at 21-22.2% -> ~$2,010.
	for i := range 10 {
		at := ownerFirstAt + int64(i)*300*1000
		used := 21.0 + float64(i)*0.12
		usdVal := used / 100.0 * 2010.0
		obs = append(obs, QuotaObservation{At: at, Used: used, USD: fPtr(usdVal)})
	}

	usedNow := 22.23
	members := []Member{
		{Name: "owner095@example.invalid", Alias: "095", Coverage: "complete", Amount: Amount{Input: 412.49}},
		{Name: "yuhan@example.invalid", Alias: "yuhan", Coverage: "complete", Amount: Amount{Input: 10.69}},
		{Name: "ldd@example.invalid", Alias: "ldd", Coverage: "stale", Amount: Amount{Input: 6.26}},
		{Name: "cxli@example.invalid", Alias: "cx li", Coverage: "complete", Amount: Amount{Input: 18.12}},
	}
	points := []QuotaPoint{
		{Name: "ldd@example.invalid", At: cycleStart + 3600*1000, Window: Window{Read: cycleStart + 3600*1000}},
		{Name: "owner095@example.invalid", At: ownerFirstAt, Window: Window{Read: ownerFirstAt}},
	}

	// Owner re-redeemed a device mid-cycle (joinAt > cycleStart + 6h) — must NOT be treated as a late joiner!
	memberJoinAt := map[string]int64{
		"owner095@example.invalid": ownerFirstAt,
		"cxli@example.invalid":     ownerFirstAt - 3600*1000,
	}
	baseline, count := poolCycleBaselineEstimateFromData(obs, nil, members, points, cycleStart, cycleReset, &usedNow, memberJoinAt, "owner095@example.invalid")
	if count != 10 || baseline < 1950 || baseline > 2070 {
		t.Fatalf("expected steady baseline ~$2010 (excluding 27 partial-coverage $84 points even when owner re-redeemed mid-cycle), got baseline=%.2f count=%d", baseline, count)
	}

	// Verify resolvePoolEstimateLocal (without points) also ignores the $84 partial-coverage points.
	pool := Pool{
		Name:         "Gemini",
		Start:        cycleStart,
		Reset:        cycleReset,
		Used:         &usedNow,
		Reason:       "recovered",
		Coverage:     "partial",
		Issues:       []string{"stale"},
		Total:        Amount{Input: 447.56, Incomplete: true},
		Members:      members,
		Observations: obs,
	}
	res := (*Server)(nil).resolvePoolEstimateLocal("Ultra-095", &pool)
	if res.Bias == EstimateBiasHigh {
		t.Fatalf("clean $2013 Ultra-095 must NOT be flagged EstimateBiasHigh by early $84 partial points: %+v", res)
	}
}
