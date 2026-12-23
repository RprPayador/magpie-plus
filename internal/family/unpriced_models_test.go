package family

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUnpricedModelsPreservedMergedAndSurfaced(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 30, 0, 0, time.UTC)
	reset := now.Add(4 * 24 * time.Hour).UnixMilli()
	dir := t.TempDir()

	managed, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}

	rev := managed.book.Revision
	createFam := func(body map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/v1/agent/families", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Authorization", "Bearer "+managed.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		managed.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/agent/families status=%d body=%s", rec.Code, rec.Body.String())
		}
		var env struct{ Revision int }
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		rev = env.Revision
	}
	createFam(map[string]any{
		"name":             "Ultra-Test",
		"capacities":       map[string]float64{"Gemini": 20},
		"expectedRevision": rev,
	})

	memberEmail := "member-unpriced@example.test"
	addCustBody, _ := json.Marshal(map[string]any{
		"email":            memberEmail,
		"salutation":       "测试成员",
		"alias":            "MemberU",
		"family":           "Ultra-Test",
		"source":           "test",
		"intent":           "高",
		"expectedRevision": rev,
		"order": map[string]any{
			"start":   "2026-12-01",
			"end":     "2027-01-01",
			"fen":     10000,
			"product": "Ultra",
		},
	})
	reqCust := httptest.NewRequest(http.MethodPost, "/v1/agent/customers", bytes.NewReader(addCustBody))
	reqCust.RemoteAddr = "127.0.0.1:54321"
	reqCust.Header.Set("Authorization", "Bearer "+managed.key)
	reqCust.Header.Set("Content-Type", "application/json")
	recCust := httptest.NewRecorder()
	managed.ServeHTTP(recCust, reqCust)
	if recCust.Code != http.StatusOK {
		t.Fatalf("POST /v1/agent/customers status=%d body=%s", recCust.Code, recCust.Body.String())
	}
	managed.service.Now = func() time.Time { return now }

	// Issue two device invites (Device 1 + Device 2) and redeem both.
	issueAndRedeem := func(mode, label string) (string, Permit) {
		t.Helper()
		invReqBody, _ := json.Marshal(map[string]any{
			"action":      "issue",
			"email":       memberEmail,
			"mode":        mode,
			"deviceLabel": label,
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/agent/invites", bytes.NewReader(invReqBody))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Authorization", "Bearer "+managed.key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		managed.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("issue invite status=%d body=%s", rec.Code, rec.Body.String())
		}
		var env struct {
			Data struct {
				Invite string `json:"inviteCode"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || len(env.Data.Invite) != 80 {
			t.Fatalf("bad invite payload: %s", rec.Body.String())
		}
		secret := env.Data.Invite[:64]
		redeemReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		redeemReq.RemoteAddr = "127.0.0.1:54321"
		redeemReq.Header.Set("Authorization", "Bearer "+identityTag(secret, memberEmail))
		redeemRec := httptest.NewRecorder()
		managed.ServeHTTP(redeemRec, redeemReq)
		if redeemRec.Code != http.StatusOK {
			t.Fatalf("redeem status=%d body=%s", redeemRec.Code, redeemRec.Body.String())
		}
		var redeemed redemption
		if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil {
			t.Fatal(err)
		}
		return redeemed.Upload, redeemed.Permit
	}

	tok1, perm1 := issueAndRedeem("replace", "设备 1")
	tok2, perm2 := issueAndRedeem("add_device", "设备 2")

	// Advance clock past permit.From so read/last timestamps fall inside the grant.
	now = now.Add(10 * time.Minute)
	managed.service.Now = func() time.Time { return now }

	// Device 1 uploads $4.68 of gemini-4-neon + 12 unpriced calls of gemini-mystery-x ($0, 0 tokens).
	used := 25.0
	snap1 := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{perm1.Code},
			Read:   now.Add(-time.Minute).UnixMilli(),
			Reset:  reset,
			Used:   &used,
			Last:   now.Add(-2 * time.Minute).UnixMilli(),
			AtRead: 4.68,
			Amount: Amount{
				Input:      3.46,
				Output:     0.30,
				Cache:      0.92,
				Unpriced:   12,
				Incomplete: true,
				Models: []ModelAmount{
					{Model: "gemini-4-neon", Amount: Amount{Input: 3.46, Output: 0.30, Cache: 0.92}},
					{Model: "gemini-mystery-x", Amount: Amount{Unpriced: 12}},
				},
			},
		}},
	}
	// Device 2 uploads $2.26 of gemini-4-neon + 52 unpriced calls of gemini-mystery-x
	// + 15 unpriced calls of gemini-mystery-y (all $0, 0 tokens).
	snap2 := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{perm2.Code},
			Read:   now.Add(-time.Minute).UnixMilli(),
			Reset:  reset,
			Used:   &used,
			Last:   now.Add(-2 * time.Minute).UnixMilli(),
			AtRead: 2.26,
			Amount: Amount{
				Input:      1.74,
				Output:     0.29,
				Cache:      0.23,
				Unpriced:   67,
				Incomplete: true,
				Models: []ModelAmount{
					{Model: "gemini-4-neon", Amount: Amount{Input: 1.74, Output: 0.29, Cache: 0.23}},
					{Model: "gemini-mystery-x", Amount: Amount{Unpriced: 52}},
					{Model: "gemini-mystery-y", Amount: Amount{Unpriced: 15}},
				},
			},
		}},
	}
	for idx, item := range []struct {
		tok  string
		snap Snapshot
	}{{tok1, snap1}, {tok2, snap2}} {
		raw, _ := json.Marshal(item.snap)
		req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("Authorization", "Bearer "+item.tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		managed.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload device %d status=%d body=%s", idx+1, rec.Code, rec.Body.String())
		}
	}

	// 1. Verify /v1/agent/customers surfaces merged unpriced=79 and both unpriced models
	//    on the pool usage AND per-device breakdown.
	reqCustomers := httptest.NewRequest(http.MethodGet, "/v1/agent/customers", nil)
	reqCustomers.RemoteAddr = "127.0.0.1:54321"
	reqCustomers.Header.Set("Authorization", "Bearer "+managed.key)
	recCustomers := httptest.NewRecorder()
	managed.ServeHTTP(recCustomers, reqCustomers)
	if recCustomers.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/customers status=%d body=%s", recCustomers.Code, recCustomers.Body.String())
	}
	var custEnv struct {
		OK   bool `json:"ok"`
		Data struct {
			Customers []agentCustomerView `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recCustomers.Body.Bytes(), &custEnv); err != nil || !custEnv.OK || len(custEnv.Data.Customers) != 1 {
		t.Fatalf("bad customers payload: %s", recCustomers.Body.String())
	}
	c := custEnv.Data.Customers[0]
	if len(c.Usage.Pools) != 1 {
		t.Fatalf("expected 1 pool usage, got %+v", c.Usage.Pools)
	}
	pu := c.Usage.Pools[0]
	if pu.Unpriced != 79 {
		t.Fatalf("merged pool unpriced = %d, want 79", pu.Unpriced)
	}
	if len(pu.UnpricedModels) != 2 ||
		pu.UnpricedModels[0].Model != "gemini-mystery-x" || pu.UnpricedModels[0].Count != 64 ||
		pu.UnpricedModels[1].Model != "gemini-mystery-y" || pu.UnpricedModels[1].Count != 15 {
		t.Fatalf("merged unpricedModels = %+v, want [gemini-mystery-x:64, gemini-mystery-y:15]", pu.UnpricedModels)
	}

	// 2. Verify /v1/agent/alerts outputs unpriced_gap naming both models and counts.
	reqAlerts := httptest.NewRequest(http.MethodGet, "/v1/agent/alerts", nil)
	reqAlerts.RemoteAddr = "127.0.0.1:54321"
	reqAlerts.Header.Set("Authorization", "Bearer "+managed.key)
	recAlerts := httptest.NewRecorder()
	managed.ServeHTTP(recAlerts, reqAlerts)
	if recAlerts.Code != http.StatusOK {
		t.Fatalf("GET /v1/agent/alerts status=%d body=%s", recAlerts.Code, recAlerts.Body.String())
	}
	bodyAlerts := recAlerts.Body.String()
	for _, want := range []string{"unpriced_gap", "模型 gemini-mystery-x ×64", "模型 gemini-mystery-y ×15"} {
		if !strings.Contains(bodyAlerts, want) {
			t.Fatalf("GET /v1/agent/alerts missing %q in body:\n%s", want, bodyAlerts)
		}
	}

	// 3. Verify strict backward compatibility with agy-usage 0.4.12 DisallowUnknownFields()
	//    on POST /v1/check with metrics, limits, and estimate-meta headers.
	type agy0412ModelAmount struct {
		Model        string  `json:"model"`
		Input        float64 `json:"input"`
		Output       float64 `json:"output"`
		Cache        float64 `json:"cache"`
		InputTokens  int64   `json:"inputTokens,omitempty"`
		OutputTokens int64   `json:"outputTokens,omitempty"`
		CacheTokens  int64   `json:"cacheTokens,omitempty"`
		Unpriced     int     `json:"unpriced"`
		Incomplete   bool    `json:"incomplete"`
		Overlap      bool    `json:"overlap,omitempty"`
	}
	type agy0412MemberUse struct {
		Pool              string               `json:"pool"`
		At                int64                `json:"at"`
		Retained          bool                 `json:"retained,omitempty"`
		TotalTokens       int64                `json:"totalTokens,omitempty"`
		EstimatedTokens   bool                 `json:"estimatedTokens,omitempty"`
		WindowPct         *float64             `json:"windowPct,omitempty"`
		WindowPctBasis    string               `json:"windowPctBasis,omitempty"`
		SharePct          *float64             `json:"sharePct,omitempty"`
		TimelineSource    string               `json:"timelineSource,omitempty"`
		Timeline          []MemberPoint        `json:"timeline,omitempty"`
		QuotaLimitX       float64              `json:"quotaLimitX,omitempty"`
		QuotaLimitPct     float64              `json:"quotaLimitPct,omitempty"`
		QuotaLimitUsedPct *float64             `json:"quotaLimitUsedPct,omitempty"`
		OverQuotaLimit    bool                 `json:"overQuotaLimit,omitempty"`
		Input             float64              `json:"input"`
		Output            float64              `json:"output"`
		Cache             float64              `json:"cache"`
		InputTokens       int64                `json:"inputTokens,omitempty"`
		OutputTokens      int64                `json:"outputTokens,omitempty"`
		CacheTokens       int64                `json:"cacheTokens,omitempty"`
		Unpriced          int                  `json:"unpriced"`
		Incomplete        bool                 `json:"incomplete"`
		Overlap           bool                 `json:"overlap,omitempty"`
		Models            []agy0412ModelAmount `json:"models,omitempty"`
	}
	type agy0412MemberRow struct {
		Name          string             `json:"name"`
		You           bool               `json:"you,omitempty"`
		ViewOnly      bool               `json:"viewOnly,omitempty"`
		QuotaLimitX   float64            `json:"quotaLimitX,omitempty"`
		QuotaLimitPct float64            `json:"quotaLimitPct,omitempty"`
		Usage         []agy0412MemberUse `json:"usage"`
	}
	type agy0412MemberPool struct {
		Name             string             `json:"name"`
		Start            int64              `json:"start,omitempty"`
		Used             *float64           `json:"used,omitempty"`
		SessionUsed      *float64           `json:"sessionUsed,omitempty"`
		SessionReset     int64              `json:"sessionReset,omitempty"`
		Read             int64              `json:"read"`
		Reset            int64              `json:"reset"`
		CapacityX        float64            `json:"capacityX,omitempty"`
		Estimate         float64            `json:"estimate,omitempty"`
		EstimateBasis    string             `json:"estimateBasis,omitempty"`
		EstimateBias     string             `json:"estimateBias,omitempty"`
		EstimateNote     string             `json:"estimateNote,omitempty"`
		AtRead           float64            `json:"atRead,omitempty"`
		Reason           string             `json:"reason,omitempty"`
		Recovered        bool               `json:"recovered,omitempty"`
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	}
	type agy0412Limit struct {
		Reset     int64   `json:"reset"`
		CapacityX float64 `json:"capacityX,omitempty"`
		Estimate  float64 `json:"estimate,omitempty"`
	}
	type agy0412Report struct {
		Group         string                  `json:"group"`
		Now           int64                   `json:"now"`
		UploadAllowed bool                    `json:"uploadAllowed"`
		Pools         []agy0412MemberPool     `json:"pools"`
		Members       []agy0412MemberRow      `json:"members"`
		Limits        map[string]agy0412Limit `json:"limits,omitempty"`
	}

	checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	checkReq.RemoteAddr = "127.0.0.1:54321"
	checkReq.Header.Set("Authorization", "Bearer "+tok1)
	checkReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	checkReq.Header.Set("X-Magpie-Family-Metrics", "1")
	checkReq.Header.Set("X-Magpie-Family-Limits", "1")
	checkReq.Header.Set("X-Magpie-Family-Estimate-Meta", "1")
	checkRec := httptest.NewRecorder()
	managed.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("POST /v1/check status=%d body=%s", checkRec.Code, checkRec.Body.String())
	}
	var strictRep agy0412Report
	dec := json.NewDecoder(bytes.NewReader(checkRec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strictRep); err != nil {
		t.Fatalf("agy-usage 0.4.12 strict decode failed: %v\nbody=%s", err, checkRec.Body.String())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("trailing tokens after strict decode: %v", err)
	}
	if len(strictRep.Members) != 1 || len(strictRep.Members[0].Usage) != 1 {
		t.Fatalf("unexpected member report: %+v", strictRep)
	}
	gotModels := strictRep.Members[0].Usage[0].Models
	foundX := false
	for _, m := range gotModels {
		if m.Model == "gemini-mystery-x" && m.Unpriced == 64 {
			foundX = true
		}
	}
	if !foundX {
		t.Fatalf("expected gemini-mystery-x unpriced=64 in strict /v1/check response, got %+v", gotModels)
	}
}

func TestAuditUnpricedGapUnnamedLegacyClient(t *testing.T) {
	audit := &QuotaAudit{Status: "ok"}
	audit.applyStructuredAnomalies(QuotaInput{
		Group: "Ultra-095",
		Pool:  "Gemini",
		Members: []Member{{
			Name:     "legacy@example.test",
			Alias:    "LegacyMember",
			Coverage: "partial",
			Amount: Amount{
				Input:    2.0,
				Unpriced: 64,
				Models: []ModelAmount{
					{Model: "gemini-4-neon", Amount: Amount{Input: 2.0, Unpriced: 0}},
				},
			},
		}},
		Total: Amount{Input: 2.0, Unpriced: 64},
	})
	if audit.Status != "review" {
		t.Fatalf("audit.Status = %q, want review", audit.Status)
	}
	if len(audit.Signals) != 1 || audit.Signals[0].Kind != "unpriced_gap" {
		t.Fatalf("unexpected signals: %+v", audit.Signals)
	}
	if !strings.Contains(audit.Signals[0].Detail, unpricedUnnamedNote) {
		t.Fatalf("expected unnamed legacy note in signal detail, got %q", audit.Signals[0].Detail)
	}
}
