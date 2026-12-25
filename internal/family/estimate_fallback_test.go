package family

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFiveTierEstimateFallbackAndBiasMetadata(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }

	// Tier 1: aligned
	t.Run("tier1_aligned", func(t *testing.T) {
		pool := Pool{
			Name:     "Gemini",
			Used:     fPtr(20),
			AtRead:   400,
			Coverage: "complete",
			Total:    Amount{Input: 400},
		}
		res := (*Server)(nil).resolvePoolEstimateLocal("Ultra-A", &pool)
		if res.Value != 2000 || res.Basis != EstimateBasisAligned || res.Bias != EstimateBiasNormal || res.Note != "" {
			t.Fatalf("unexpected tier1 result: %+v", res)
		}
	})

	// Tier 2: live_at_read across all bias combinations
	t.Run("tier2_live_at_read_combinations", func(t *testing.T) {
		cases := []struct {
			name     string
			pool     Pool
			wantVal  float64
			wantBias string
			wantNote string
		}{
			{
				name: "recovered_and_stale_waiting_and_behind",
				pool: Pool{
					Name:             "Gemini",
					Used:             fPtr(19.323385),
					AtRead:           382.5317,
					Reason:           "recovered",
					Coverage:         "partial",
					Issues:           []string{"stale", "waiting"},
					QuotaBehindUsage: true,
					Total:            Amount{Input: 382.5317, Incomplete: true},
				},
				wantVal:  1979.63,
				wantBias: EstimateBiasUncertain,
				wantNote: "偏差待校 · 额度回升且有成员未同步",
			},
			{
				name: "recovered_only",
				pool: Pool{
					Name:     "Gemini",
					Used:     fPtr(20),
					AtRead:   360,
					Reason:   "recovered",
					Coverage: "complete",
					Total:    Amount{Input: 360},
				},
				wantVal:  1800,
				wantBias: EstimateBiasUncertain,
				wantNote: "偏差待校 · 周期内额度曾回升",
			},
			{
				name: "incomplete_only",
				pool: Pool{
					Name:     "Gemini",
					Used:     fPtr(25),
					AtRead:   250,
					Reason:   "coverage",
					Coverage: "partial",
					Issues:   []string{"waiting"},
					Total:    Amount{Input: 250, Incomplete: true},
				},
				wantVal:  1000,
				wantBias: EstimateBiasLow,
				wantNote: "可能偏低 · 有成员未上报/久未同步",
			},
			{
				name: "behind_usage_only",
				pool: Pool{
					Name:             "Gemini",
					Used:             fPtr(20),
					AtRead:           300,
					Coverage:         "complete",
					QuotaBehindUsage: true,
					Total:            Amount{Input: 350},
				},
				wantVal:  1500,
				wantBias: EstimateBiasUncertain,
				wantNote: "按上次读数折算 · 额度待追平",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res := (*Server)(nil).resolvePoolEstimateLocal("Group-A", &tc.pool)
				if res.Basis != EstimateBasisLiveAtRead || math.Abs(res.Value-tc.wantVal) > 0.01 || res.Bias != tc.wantBias || res.Note != tc.wantNote {
					t.Fatalf("got %+v, want val=%v basis=%s bias=%s note=%q", res, tc.wantVal, EstimateBasisLiveAtRead, tc.wantBias, tc.wantNote)
				}
			})
		}
	})

	// Tier 3: live_total (atRead == 0)
	t.Run("tier3_live_total_combinations", func(t *testing.T) {
		// Pro-177 shape: atRead==0, not behind, stale member -> low
		proPool := Pool{
			Name:     "Gemini",
			Used:     fPtr(100),
			Coverage: "partial",
			Reason:   "coverage",
			Issues:   []string{"stale"},
			Total:    Amount{Input: 41.49, Incomplete: true},
		}
		resPro := (*Server)(nil).resolvePoolEstimateLocal("Pro-A", &proPool)
		if resPro.Value != 41.49 || resPro.Basis != EstimateBasisLiveTotal || resPro.Bias != EstimateBiasLow || resPro.Note != "可能偏低 · 有成员未上报/久未同步" {
			t.Fatalf("unexpected Pro live_total result: %+v", resPro)
		}

		// Behind + complete -> high
		behindComplete := Pool{
			Name:             "Gemini",
			Used:             fPtr(20),
			Coverage:         "complete",
			QuotaBehindUsage: true,
			Total:            Amount{Input: 50},
		}
		resHigh := (*Server)(nil).resolvePoolEstimateLocal("Group-B", &behindComplete)
		if resHigh.Value != 250 || resHigh.Basis != EstimateBasisLiveTotal || resHigh.Bias != EstimateBiasHigh || resHigh.Note != "可能偏高 · 额度落后于用量" {
			t.Fatalf("unexpected behind+complete live_total result: %+v", resHigh)
		}

		// Behind + incomplete/recovered -> uncertain
		behindPartial := Pool{
			Name:             "Gemini",
			Used:             fPtr(20),
			Coverage:         "partial",
			Issues:           []string{"stale"},
			QuotaBehindUsage: true,
			Total:            Amount{Input: 50, Incomplete: true},
		}
		resUnc := (*Server)(nil).resolvePoolEstimateLocal("Group-C", &behindPartial)
		if resUnc.Value != 250 || resUnc.Basis != EstimateBasisLiveTotal || resUnc.Bias != EstimateBiasUncertain || resUnc.Note != "偏差待校 · 额度落后且记录不全" {
			t.Fatalf("unexpected behind+partial live_total result: %+v", resUnc)
		}
	})

	// Tier 4: cycle_history (observations fallback when live used==0 or recovered <1%)
	t.Run("tier4_cycle_history", func(t *testing.T) {
		obsUSD := 360.0
		pool := Pool{
			Name:   "Gemini",
			Used:   fPtr(0.4),
			Reason: "recovered",
			Total:  Amount{Input: 360},
			Observations: []QuotaObservation{
				{At: 1000, Used: 10, USD: fPtr(180)},
				{At: 2000, Used: 20, USD: &obsUSD},
				{At: 3000, Used: 0.4, USD: &obsUSD},
			},
		}
		res := (*Server)(nil).resolvePoolEstimateLocal("Group-D", &pool)
		if res.Value != 1800 || res.Basis != EstimateBasisCycleHistory || res.Bias != EstimateBiasUncertain || res.Note != "参考估值 · 沿用本周期历史" {
			t.Fatalf("unexpected tier4 cycle_history result: %+v", res)
		}
	})

	// Tier 5a: prior_cycle (History explicit estimate)
	t.Run("tier5a_prior_cycle", func(t *testing.T) {
		pool := Pool{
			Name: "Gemini",
			Used: fPtr(0),
			History: []Closed{
				{Start: 100, End: 200, Estimate: 1920.5, Amount: Amount{Input: 900}},
			},
		}
		res := (*Server)(nil).resolvePoolEstimateLocal("Group-E", &pool)
		if res.Value != 1920.5 || res.Basis != EstimateBasisPriorCycle || res.Bias != EstimateBiasUncertain || res.Note != "历史参考 · 沿用上周期" {
			t.Fatalf("unexpected tier5a prior_cycle result: %+v", res)
		}
	})

	// Tier 5b: plan_history (same capacityX preferred, then capacity scaling, then 0 when truly none)
	t.Run("tier5b_plan_history_exact_and_scaled", func(t *testing.T) {
		caps := map[string]map[string]float64{
			"Pro-A":   {"Gemini": 1, "Claude & GPT": 1},
			"Pro-B":   {"Gemini": 1, "Claude & GPT": 1},
			"Ultra-A": {"Gemini": 20, "Claude & GPT": 20},
			"Ultra-B": {"Gemini": 20},
		}
		reports := []Report{
			{
				Group: "Pro-A",
				Pools: []Pool{
					{Name: "Gemini", Read: 5000, Estimate: 41.49, EstimateBasis: EstimateBasisLiveTotal, EstimateBias: EstimateBiasLow},
					{Name: "Claude & GPT", Read: 5000},
				},
			},
			{
				Group: "Pro-B",
				Pools: []Pool{
					{Name: "Gemini", Read: 6000, Used: fPtr(0.44), QuotaOnly: true},
					{Name: "Claude & GPT", Read: 6000, Used: fPtr(0), QuotaOnly: true},
				},
			},
			{
				Group: "Ultra-A",
				Pools: []Pool{
					{Name: "Gemini", Read: 7000, Estimate: 1979.63, EstimateBasis: EstimateBasisLiveAtRead, EstimateBias: EstimateBiasLow},
				},
			},
		}
		applyCrossFamilyPlanEstimates(reports, caps)
		// Pro-B Gemini (1x) MUST prefer Pro-A Gemini (1x = $41.49) over Ultra-A scaled (20x).
		proBGem := reports[1].Pools[0]
		if proBGem.Estimate != 41.49 || proBGem.EstimateBasis != EstimateBasisPlanHistory || proBGem.EstimateBias != EstimateBiasUncertain || proBGem.EstimateNote != "参考估值 · 沿用同档位历史" {
			t.Fatalf("Pro-B Gemini plan_history mismatch: %+v", proBGem)
		}
		// Claude & GPT has zero data across all families -> stays 0.
		if reports[1].Pools[1].Estimate != 0 || reports[1].Pools[1].EstimateBasis != "" {
			t.Fatalf("expected 0 for pool with no live/history data anywhere, got %+v", reports[1].Pools[1])
		}

		// Capacity-scaled case: Ultra-B (20x) when ONLY Pro-A (1x = $41.49) exists -> 41.49 * 20 = $829.80.
		scaledReports := []Report{
			{Group: "Pro-A", Pools: []Pool{{Name: "Gemini", Read: 5000, Estimate: 41.49, EstimateBasis: EstimateBasisLiveTotal}}},
			{Group: "Ultra-B", Pools: []Pool{{Name: "Gemini", Read: 6000, Used: fPtr(0)}}},
		}
		applyCrossFamilyPlanEstimates(scaledReports, caps)
		if scaledReports[1].Pools[0].Estimate != 829.8 || scaledReports[1].Pools[0].EstimateBasis != EstimateBasisPlanHistory {
			t.Fatalf("expected capacity-scaled 829.80, got %+v", scaledReports[1].Pools[0])
		}
	})
}

func TestMemberEstimateMetaHeaderGateAndLegacyDisallowUnknownFields(t *testing.T) {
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
			t.Fatalf("admin %s: %v", req.Action, err)
		}
		return res
	}

	adminCall(AdminRequest{Action: "create", Name: "Pro-Source"})
	adminCall(AdminRequest{Action: "create", Name: "Pro-Target"})
	srcFam, dstFam := "Pro-Source", "Pro-Target"
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000, Product: "1x-Pro"}
	aliasA, aliasB := "源成员", "目标成员"
	adminCall(AdminRequest{Action: "add", Email: "src@example.invalid", Source: "self", Intent: "active", Family: &srcFam, Alias: &aliasA, Term: term})
	adminCall(AdminRequest{Action: "add", Email: "dst@example.invalid", Source: "self", Intent: "active", Family: &dstFam, Alias: &aliasB, Term: term})
	adminCall(AdminRequest{Action: "capacity", Name: srcFam, Pool: "Gemini", CapacityX: new(1.0)})
	adminCall(AdminRequest{Action: "capacity", Name: dstFam, Pool: "Gemini", CapacityX: new(1.0)})

	srv := httptest.NewServer(manager)
	defer srv.Close()

	redeem := func(email string) redemption {
		t.Helper()
		inv := adminCall(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/redeem", nil)
		req.Header.Set("Authorization", "Bearer "+identityTag(inv[:64], email))
		req.Header.Set("X-Magpie-Family-History", "allow")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out redemption
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&out) != nil {
			t.Fatalf("redeem %s failed: %d", email, res.StatusCode)
		}
		return out
	}

	srcCred := redeem("src@example.invalid")
	dstCred := redeem("dst@example.invalid")

	base := time.UnixMilli(max(srcCred.Permit.From, dstCred.Permit.From)).Add(10 * time.Minute).Truncate(time.Second)
	manager.service.Now = func() time.Time { return base }
	reset := base.Add(72 * time.Hour)

	// Upload recovered snapshot on Pro-Source: $41.49 at 100% used.
	snap := weekly(base, reset, 100, 41.49)
	snap.Windows[0].Codes = []string{srcCred.Permit.Code}
	snap.Windows[0].Recovered = true
	rawSnap, _ := json.Marshal(snap)
	upReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawSnap))
	upReq.RemoteAddr = "127.0.0.1:50001"
	upReq.Header.Set("Authorization", "Bearer "+srcCred.Upload)
	upReq.Header.Set("Content-Type", "application/json")
	upRec := httptest.NewRecorder()
	manager.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusNoContent || upRec.Body.Len() != 0 {
		t.Fatalf("/v1/usage must return 204 empty body, got %d %q", upRec.Code, upRec.Body.String())
	}

	// Push quota snapshot on Pro-Target (0.5% used, $0 reported -> Tier 5b plan_history from Pro-Source!).
	usedDst := 0.5
	adminCall(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{{
			Family: dstFam,
			Pool:   "Gemini",
			Used:   &usedDst,
			Reset:  reset.UnixMilli(),
			Read:   base.UnixMilli(),
			Source: "vps-gcp-agy",
		}},
	})

	// Strict legacy agy-usage 0.4.6-0.4.11 response schema (NO estimateBasis/estimateBias/estimateNote).
	type legacyMemberLimit struct {
		Reset     int64   `json:"reset"`
		CapacityX float64 `json:"capacityX,omitempty"`
		Estimate  float64 `json:"estimate,omitempty"`
	}
	type legacyMemberPool struct {
		Name             string             `json:"name"`
		Start            int64              `json:"start,omitempty"`
		Used             *float64           `json:"used,omitempty"`
		SessionUsed      *float64           `json:"sessionUsed,omitempty"`
		SessionReset     int64              `json:"sessionReset,omitempty"`
		Read             int64              `json:"read"`
		Reset            int64              `json:"reset"`
		CapacityX        float64            `json:"capacityX,omitempty"`
		Estimate         float64            `json:"estimate,omitempty"`
		AtRead           float64            `json:"atRead,omitempty"`
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	}
	type legacyMemberReport struct {
		Group         string                       `json:"group"`
		Now           int64                        `json:"now"`
		UploadAllowed bool                         `json:"uploadAllowed"`
		Pools         []legacyMemberPool           `json:"pools"`
		Members       []memberRow                  `json:"members"`
		Limits        map[string]legacyMemberLimit `json:"limits,omitempty"`
	}

	const reportType = "application/vnd.magpie.family-report+json"

	// 1. Legacy client (NO X-Magpie-Family-Estimate-Meta header) on BOTH Pro-Source & Pro-Target:
	// MUST receive non-zero fallback estimate AND strictly omit the 3 new meta fields so DisallowUnknownFields passes!
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"src_recovered", srcCred.Upload},
		{"dst_plan_history", dstCred.Upload},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Accept", reportType)
		req.Header.Set("X-Magpie-Family-Metrics", "1")
		req.Header.Set("X-Magpie-Family-Limits", "1")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s legacy check failed: %d %s", tc.name, rec.Code, rec.Body.String())
		}
		raw := rec.Body.Bytes()
		for _, forbidden := range []string{`"estimateBasis"`, `"estimateBias"`, `"estimateNote"`} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatalf("%s legacy response MUST NOT contain %s without header; body=%s", tc.name, forbidden, string(raw))
			}
		}
		var legacy legacyMemberReport
		if err := decode(raw, &legacy); err != nil {
			t.Fatalf("%s failed strict DisallowUnknownFields legacy decode: %v\nbody=%s", tc.name, err, string(raw))
		}
		if len(legacy.Pools) != 1 || legacy.Pools[0].Estimate != 41.49 || legacy.Limits["Gemini"].Estimate != 41.49 {
			t.Fatalf("%s expected fallback estimate 41.49 in legacy response, got pools=%+v limits=%+v", tc.name, legacy.Pools, legacy.Limits)
		}
	}

	// 2. New client WITH X-Magpie-Family-Estimate-Meta: 1 receives basis/bias/note on pools[i],
	// while limits[pool] keeps only reset/capacityX/estimate for strict agy-usage 0.4.12 compatibility.
	for _, tc := range []struct {
		name      string
		token     string
		wantBasis string
		wantBias  string
		wantNote  string
	}{
		{"src_recovered", srcCred.Upload, EstimateBasisLiveAtRead, EstimateBiasUncertain, "偏差待校 · 周期内额度曾回升"},
		{"dst_plan_history", dstCred.Upload, EstimateBasisPlanHistory, EstimateBiasUncertain, "参考估值 · 沿用同档位历史"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Accept", reportType)
		req.Header.Set("X-Magpie-Family-Metrics", "1")
		req.Header.Set("X-Magpie-Family-Limits", "1")
		req.Header.Set(hdrEstimateMeta, "1")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s meta check failed: %d", tc.name, rec.Code)
		}
		var got memberReport
		if err := decode(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s decode failed: %v", tc.name, err)
		}
		p := got.Pools[0]
		lim := got.Limits["Gemini"]
		if p.Estimate != 41.49 || p.EstimateBasis != tc.wantBasis || p.EstimateBias != tc.wantBias || p.EstimateNote != tc.wantNote {
			t.Fatalf("%s pool meta mismatch: %+v", tc.name, p)
		}
		if lim.Estimate != 41.49 {
			t.Fatalf("%s limit estimate mismatch: %+v", tc.name, lim)
		}
	}

	// 3. Admin endpoints (/v1/admin/reports & /v1/agent/overview & /v1/agent/families) ALWAYS return the 3 fields!
	adminRepReq := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	adminRepReq.RemoteAddr = "127.0.0.1:41234"
	adminRepReq.Header.Set("Authorization", "Bearer "+manager.key)
	adminRepReq.Header.Set("Accept", auditMediaType)
	adminRepRec := httptest.NewRecorder()
	manager.ServeHTTP(adminRepRec, adminRepReq)
	if adminRepRec.Code != 200 {
		t.Fatalf("/v1/admin/reports failed: %d", adminRepRec.Code)
	}
	var adminReps AdminReports
	if err := decode(adminRepRec.Body.Bytes(), &adminReps); err != nil {
		t.Fatalf("admin reports decode failed: %v", err)
	}
	var foundSrc, foundDst bool
	for _, r := range adminReps.Reports {
		if r.Group == srcFam {
			p := r.Pools[0]
			if p.Estimate != 41.49 || p.EstimateBasis != EstimateBasisLiveAtRead || p.EstimateBias != EstimateBiasUncertain {
				t.Fatalf("admin src pool mismatch: %+v", p)
			}
			foundSrc = true
		}
		if r.Group == dstFam {
			p := r.Pools[0]
			if p.Estimate != 41.49 || p.EstimateBasis != EstimateBasisPlanHistory || p.EstimateBias != EstimateBiasUncertain || p.EstimateNote != "参考估值 · 沿用同档位历史" {
				t.Fatalf("admin dst pool mismatch: %+v", p)
			}
			foundDst = true
		}
	}
	if !foundSrc || !foundDst {
		t.Fatalf("missing expected families in admin reports")
	}

	agentReq := httptest.NewRequest(http.MethodGet, "/v1/agent/families/Pro-Target", nil)
	agentReq.RemoteAddr = "127.0.0.1:41235"
	agentReq.Header.Set("Authorization", "Bearer "+manager.key)
	agentRec := httptest.NewRecorder()
	manager.ServeHTTP(agentRec, agentReq)
	if agentRec.Code != 200 {
		t.Fatalf("/v1/agent/families/Pro-Target failed: %d %s", agentRec.Code, agentRec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Family struct {
				Pools []struct {
					Estimate      float64 `json:"estimate"`
					EstimateBasis string  `json:"estimateBasis"`
					EstimateBias  string  `json:"estimateBias"`
					EstimateNote  string  `json:"estimateNote"`
				} `json:"pools"`
			} `json:"family"`
		} `json:"data"`
	}
	if err := json.Unmarshal(agentRec.Body.Bytes(), &env); err != nil || !env.OK || len(env.Data.Family.Pools) != 1 {
		t.Fatalf("unexpected agent response: err=%v body=%s", err, agentRec.Body.String())
	}
	ap := env.Data.Family.Pools[0]
	if ap.Estimate != 41.49 || ap.EstimateBasis != EstimateBasisPlanHistory || ap.EstimateBias != EstimateBiasUncertain || ap.EstimateNote != "参考估值 · 沿用同档位历史" {
		t.Fatalf("agent pool meta mismatch: %+v", ap)
	}
}
