package family

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var updateContractGolden = flag.Bool("update-contract-golden", false, "regenerate testdata/contract/*.golden.json fixtures")

// Legacy strict-decode wire structs matching historical agy-usage clients.
// These MUST use DisallowUnknownFields() so any ungated server field fails CI immediately.

type legacyBaseReport struct {
	Group         string `json:"group"`
	Now           int64  `json:"now"`
	UploadAllowed bool   `json:"uploadAllowed"`
	Pools         []struct {
		Name  string   `json:"name"`
		Used  *float64 `json:"used,omitempty"`
		Read  int64    `json:"read"`
		Reset int64    `json:"reset"`
	} `json:"pools"`
	Members []struct {
		Name     string `json:"name"`
		You      bool   `json:"you,omitempty"`
		ViewOnly bool   `json:"viewOnly,omitempty"`
		Usage    []struct {
			Pool string `json:"pool"`
			At   int64  `json:"at"`
			Amount
		} `json:"usage"`
	} `json:"members"`
}

type legacyLimitsReport struct {
	Group         string `json:"group"`
	Now           int64  `json:"now"`
	UploadAllowed bool   `json:"uploadAllowed"`
	Pools         []struct {
		Name  string      `json:"name"`
		Used  *float64    `json:"used,omitempty"`
		Read  int64       `json:"read"`
		Reset int64       `json:"reset"`
		Audit *QuotaAudit `json:"audit,omitempty"`
	} `json:"pools"`
	Members []struct {
		Name     string `json:"name"`
		You      bool   `json:"you,omitempty"`
		ViewOnly bool   `json:"viewOnly,omitempty"`
		Usage    []struct {
			Pool string `json:"pool"`
			At   int64  `json:"at"`
			Amount
		} `json:"usage"`
	} `json:"members"`
	Limits map[string]memberLimit `json:"limits,omitempty"`
}

type legacyMetrics0412Report struct {
	Group         string `json:"group"`
	Now           int64  `json:"now"`
	UploadAllowed bool   `json:"uploadAllowed"`
	Pools         []struct {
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
		QuotaSource      string             `json:"quotaSource,omitempty"`
		QuotaReadAt      int64              `json:"quotaReadAt,omitempty"`
		LastUsageAt      int64              `json:"lastUsageAt,omitempty"`
		QuotaBehindUsage bool               `json:"quotaBehindUsage,omitempty"`
		QuotaLagSeconds  int64              `json:"quotaLagSeconds,omitempty"`
		Observations     []QuotaObservation `json:"observations,omitempty"`
		UsageTimeline    []MemberPoint      `json:"usageTimeline,omitempty"`
		Audit            *QuotaAudit        `json:"audit,omitempty"`
	} `json:"pools"`
	Members []struct {
		Name          string  `json:"name"`
		You           bool    `json:"you,omitempty"`
		ViewOnly      bool    `json:"viewOnly,omitempty"`
		QuotaLimitX   float64 `json:"quotaLimitX,omitempty"`
		QuotaLimitPct float64 `json:"quotaLimitPct,omitempty"`
		Usage         []struct {
			Pool              string        `json:"pool"`
			At                int64         `json:"at"`
			TotalTokens       int64         `json:"totalTokens,omitempty"`
			EstimatedTokens   bool          `json:"estimatedTokens,omitempty"`
			WindowPct         *float64      `json:"windowPct,omitempty"`
			WindowPctBasis    string        `json:"windowPctBasis,omitempty"`
			SharePct          *float64      `json:"sharePct,omitempty"`
			TimelineSource    string        `json:"timelineSource,omitempty"`
			Timeline          []MemberPoint `json:"timeline,omitempty"`
			QuotaLimitX       float64       `json:"quotaLimitX,omitempty"`
			QuotaLimitPct     float64       `json:"quotaLimitPct,omitempty"`
			QuotaLimitUsedPct *float64      `json:"quotaLimitUsedPct,omitempty"`
			OverQuotaLimit    bool          `json:"overQuotaLimit,omitempty"`
			Amount
		} `json:"usage"`
	} `json:"members"`
	Limits map[string]memberLimit `json:"limits,omitempty"`
}

type legacyPolicyBase struct {
	IntervalSeconds int            `json:"intervalSeconds"`
	UploadAllowed   bool           `json:"uploadAllowed"`
	Update          *updateRelease `json:"update,omitempty"`
}

type legacyPolicyManualUpgrade struct {
	IntervalSeconds int            `json:"intervalSeconds"`
	UploadAllowed   bool           `json:"uploadAllowed"`
	AutoUpgrade     *bool          `json:"autoUpgrade,omitempty"`
	TargetVersion   string         `json:"targetVersion,omitempty"`
	Update          *updateRelease `json:"update,omitempty"`
}

type legacyRedeemBase struct {
	Upload string `json:"upload"`
	Permit struct {
		Salt       string `json:"salt"`
		Code       string `json:"code"`
		From       int64  `json:"from"`
		Until      int64  `json:"until"`
		FullLedger bool   `json:"fullLedger"`
	} `json:"permit"`
}

type contractFixtureEnv struct {
	srv            *Server
	uploadToken    string
	redeemProofOff string
	redeemProofOn  string
}

func newContractFixtureEnv(t *testing.T) contractFixtureEnv {
	t.Helper()
	dir := t.TempDir()

	resetTime := bjtTime(2026, 12, 27, 17, 37, 26)
	resetMS := resetTime.UnixMilli()
	preTime := bjtTime(2026, 12, 25, 7, 24, 47).UnixMilli()
	postTime := bjtTime(2026, 12, 25, 9, 51, 59)
	postMS := postTime.UnixMilli()

	ownerEmail := "owner-contract@example.invalid"
	preOnlyEmail := "preonly-contract@example.invalid"
	viewerEmail := "viewer-contract@example.invalid"
	cfg := []group{{
		Name:    "Contract-Family",
		Owner:   ownerEmail,
		Viewers: []string{digest(strings.Repeat("v", 64))},
		Members: []memberSpec{
			{Name: ownerEmail, Alias: "主号", QuotaLimitX: 4.0},
			{Name: preOnlyEmail, Alias: "仅重置前"},
			{Name: viewerEmail, Alias: "仅查看", ViewOnly: true},
		},
	}}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfgBytes, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv.capacities = map[string]map[string]float64{
		"Contract-Family": {"Gemini": 20},
	}
	srv.Now = func() time.Time { return postTime }

	uploadToken := strings.Repeat("c", 64)
	uploadTokenDev2 := strings.Repeat("d", 64)
	ownerPermit := Permit{
		Salt:  strings.Repeat("1", 64),
		Code:  strings.Repeat("2", 16),
		From:  resetTime.Add(-Week).UnixMilli(),
		Until: resetTime.Add(Week).UnixMilli(),
	}
	redeemSecretOff := strings.Repeat("a", 64)
	redeemSecretOn := strings.Repeat("b", 64)
	redeemProofOff := identityTag(redeemSecretOff, ownerEmail)
	redeemProofOn := identityTag(redeemSecretOn, ownerEmail)
	redeemPermitOff := Permit{
		Salt:  strings.Repeat("3", 64),
		Code:  strings.Repeat("4", 16),
		From:  postMS,
		Until: resetTime.Add(Week).UnixMilli(),
	}
	redeemPermitOn := Permit{
		Salt:  strings.Repeat("5", 64),
		Code:  strings.Repeat("6", 16),
		From:  postMS,
		Until: resetTime.Add(Week).UnixMilli(),
	}

	ownerID := cfg[0].Members[0].id("Contract-Family")
	preOnlyID := cfg[0].Members[1].id("Contract-Family")
	if err := srv.storeAccess(map[string]authorization{
		ownerID: {
			Devices: []deviceAccess{
				{
					DeviceID: "dev-primary",
					Upload:   digest(uploadToken),
					Permit:   ownerPermit,
					Client:   "agy",
					Version:  "0.4.5",
					LastSeen: postMS,
				},
				{
					DeviceID: "dev-secondary",
					Upload:   digest(uploadTokenDev2),
					Permit:   ownerPermit,
					Client:   "agy",
					Version:  "0.4.5",
					LastSeen: postMS,
				},
				{
					DeviceID: "dev-redeem-off",
					Exchange: digest(redeemProofOff),
					Expires:  postTime.Add(time.Hour).UnixMilli(),
					Permit:   redeemPermitOff,
					History:  true,
				},
				{
					DeviceID: "dev-redeem-on",
					Exchange: digest(redeemProofOn),
					Expires:  postTime.Add(time.Hour).UnixMilli(),
					Permit:   redeemPermitOn,
					History:  true,
				},
			},
		},
		preOnlyID: {
			Devices: []deviceAccess{
				{
					DeviceID: "dev-preonly",
					Upload:   digest(strings.Repeat("e", 64)),
					Permit:   ownerPermit,
					LastSeen: preTime,
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed deterministic release descriptor & policy with manual target for ownerID.
	relDir := filepath.Join(dir, "updates", "agy")
	if err := os.MkdirAll(relDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Seed signed 0.4.5 release so PR #88's fail-closed empty-allowlist guard
	// accepts the legacy 0.4.5 client while keeping 0.4.22's golden fixture exact.
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x42}, ed25519.SeedSize))
	pubHex := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	var pubPtr atomic.Pointer[string]
	pubPtr.Store(&pubHex)
	srv.releasePublicKey = &pubPtr
	v045Bin := []byte("contract-fixture-0.4.5")
	v045SHA := digest(string(v045Bin))
	rel045 := updateRelease{
		Client:    "agy",
		Version:   "0.4.5",
		SHA256:    v045SHA,
		Size:      int64(len(v045Bin)),
		Signature: hex.EncodeToString(ed25519.Sign(priv, releaseSignMessage("agy", "0.4.5", int64(len(v045Bin)), v045SHA))),
	}
	rel045Bytes, err := json.Marshal(rel045)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relDir, "0.4.5.json"), rel045Bytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relDir, "0.4.5.exe"), v045Bin, 0600); err != nil {
		t.Fatal(err)
	}

	binData := []byte("contract-fixture-binary")
	rel := updateRelease{
		Client:    "agy",
		Version:   "0.4.22",
		SHA256:    digest(string(binData)),
		Size:      int64(len(binData)),
		Signature: strings.Repeat("b", 128),
	}
	relBytes, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relDir, "0.4.22.json"), relBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(relDir, "0.4.22.exe"), binData, 0600); err != nil {
		t.Fatal(err)
	}
	pol := storedPolicy{
		IntervalSeconds: 300,
		AutoUpgrade:     false,
		Selected:        map[string]string{"agy": "0.4.22"},
		Targets: map[string]policyTarget{
			ownerID: {Client: "agy", Version: "0.4.22"},
		},
	}
	polBytes, err := json.Marshal(pol)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "policy.json"), polBytes, 0600); err != nil {
		t.Fatal(err)
	}

	// Seed deterministic multi-device + early-reset ledger data.
	ownerPre := UsageBucket{
		At:    bjtTime(2026, 12, 25, 7, 0, 0).Unix(),
		Input: 300, Output: 100, Cache: 0,
		InputTokens: 600000, OutputTokens: 200000, CacheTokens: 100000,
	}
	preOnlyBucket := UsageBucket{
		At:    bjtTime(2026, 12, 25, 5, 30, 0).Unix(),
		Input: 120, Output: 80, Cache: 0,
	}
	ownerPostDev1 := UsageBucket{
		At:    bjtTime(2026, 12, 25, 9, 0, 0).Unix(),
		Input: 40, Output: 25, Cache: 0,
		InputTokens: 70000, OutputTokens: 35000, CacheTokens: 15000,
	}
	ownerPostDev2 := UsageBucket{
		At:    bjtTime(2026, 12, 25, 9, 30, 0).Unix(),
		Input: 20, Output: 15, Cache: 0,
		InputTokens: 30000, OutputTokens: 15000, CacheTokens: 10000,
	}

	saveDev := func(member, devID string, at int64, w Window) {
		t.Helper()
		if err := srv.saveDevice(grant{group: &cfg[0], writer: member}, devID, Snapshot{Basis: Basis, At: at, Windows: []Window{w}}, resetMS-weekMS); err != nil {
			t.Fatalf("saveDevice %s/%s failed: %v", member, devID, err)
		}
	}
	saveDev(ownerEmail, "dev-primary", preTime, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(40.0),
		Last: preTime - 1000, AtRead: 400.0, Buckets: []UsageBucket{ownerPre},
		Amount: Amount{
			Input: 300, Output: 100, Cache: 0,
			InputTokens: 600000, OutputTokens: 200000, CacheTokens: 100000,
			Models: []ModelAmount{{Model: "gemini-2.5-pro", Amount: Amount{Input: 300, Output: 100}}},
		},
	})
	saveDev(preOnlyEmail, "dev-preonly", preTime, Window{
		Pool: "Gemini", Codes: []string{"2222222222222222"}, Read: preTime, Reset: resetMS, Used: testFloatPtr(40.0),
		Last: preTime - 2000, AtRead: 200.0, Buckets: []UsageBucket{preOnlyBucket},
		Amount: Amount{Input: 120, Output: 80, Cache: 0},
	})

	writeOfficialSamples(t, dir, "Contract-Family", "Gemini", []officialQuotaSample{
		{Read: bjtTime(2026, 12, 25, 7, 15, 0).UnixMilli(), Reset: resetMS, Used: 40.0},
		{Read: bjtTime(2026, 12, 25, 8, 0, 0).UnixMilli(), Reset: resetMS, Used: 0.0},
		{Read: postMS, Reset: resetMS, Used: 10.0},
	})

	saveDev(ownerEmail, "dev-primary", postMS, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: postMS, Reset: resetMS, Used: testFloatPtr(10.0),
		Last: postMS - 2000, AtRead: 65.0, Buckets: []UsageBucket{ownerPre, ownerPostDev1},
		Amount: Amount{
			Input: 340, Output: 125, Cache: 0,
			InputTokens: 670000, OutputTokens: 235000, CacheTokens: 115000,
		},
	})
	saveDev(ownerEmail, "dev-secondary", postMS, Window{
		Pool: "Gemini", Codes: []string{"1111111111111111"}, Read: postMS, Reset: resetMS, Used: testFloatPtr(10.0),
		Last: postMS - 1000, AtRead: 35.0, Buckets: []UsageBucket{ownerPostDev2},
		Amount: Amount{
			Input: 20, Output: 15, Cache: 0,
			InputTokens: 30000, OutputTokens: 15000, CacheTokens: 10000,
		},
	})

	return contractFixtureEnv{
		srv:            srv,
		uploadToken:    uploadToken,
		redeemProofOff: redeemProofOff,
		redeemProofOn:  redeemProofOn,
	}
}

func formatCanonicalJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Indent(&buf, bytes.TrimSpace(raw), "", "  "); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, raw)
	}
	buf.WriteByte('\n')
	return buf.Bytes()
}

func assertOrUpdateGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	formatted := formatCanonicalJSON(t, got)
	path := filepath.Join("testdata", "contract", name)
	if *updateContractGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, formatted, 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update-contract-golden to generate)", path, err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), formatted) {
		t.Fatalf("golden mismatch for %s:\n--- want ---\n%s\n--- got ---\n%s", name, want, formatted)
	}
}

func strictDecodeJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing JSON content")
	}
	return nil
}

func injectFutureUnknownFields(t *testing.T, raw []byte) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["futureTopLevelFlag"] = true
	doc["futureTopLevelMeta"] = map[string]any{"version": 99}
	if pools, ok := doc["pools"].([]any); ok {
		for _, p := range pools {
			if pm, ok := p.(map[string]any); ok {
				pm["futurePoolMetric"] = 42.5
			}
		}
	}
	if members, ok := doc["members"].([]any); ok {
		for _, m := range members {
			if mm, ok := m.(map[string]any); ok {
				mm["futureMemberTag"] = "beta"
				if usage, ok := mm["usage"].([]any); ok {
					for _, u := range usage {
						if um, ok := u.(map[string]any); ok {
							um["futureUsageBreakdown"] = []int{1, 2, 3}
						}
					}
				}
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestContractGoldenMatrixAndBidirectionalDecode(t *testing.T) {
	env := newContractFixtureEnv(t)
	const reportType = "application/vnd.magpie.family-report+json"

	doReport := func(headers map[string]string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+env.uploadToken)
		req.Header.Set("Accept", reportType)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/check (%v) status=%d want 200", headers, rec.Code)
		}
		return rec.Body.Bytes()
	}

	doPolicy := func(headers map[string]string) []byte {
		t.Helper()
		helloBytes, _ := json.Marshal(clientHello{Client: "agy", Version: "0.4.5", State: "sent"})
		req := httptest.NewRequest(http.MethodPost, "/v1/policy", bytes.NewReader(helloBytes))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+env.uploadToken)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/policy (%v) status=%d want 200", headers, rec.Code)
		}
		return rec.Body.Bytes()
	}

	doRedeem := func(proof string, historyAllow bool) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		if historyAllow {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
		rec := httptest.NewRecorder()
		env.srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /v1/redeem (history=%v) status=%d want 200", historyAllow, rec.Code)
		}
		// Normalize ephemeral upload key for deterministic golden comparison while preserving exact key set.
		var raw map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if key, ok := raw["upload"].(string); !ok || len(key) != 64 {
			t.Fatalf("expected 64-char upload token, got %q", raw["upload"])
		}
		raw["upload"] = strings.Repeat("f", 64)
		normalized, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		return normalized
	}

	// 1. /v1/redeem: X-Magpie-Family-History (absent vs allow)
	t.Run("redeem_history_off", func(t *testing.T) {
		body := doRedeem(env.redeemProofOff, false)
		assertOrUpdateGolden(t, "redeem_history_off.golden.json", body)
		var legacy legacyRedeemBase
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy strict decode failed: %v", err)
		}
		var current redemption
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &current); err != nil {
			t.Fatalf("permissive decode failed: %v", err)
		}
		if current.Permit.HistoryFrom != 0 {
			t.Fatalf("expected historyFrom=0 without header, got %d", current.Permit.HistoryFrom)
		}
	})

	t.Run("redeem_history_allow", func(t *testing.T) {
		body := doRedeem(env.redeemProofOn, true)
		assertOrUpdateGolden(t, "redeem_history_allow.golden.json", body)
		var legacy legacyRedeemBase
		if err := strictDecodeJSON(body, &legacy); err == nil {
			t.Fatalf("expected legacy strict decode to reject historyFrom when X-Magpie-Family-History: allow is set")
		}
		var current redemption
		if err := strictDecodeJSON(body, &current); err != nil {
			t.Fatalf("current strict decode failed: %v", err)
		}
		if current.Permit.HistoryFrom == 0 {
			t.Fatalf("expected non-zero historyFrom with X-Magpie-Family-History: allow")
		}
		var tolerant redemption
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &tolerant); err != nil {
			t.Fatalf("permissive decode failed: %v", err)
		}
		if tolerant.Permit.HistoryFrom != current.Permit.HistoryFrom {
			t.Fatalf("permissive decode lost historyFrom")
		}
	})

	// 2. /v1/check (report): full capability header matrix
	t.Run("report_legacy_base", func(t *testing.T) {
		body := doReport(nil)
		assertOrUpdateGolden(t, "report_legacy_base.golden.json", body)
		var legacy legacyBaseReport
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy base strict decode failed: %v", err)
		}
		var tolerant memberReport
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &tolerant); err != nil {
			t.Fatalf("permissive decode failed: %v", err)
		}
	})

	t.Run("report_limits_only", func(t *testing.T) {
		body := doReport(map[string]string{"X-Magpie-Family-Limits": "1"})
		assertOrUpdateGolden(t, "report_limits_only.golden.json", body)
		var legacy legacyLimitsReport
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy limits strict decode failed: %v", err)
		}
		if len(legacy.Limits) == 0 {
			t.Fatalf("expected report.Limits to be populated for (Metrics=0, Limits=1)")
		}
		if len(legacy.Pools) == 0 || legacy.Pools[0].Audit == nil {
			t.Fatalf("expected pools[0].audit to be populated for (Metrics=0, Limits=1)")
		}
	})

	t.Run("report_devices_without_metrics", func(t *testing.T) {
		body := doReport(map[string]string{"X-Magpie-Family-Devices": "1"})
		assertOrUpdateGolden(t, "report_devices_without_metrics.golden.json", body)
		if bytes.Contains(body, []byte(`"deviceCount"`)) {
			t.Fatalf("Devices=1 without Metrics must NOT leak deviceCount: %s", body)
		}
		var legacy legacyBaseReport
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy base strict decode failed on Devices=1 without Metrics: %v", err)
		}
	})

	t.Run("report_presence_without_metrics", func(t *testing.T) {
		body := doReport(map[string]string{hdrPresence: "1"})
		assertOrUpdateGolden(t, "report_presence_without_metrics.golden.json", body)
		for _, forbidden := range []string{`"online"`, `"lastSeen"`, `"clientState"`} {
			if bytes.Contains(body, []byte(forbidden)) {
				t.Fatalf("Presence=1 without Metrics must NOT leak %s: %s", forbidden, body)
			}
		}
		var legacy legacyBaseReport
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy base strict decode failed on Presence=1 without Metrics: %v", err)
		}
	})

	var metrics1OnlyBody []byte
	t.Run("report_metrics1_only", func(t *testing.T) {
		body := doReport(map[string]string{"X-Magpie-Family-Metrics": "1"})
		metrics1OnlyBody = body
		assertOrUpdateGolden(t, "report_metrics1_only.golden.json", body)
		var legacy legacyMetrics0412Report
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("0.4.12 strict decode failed on Metrics=1: %v", err)
		}
		if len(legacy.Limits) == 0 {
			t.Fatalf("expected report.Limits to be populated for (Metrics=1, Limits=0)")
		}
		if legacy.Pools[0].Audit != nil {
			t.Fatalf("expected pools[0].audit to be nil for (Metrics=1, Limits=0)")
		}
		for _, forbidden := range []string{`"deviceCount"`, `"estimateBasis"`, `"estimateBias"`, `"estimateNote"`, `"earlyResetCount"`, `"preReset"`} {
			if bytes.Contains(body, []byte(forbidden)) {
				t.Fatalf("Metrics=1 only leaked %s", forbidden)
			}
		}
	})

	t.Run("report_metrics1_limits1", func(t *testing.T) {
		body := doReport(map[string]string{
			"X-Magpie-Family-Metrics": "1",
			"X-Magpie-Family-Limits":  "1",
		})
		assertOrUpdateGolden(t, "report_metrics1_limits1.golden.json", body)
		if !bytes.Equal(formatCanonicalJSON(t, body), formatCanonicalJSON(t, metrics1OnlyBody)) {
			t.Fatalf("expected (Metrics=1, Limits=1) to match (Metrics=1, Limits=0) because includeAudit := includeLimits && !includeMetrics")
		}
	})

	var metrics1Devices1Body []byte
	t.Run("report_metrics1_devices1", func(t *testing.T) {
		body := doReport(map[string]string{
			"X-Magpie-Family-Metrics": "1",
			"X-Magpie-Family-Devices": "1",
		})
		metrics1Devices1Body = body
		assertOrUpdateGolden(t, "report_metrics1_devices1.golden.json", body)
		var rep memberReport
		if err := strictDecodeJSON(body, &rep); err != nil {
			t.Fatalf("strict decode failed: %v", err)
		}
		if rep.Members[0].DeviceCount != 2 || rep.Members[0].Usage[0].DeviceCount != 2 {
			t.Fatalf("expected deviceCount=2 on row and usage, got row=%d usage=%d", rep.Members[0].DeviceCount, rep.Members[0].Usage[0].DeviceCount)
		}
	})

	t.Run("report_metrics2", func(t *testing.T) {
		body := doReport(map[string]string{"X-Magpie-Family-Metrics": "2"})
		assertOrUpdateGolden(t, "report_metrics2.golden.json", body)
		if !bytes.Equal(formatCanonicalJSON(t, body), formatCanonicalJSON(t, metrics1Devices1Body)) {
			t.Fatalf("expected Metrics=2 to produce identical JSON to (Metrics=1, Devices=1)")
		}
	})

	t.Run("report_metrics1_estimate_meta", func(t *testing.T) {
		body := doReport(map[string]string{
			"X-Magpie-Family-Metrics":       "1",
			"X-Magpie-Family-Limits":        "1",
			"X-Magpie-Family-Estimate-Meta": "1",
		})
		assertOrUpdateGolden(t, "report_metrics1_estimate_meta.golden.json", body)
		var legacy legacyMetrics0412Report
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("0.4.12 strict decode failed on Estimate-Meta=1: %v", err)
		}
		if legacy.Pools[0].EstimateBasis == "" || legacy.Pools[0].EstimateBias == "" || legacy.Pools[0].EstimateNote == "" {
			t.Fatalf("expected estimate meta fields populated on pool, got %+v", legacy.Pools[0])
		}
		for _, forbidden := range []string{`"cycleStart"`, `"earlyResetCount"`, `"earlyResetAt"`, `"earlyResets"`, `"preReset"`} {
			if bytes.Contains(body, []byte(forbidden)) {
				t.Fatalf("Estimate-Meta without Early-Reset leaked %s", forbidden)
			}
		}
	})

	t.Run("report_metrics1_presence1", func(t *testing.T) {
		body := doReport(map[string]string{
			"X-Magpie-Family-Metrics": "1",
			hdrPresence:               "1",
		})
		assertOrUpdateGolden(t, "report_metrics1_presence1.golden.json", body)
		for _, required := range []string{`"online"`, `"lastSeen"`, `"clientState"`} {
			if !bytes.Contains(body, []byte(required)) {
				t.Fatalf("report_metrics1_presence1 missing expected key %s", required)
			}
		}
		var legacy legacyMetrics0412Report
		if err := strictDecodeJSON(body, &legacy); err == nil {
			t.Fatalf("expected 0.4.12 strict decode to reject Presence=1 fields")
		}
		var rep memberReport
		if err := strictDecodeJSON(body, &rep); err != nil {
			t.Fatalf("current strict decode failed: %v", err)
		}
		if len(rep.Members) < 3 {
			t.Fatalf("expected at least 3 members, got %d", len(rep.Members))
		}
		if rep.Members[0].Online == nil || !*rep.Members[0].Online || rep.Members[0].LastSeen == 0 || rep.Members[0].ClientState != "online" {
			t.Fatalf("expected owner member online with presence fields, got %+v", rep.Members[0])
		}
		if rep.Members[1].Online == nil || *rep.Members[1].Online || rep.Members[1].ClientState != "offline" {
			t.Fatalf("expected preOnly member offline with presence fields, got %+v", rep.Members[1])
		}
		if rep.Members[2].Online == nil || *rep.Members[2].Online || rep.Members[2].ClientState != "uninstalled" {
			t.Fatalf("expected viewOnly member uninstalled with presence fields, got %+v", rep.Members[2])
		}
		var tolerant memberReport
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &tolerant); err != nil {
			t.Fatalf("permissive decode failed: %v", err)
		}
		if len(tolerant.Members) != len(rep.Members) {
			t.Fatalf("permissive decode member count mismatch: got %d want %d", len(tolerant.Members), len(rep.Members))
		}
		for i, want := range rep.Members {
			got := tolerant.Members[i]
			if (got.Online == nil) != (want.Online == nil) || (got.Online != nil && *got.Online != *want.Online) ||
				got.LastSeen != want.LastSeen || got.ClientState != want.ClientState {
				t.Fatalf("permissive decode lost presence fields on member[%d]: got %+v want %+v", i, got, want)
			}
		}
	})

	t.Run("report_full_early_reset", func(t *testing.T) {
		body := doReport(map[string]string{
			"X-Magpie-Family-Metrics":       "1",
			"X-Magpie-Family-Limits":        "1",
			"X-Magpie-Family-Devices":       "1",
			"X-Magpie-Family-Estimate-Meta": "1",
			"X-Magpie-Family-Early-Reset":   "1",
		})
		assertOrUpdateGolden(t, "report_full_early_reset.golden.json", body)
		var legacy legacyMetrics0412Report
		if err := strictDecodeJSON(body, &legacy); err == nil {
			t.Fatalf("expected 0.4.12 strict decode to reject Early-Reset=1 fields")
		}
		var rep memberReport
		if err := strictDecodeJSON(body, &rep); err != nil {
			t.Fatalf("current strict decode failed: %v", err)
		}
		for _, required := range []string{
			`"cycleStart"`, `"earlyResetCount"`, `"earlyResetAt"`, `"earlyResets"`,
			`"cycleObservations"`, `"cycleUsageTimeline"`,
			`"preReset"`, `"preResetTokens"`, `"preResetEstimatedTokens"`, `"cycleTimeline"`,
		} {
			if !bytes.Contains(body, []byte(required)) {
				t.Fatalf("report_full_early_reset missing expected key %s", required)
			}
		}
		var tolerant memberReport
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &tolerant); err != nil {
			t.Fatalf("permissive decode failed: %v", err)
		}
		if tolerant.Pools[0].EarlyResetCount != rep.Pools[0].EarlyResetCount {
			t.Fatalf("permissive decode lost earlyResetCount")
		}
	})

	// 3. /v1/policy: X-Magpie-Manual-Upgrade & X-Magpie-Manual-Target
	t.Run("policy_legacy_base", func(t *testing.T) {
		body := doPolicy(nil)
		assertOrUpdateGolden(t, "policy_legacy_base.golden.json", body)
		var legacy legacyPolicyBase
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("legacy policy strict decode failed: %v", err)
		}
		if legacy.Update == nil || legacy.Update.Version != "0.4.22" {
			t.Fatalf("expected manual target release 0.4.22 in update field, got %+v", legacy.Update)
		}
	})

	t.Run("policy_manual_upgrade", func(t *testing.T) {
		body := doPolicy(map[string]string{hdrManualUpgrade: "1"})
		assertOrUpdateGolden(t, "policy_manual_upgrade.golden.json", body)
		var legacy legacyPolicyManualUpgrade
		if err := strictDecodeJSON(body, &legacy); err != nil {
			t.Fatalf("manual-upgrade strict decode failed: %v", err)
		}
		if legacy.AutoUpgrade == nil || *legacy.AutoUpgrade != false || legacy.TargetVersion != "0.4.22" {
			t.Fatalf("unexpected manual-upgrade policy: %+v", legacy)
		}
		if bytes.Contains(body, []byte(`"manualTarget"`)) {
			t.Fatalf("Manual-Upgrade without Manual-Target must not emit manualTarget: %s", body)
		}
	})

	t.Run("policy_manual_upgrade_target", func(t *testing.T) {
		body := doPolicy(map[string]string{
			hdrManualUpgrade: "1",
			hdrManualTarget:  "1",
		})
		assertOrUpdateGolden(t, "policy_manual_upgrade_target.golden.json", body)
		var current clientPolicy
		if err := strictDecodeJSON(body, &current); err != nil {
			t.Fatalf("current policy strict decode failed: %v", err)
		}
		if !current.ManualTarget || current.TargetVersion != "0.4.22" || current.AutoUpgrade == nil || *current.AutoUpgrade != false {
			t.Fatalf("unexpected manual-target policy: %+v", current)
		}
		var tolerant clientPolicy
		if err := decodeForwardCompat(injectFutureUnknownFields(t, body), &tolerant); err != nil {
			t.Fatalf("permissive policy decode failed: %v", err)
		}
		if !tolerant.ManualTarget || tolerant.TargetVersion != "0.4.22" {
			t.Fatalf("permissive decode lost manualTarget/targetVersion")
		}
	})
}

func TestClientViewOnlyPreservesCachedPermit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))

	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	login := "viewer@example.invalid"
	uploadToken := strings.Repeat("7", 64)
	salt := strings.Repeat("8", 64)
	cachedPermit := Permit{
		Salt:  salt,
		Code:  identityTag(salt, login),
		From:  now.Add(-time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}

	var modeHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if modeHeader != "" {
			rw.Header().Set("X-Magpie-Family-Mode", modeHeader)
		}
		rw.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	// Seed a client config with a cached permit for login.
	slot := UploadSlot{
		Binding: LoginBinding(login),
		Upload:  uploadToken,
		Server:  srv.URL,
		Permit:  cachedPermit,
	}
	client := Client{
		base:       srv.URL,
		upload:     uploadToken,
		binding:    slot.Binding,
		permit:     cachedPermit,
		uploadsRaw: encodeSlots([]UploadSlot{slot}),
	}
	cfgPath, err := familyConfigPath()
	if err != nil {
		t.Fatalf("familyConfigPath failed: %v", err)
	}
	if err := client.save(cfgPath); err != nil {
		t.Fatalf("client.save failed: %v", err)
	}

	// 1. 403 + X-Magpie-Family-Mode: view-only -> returns ErrViewOnly and MUST preserve cached permit.
	modeHeader = "view-only"
	if _, err := client.Check(t.Context(), login, now); !errors.Is(err, ErrViewOnly) {
		t.Fatalf("Check on view-only: got %v, want ErrViewOnly", err)
	}
	if errors.Is(ErrViewOnly, ErrDenied) {
		t.Fatalf("ErrViewOnly must be distinguishable from ErrDenied")
	}
	reloaded, err := Load()
	if err != nil {
		t.Fatalf("Load after view-only Check: %v", err)
	}
	gotSlot, ok := reloaded.SlotForLogin(login)
	if !ok || gotSlot.Permit != cachedPermit {
		t.Fatalf("cached permit was cleared on view-only 403: ok=%v got=%+v want=%+v", ok, gotSlot.Permit, cachedPermit)
	}

	// Also verify Upload returns ErrViewOnly on 403 + X-Magpie-Family-Mode: view-only.
	snap := Snapshot{
		Basis:         Basis,
		At:            now.UnixMilli(),
		Binding:       slot.Binding,
		PermitBinding: cachedPermit.binding(),
		Windows:       []Window{},
	}
	if err := reloaded.Upload(t.Context(), snap); !errors.Is(err, ErrViewOnly) {
		t.Fatalf("Upload on view-only: got %v, want ErrViewOnly", err)
	}

	// 2. Plain 403 without X-Magpie-Family-Mode: view-only -> returns ErrDenied and DOES clear cached permit.
	modeHeader = ""
	if _, err := reloaded.Check(t.Context(), login, now); !errors.Is(err, ErrDenied) {
		t.Fatalf("Check on revoked 403: got %v, want ErrDenied", err)
	}
	reloadedAfterRevoke, err := Load()
	if err != nil {
		t.Fatalf("Load after revoked Check: %v", err)
	}
	revokedSlot, ok := reloadedAfterRevoke.SlotForLogin(login)
	if !ok {
		t.Fatalf("expected slot to remain present after permit clear")
	}
	if revokedSlot.Permit != (Permit{}) {
		t.Fatalf("expected cached permit to be cleared on revoked 403, got %+v", revokedSlot.Permit)
	}
}
