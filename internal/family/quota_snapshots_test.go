package family

import (
	"bytes"
	"encoding/json"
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

func floatPtr(v float64) *float64 { return &v }
func strPtr(v string) *string     { return &v }
func boolPtr(v bool) *bool        { return &v }

func TestFamilyDeleteEmptyAndOwnersAndQuotaSnapshots(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(manager)
	defer srv.Close()

	// Create three families: Legacy (default), Family-A (with owner), Family-B
	if _, err := manager.handle(AdminRequest{Action: "create", Name: "代充客户台账"}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{Action: "create", Revision: 1, Name: "Family-A", OwnerEmail: strPtr("owner-a@example.com")}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{Action: "create", Revision: 2, Name: "Family-B"}); err != nil {
		t.Fatal(err)
	}
	// Bind owner to Family-B via family-owner
	res, err := manager.handle(AdminRequest{Action: "family-owner", Revision: 3, Name: "Family-B", OwnerEmail: strPtr("Owner-B@example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Owners["Family-A"] != "owner-a@example.com" || res.Owners["Family-B"] != "owner-b@example.com" {
		t.Fatalf("unexpected owners: %+v", res.Owners)
	}
	// Invalid owner email rejected
	if _, err := manager.handle(AdminRequest{Action: "family-owner", Revision: 4, Name: "Family-B", OwnerEmail: strPtr("not-an-email")}); err == nil {
		t.Fatal("invalid owner email accepted")
	}

	// Add a customer in 代充客户台账 and a viewOnly customer in Family-B
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: 4, Email: "owner-a@example.com",
		Family: strPtr("代充客户台账"), Source: "自用", Intent: "自用",
		Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 0, Product: "自用"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: 5, Email: "member-c@example.com",
		Family: strPtr("Family-B"), ViewOnly: boolPtr(true), Source: "闲鱼", Intent: "待跟进",
		Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 9900, Product: "AGY 家庭组"},
	}); err != nil {
		t.Fatal(err)
	}

	// Cannot delete non-empty family
	if _, err := manager.handle(AdminRequest{Action: "delete-family", Revision: 6, Name: "代充客户台账"}); err == nil {
		t.Fatal("non-empty family deleted")
	}

	// Move customer from 代充客户台账 to Family-A
	if _, err := manager.handle(AdminRequest{
		Action: "profile", Revision: 6, Email: "owner-a@example.com",
		Family: strPtr("Family-A"), Source: "自用", Intent: "自用",
	}); err != nil {
		t.Fatal(err)
	}

	// Push quota snapshots before deleting 代充客户台账 (including one for 代充客户台账 to test cleanup)
	now := time.Now().Truncate(time.Second)
	reset := now.Add(3 * 24 * time.Hour).UnixMilli()
	sReset := now.Add(4 * time.Hour).UnixMilli()
	read1 := now.Add(-10 * time.Minute).UnixMilli()
	read2 := now.Add(-2 * time.Minute).UnixMilli()

	snapRes, err := manager.handle(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{
			{Family: "代充客户台账", Pool: "Gemini", Used: floatPtr(12), Reset: reset, Read: read1, Source: "orca"},
			{Family: "Family-A", Pool: "Gemini Models", Used: floatPtr(57), Reset: reset, Read: read2, SessionUsed: floatPtr(5), SessionReset: sReset, Source: "orca"},
			{Family: "Family-A", Pool: "Claude and GPT", Used: floatPtr(0), Reset: 0, Read: read2, SessionUsed: floatPtr(0), SessionReset: 0, Source: "orca"},
			{Family: "Family-B", Pool: "Gemini", Used: floatPtr(20), Reset: reset, Read: read2, SessionUsed: floatPtr(0), SessionReset: sReset, Source: "orca"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// quota-snapshot should NOT bump revision
	if snapRes.Revision != 7 {
		t.Fatalf("quota-snapshot unexpectedly bumped revision to %d", snapRes.Revision)
	}

	// Older reading must not overwrite newer reading
	if _, err := manager.handle(AdminRequest{
		Action: "quota-snapshot",
		QuotaSnapshots: []QuotaSnapshot{
			{Family: "Family-A", Pool: "Gemini", Used: floatPtr(99), Reset: reset, Read: read1, Source: "orca"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Now delete empty 代充客户台账
	delRes, err := manager.handle(AdminRequest{Action: "delete-family", Revision: 7, Name: "代充客户台账"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(delRes.Families, []string{"Family-A", "Family-B"}) || delRes.Name != "Family-A" {
		t.Fatalf("unexpected families/default after delete: %v, name=%q", delRes.Families, delRes.Name)
	}

	// Reload from disk to verify persistence and cleanup
	reloaded, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := readQuotaSnapshots(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, stillThere := store["代充客户台账"]; stillThere {
		t.Fatal("deleted family snapshot not cleaned up")
	}
	if got := *store["Family-A"]["Gemini"].Used; got != 57 {
		t.Fatalf("older snapshot overwrote newer reading: got %v, want 57", got)
	}

	// Verify customers.json doesn't contain snapshot fields
	rawCustomers, err := os.ReadFile(filepath.Join(dir, "customers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCustomers), "sessionUsed") {
		t.Fatal("quota snapshot leaked into customers.json")
	}

	// Verify /v1/admin/reports returns fused pools & owners
	srv2 := httptest.NewServer(reloaded)
	defer srv2.Close()
	client := Client{base: srv2.URL, admin: reloaded.key, view: viewerKey(reloaded.key)}
	reports, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(reports.Reports) != 2 {
		t.Fatalf("want 2 reports, got %d", len(reports.Reports))
	}
	pro177 := reports.Reports[0]
	if pro177.Group != "Family-A" || pro177.Owner != "owner-a@example.com" || len(pro177.Pools) != 2 {
		t.Fatalf("unexpected Family-A report: %+v", pro177)
	}
	if pro177.Pools[0].Name != "Gemini" || pro177.Pools[0].Used == nil || *pro177.Pools[0].Used != 57 ||
		pro177.Pools[0].SessionUsed == nil || *pro177.Pools[0].SessionUsed != 5 ||
		pro177.Pools[0].QuotaSource != "orca" || !pro177.Pools[0].QuotaOnly {
		t.Fatalf("unexpected Family-A Gemini pool: %+v", pro177.Pools[0])
	}
	if pro177.Pools[1].Name != "Claude & GPT" || pro177.Pools[1].Used == nil || *pro177.Pools[1].Used != 0 {
		t.Fatalf("unexpected Family-A Claude & GPT pool: %+v", pro177.Pools[1])
	}

	proDana := reports.Reports[1]
	if proDana.Group != "Family-B" || proDana.Owner != "owner-b@example.com" || len(proDana.Pools) != 1 {
		t.Fatalf("unexpected Family-B report: %+v", proDana)
	}
	if proDana.Pools[0].Used == nil || *proDana.Pools[0].Used != 20 || proDana.Pools[0].Coverage != "exempt" ||
		proDana.Pools[0].Reason != "quota-only" || len(proDana.Pools[0].Members) != 1 || proDana.Pools[0].Members[0].Coverage != "exempt" {
		t.Fatalf("unexpected Family-B Gemini pool: %+v", proDana.Pools[0])
	}
	if proDana.SeatLimit != 6 || proDana.OccupiedSeats != 2 || proDana.MemberCount != 1 || proDana.PaidCount != 1 || proDana.ExemptCount != 1 {
		t.Fatalf("unexpected Family-B seat/count metadata: %+v", proDana)
	}
	if proDana.Pools[0].Members[0].Product != "AGY 家庭组" || proDana.Pools[0].Members[0].TermStart != "2026-12-01" || proDana.Pools[0].Members[0].TermEnd != "2027-01-01" {
		t.Fatalf("unexpected Family-B member metadata: %+v", proDana.Pools[0].Members[0])
	}
	if pro177.SeatLimit != 6 || pro177.OccupiedSeats != 1 || pro177.MemberCount != 1 || pro177.PaidCount != 0 || pro177.PolicyInterval != defaultSyncSeconds || pro177.AutoUpgrade == nil || !*pro177.AutoUpgrade {
		t.Fatalf("unexpected Family-A metadata: %+v", pro177)
	}

	// Verify request-refresh signal + per-family refreshStatus without bumping revision
	revBefore := reloaded.book.Revision
	reqRes, err := reloaded.handle(AdminRequest{Action: "request-refresh", LedgerOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if reqRes.Revision != revBefore || reqRes.RefreshRequestedAt <= 0 {
		t.Fatalf("request-refresh failed or bumped revision: rev=%d requestedAt=%d", reqRes.Revision, reqRes.RefreshRequestedAt)
	}
	if _, err := reloaded.handle(AdminRequest{
		Action:     "quota-snapshot",
		LedgerOnly: true,
		QuotaSnapshots: []QuotaSnapshot{
			{Family: "Family-A", Pool: "Gemini", Used: floatPtr(58), Reset: reset, Read: now.UnixMilli(), Source: "agy-live"},
		},
		RefreshStatuses: map[string]FamilyRefreshStatus{
			"Family-A": {Mode: "live-agy", Source: "agy-live", Message: "已通过隔离官方 AGY 实时刷新"},
			"Family-B": {Mode: "orca-cache", Source: "orca", NeedsLogin: true, Message: "暂用 Orca 缓存（待执行一次本机官方隔离登录）"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	reportsAfter, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if reportsAfter.Revision != revBefore || reportsAfter.RefreshRequestedAt != reqRes.RefreshRequestedAt || reportsAfter.RefreshCompletedAt < reqRes.RefreshRequestedAt {
		t.Fatalf("unexpected refresh timestamps: %+v", reportsAfter)
	}
	if reportsAfter.Reports[0].RefreshStatus == nil || reportsAfter.Reports[0].RefreshStatus.Mode != "live-agy" ||
		reportsAfter.Reports[1].RefreshStatus == nil || !reportsAfter.Reports[1].RefreshStatus.NeedsLogin {
		t.Fatalf("unexpected per-family refresh status: %+v / %+v", reportsAfter.Reports[0].RefreshStatus, reportsAfter.Reports[1].RefreshStatus)
	}

	// Verify /v1/report (non-admin viewer) does NOT leak admin metadata
	viewerReport, err := client.Report(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if viewerReport.SeatLimit != 0 || viewerReport.PaidCount != 0 || viewerReport.RefreshStatus != nil {
		t.Fatalf("admin metadata leaked into /v1/report: %+v", viewerReport)
	}
}

func TestEnrichReportsPropagatesAudit(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	group := "Family-A"
	email := "member@example.invalid"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: group}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: manager.book.Revision, Email: email,
		Source: "web", Intent: "active", Family: &group,
		Term: Term{Start: "2026-12-01", End: "2027-01-01"},
	}); err != nil {
		t.Fatal(err)
	}
	manager.service.Now = func() time.Time { return now }

	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	id := manager.book.Customers[0].person().id(group)
	permit := Permit{
		Salt:  strings.Repeat("a", 64),
		Code:  strings.Repeat("b", 16),
		From:  now.Add(-time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}
	records[id] = authorization{
		Devices: []deviceAccess{
			{
				DeviceID: "d1", Label: "PC", Upload: "u1", Permit: permit,
				Client: "agy", Version: "0.4.20", State: "proxy-env-blocked", LastSeen: now.UnixMilli(),
				Audit: []string{"hosts-hijack:googleapis.com=loopback", "proxy-env:HTTPS_PROXY"},
			},
		},
	}
	if err := manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	report := Report{
		Basis: Basis,
		Group: group,
		Now:   now.UnixMilli(),
		Pools: []Pool{{
			Name: "Gemini",
			Members: []Member{{
				Name: email,
				Devices: []MemberDeviceUsage{{
					DeviceID: "d1",
				}},
			}},
		}},
	}
	recordsSnapshot, unlockRead, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	enrichAdminReport(&report, manager.book, recordsSnapshot, storedPolicy{IntervalSeconds: defaultSyncSeconds}, true, quotaRefreshState{}, now)
	unlockRead()

	m := report.Pools[0].Members[0]
	wantAudit := []string{"hosts-hijack:googleapis.com=loopback", "proxy-env:HTTPS_PROXY"}
	if !slices.Equal(m.Audit, wantAudit) {
		t.Fatalf("Member.Audit = %v, want %v", m.Audit, wantAudit)
	}
	if len(m.Devices) != 1 || m.Devices[0].State != "proxy-env-blocked" || !slices.Equal(m.Devices[0].Audit, wantAudit) {
		t.Fatalf("MemberDeviceUsage state/audit = %q %v", m.Devices[0].State, m.Devices[0].Audit)
	}
}

func TestFuseQuotaSnapshotsTimeGatingAndOldCycleRejection(t *testing.T) {
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	reset := base.Add(4 * 24 * time.Hour).UnixMilli()
	sResetOld := base.Add(2 * time.Hour).UnixMilli()
	sResetNew := base.Add(4 * time.Hour).UnixMilli()

	t.Run("older_snapshot_does_not_overwrite_session_or_quota_read", func(t *testing.T) {
		memberRead := base.Add(30 * time.Minute).UnixMilli()
		snapRead := base.UnixMilli()
		rep := Report{
			Group: "Family-Gate",
			Pools: []Pool{{
				Name:         "Gemini",
				Start:        reset - weekMS,
				Reset:        reset,
				Read:         memberRead,
				Used:         floatPtr(32.5),
				SessionUsed:  floatPtr(18.0),
				SessionReset: sResetNew,
				QuotaRead:    memberRead,
				QuotaSource:  obsSourceMember,
			}},
		}
		fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
			"Gemini": {
				Family:       "Family-Gate",
				Pool:         "Gemini",
				Used:         floatPtr(28.0),
				Reset:        reset,
				Read:         snapRead,
				SessionUsed:  floatPtr(4.0),
				SessionReset: sResetOld,
				Source:       vpsQuotaSource,
			},
		})
		pool := rep.Pools[0]
		if pool.Used == nil || *pool.Used != 32.5 || pool.Read != memberRead {
			t.Fatalf("7d reading unexpectedly changed: used=%v read=%d", pool.Used, pool.Read)
		}
		if pool.SessionUsed == nil || *pool.SessionUsed != 18.0 || pool.SessionReset != sResetNew {
			t.Fatalf("older snapshot overwrote 5h reading: sessionUsed=%v sessionReset=%d", pool.SessionUsed, pool.SessionReset)
		}
		if pool.QuotaRead != memberRead {
			t.Fatalf("older snapshot overwrote QuotaRead: got %d, want %d", pool.QuotaRead, memberRead)
		}
	})

	t.Run("newer_snapshot_without_session_clears_stale_session", func(t *testing.T) {
		oldRead := base.UnixMilli()
		newRead := base.Add(10 * time.Minute).UnixMilli()
		rep := Report{
			Group: "Family-Gate",
			Pools: []Pool{{
				Name:         "Gemini",
				Start:        reset - weekMS,
				Reset:        reset,
				Read:         oldRead,
				Used:         floatPtr(30.0),
				SessionUsed:  floatPtr(15.0),
				SessionReset: sResetOld,
				QuotaRead:    oldRead,
				QuotaSource:  obsSourceMember,
			}},
		}
		fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
			"Gemini": {
				Family:      "Family-Gate",
				Pool:        "Gemini",
				Used:        floatPtr(34.0),
				Reset:       reset,
				Read:        newRead,
				SessionUsed: nil,
				Source:      vpsQuotaSource,
			},
		})
		pool := rep.Pools[0]
		if pool.Used == nil || *pool.Used != 34.0 || pool.Read != newRead || pool.QuotaRead != newRead {
			t.Fatalf("newer snapshot not applied: used=%v read=%d quotaRead=%d", pool.Used, pool.Read, pool.QuotaRead)
		}
		if pool.SessionUsed != nil || pool.SessionReset != 0 {
			t.Fatalf("stale 5h reading not cleared on newer 7d snapshot: sessionUsed=%v sessionReset=%d", pool.SessionUsed, pool.SessionReset)
		}
	})

	t.Run("equal_read_backfills_missing_session", func(t *testing.T) {
		sameRead := base.UnixMilli()
		rep := Report{
			Group: "Family-Gate",
			Pools: []Pool{{
				Name:        "Gemini",
				Start:       reset - weekMS,
				Reset:       reset,
				Read:        sameRead,
				Used:        floatPtr(30.0),
				QuotaRead:   sameRead,
				QuotaSource: obsSourceMember,
			}},
		}
		fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
			"Gemini": {
				Family:       "Family-Gate",
				Pool:         "Gemini",
				Used:         floatPtr(29.0),
				Reset:        reset,
				Read:         sameRead,
				SessionUsed:  floatPtr(7.5),
				SessionReset: sResetNew,
				Source:       "orca",
			},
		})
		pool := rep.Pools[0]
		if pool.Used == nil || *pool.Used != 30.0 {
			t.Fatalf("equal-timestamp snapshot unexpectedly changed 7d used: %v", pool.Used)
		}
		if pool.SessionUsed == nil || *pool.SessionUsed != 7.5 || pool.SessionReset != sResetNew {
			t.Fatalf("equal-timestamp snapshot failed to backfill 5h reading: sessionUsed=%v sessionReset=%d", pool.SessionUsed, pool.SessionReset)
		}
	})

	t.Run("old_cycle_snapshot_rejected_completely", func(t *testing.T) {
		oldReset := reset - int64(10*time.Minute/time.Millisecond)
		memberRead := base.UnixMilli()
		laterRead := base.Add(20 * time.Minute).UnixMilli()
		rep := Report{
			Group: "Family-Gate",
			Pools: []Pool{{
				Name:         "Gemini",
				Start:        reset - weekMS,
				Reset:        reset,
				Read:         memberRead,
				Used:         floatPtr(12.0),
				SessionUsed:  floatPtr(3.0),
				SessionReset: sResetNew,
				QuotaRead:    memberRead,
				QuotaSource:  obsSourceMember,
			}},
		}
		fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
			"Gemini": {
				Family:       "Family-Gate",
				Pool:         "Gemini",
				Used:         floatPtr(95.0),
				Reset:        oldReset,
				Read:         laterRead,
				SessionUsed:  floatPtr(80.0),
				SessionReset: sResetOld,
				Source:       vpsQuotaSource,
			},
		})
		pool := rep.Pools[0]
		if pool.Reset != reset || pool.Read != memberRead || pool.QuotaRead != memberRead ||
			pool.Used == nil || *pool.Used != 12.0 ||
			pool.SessionUsed == nil || *pool.SessionUsed != 3.0 || pool.SessionReset != sResetNew {
			t.Fatalf("old-cycle snapshot mutated pool: %+v", pool)
		}
	})
}

func TestFuseQuotaSnapshotsCrossCycleArchiveAndReset(t *testing.T) {
	base := time.Date(2026, 12, 27, 23, 55, 0, 0, time.UTC)
	oldReset := base.Add(5 * time.Minute).UnixMilli()
	oldStart := oldReset - weekMS
	oldRead := base.Add(-20 * time.Minute).UnixMilli()
	memberAt := base.Add(-15 * time.Minute).UnixMilli()
	nextReset := oldReset + weekMS
	snapRead := base.UnixMilli()
	snapSessionReset := base.Add(5 * time.Hour).UnixMilli()

	cycleTotal := Amount{Input: 450}
	preResetAmt := Amount{Input: 50}
	existingHistory := make([]Closed, historyLimit)
	for i := range existingHistory {
		existingHistory[i] = Closed{
			Start:  oldStart - int64(i+1)*weekMS,
			End:    oldReset - int64(i+1)*weekMS,
			Reset:  oldReset - int64(i+1)*weekMS,
			Amount: Amount{Input: float64(100 + i)},
		}
	}

	rep := Report{
		Group: "Ultra-CrossCycle",
		Now:   snapRead,
		Pools: []Pool{{
			Name:                "Gemini",
			Start:               oldStart,
			Reset:               oldReset,
			Read:                oldRead,
			Used:                floatPtr(45.0),
			SessionUsed:         floatPtr(22.0),
			SessionReset:        base.Add(time.Hour).UnixMilli(),
			QuotaRead:           oldRead,
			QuotaSource:         obsSourceMember,
			LastUsageAt:         memberAt / 1000,
			AtRead:              450.0,
			Estimate:            1000.0,
			SinglePoolEstimate:  1000.0,
			CycleEstimate:       1000.0,
			ArchivedPreResetUSD: 50.0,
			CycleStart:          oldStart,
			CycleTotal:          &cycleTotal,
			EarlyResets:         []int64{oldStart + 3600_000},
			earlyResetFloorMS:   oldStart + 3600_000,
			UsageTimeline:       []MemberPoint{{At: memberAt, USD: 450}},
			Total:               Amount{Input: 450},
			Coverage:            "complete",
			Reason:              "",
			History:             existingHistory,
			Members: []Member{
				{
					Name:        "alice@example.invalid",
					Alias:       "Alice",
					At:          memberAt,
					Coverage:    "complete",
					Amount:      Amount{Input: 300},
					AtRead:      300,
					read:        oldRead,
					Devices:     []MemberDeviceUsage{{DeviceID: "d1", USD: 300}},
					Timeline:    []MemberPoint{{At: memberAt, USD: 300}},
					buckets:     []UsageBucket{{At: memberAt / 1000, Input: 300}},
					fullBuckets: []UsageBucket{{At: memberAt / 1000, Input: 300}},
					PreReset:    &preResetAmt,
				},
				{
					Name:     "bob@example.invalid",
					Alias:    "Bob",
					At:       memberAt,
					Coverage: "complete",
					Amount:   Amount{Input: 150},
					AtRead:   150,
					read:     oldRead,
				},
				{
					Name:     "viewer@example.invalid",
					Alias:    "Viewer",
					Coverage: "exempt",
					Reasons:  []string{"exempt"},
				},
			},
		}},
	}

	fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
		"Gemini": {
			Family:       "Ultra-CrossCycle",
			Pool:         "Gemini",
			Used:         floatPtr(1.0),
			Reset:        nextReset,
			Read:         snapRead,
			SessionUsed:  floatPtr(2.0),
			SessionReset: snapSessionReset,
			Source:       vpsQuotaSource,
		},
	})

	pool := &rep.Pools[0]

	// 1. Old cycle archived at History[0] and truncated to historyLimit.
	if len(pool.History) != historyLimit {
		t.Fatalf("pool.History len = %d, want %d", len(pool.History), historyLimit)
	}
	arch := pool.History[0]
	if arch.Start != oldStart || arch.End != oldReset || arch.Reset != oldReset {
		t.Fatalf("unexpected archived cycle bounds: %+v", arch)
	}
	if arch.PrevUsed != 45.0 || arch.Estimate != 1000.0 || math.Abs(arch.USD()-450.0) > 1e-6 {
		t.Fatalf("unexpected archived metrics: prevUsed=%v estimate=%v usd=%v", arch.PrevUsed, arch.Estimate, arch.USD())
	}
	if len(arch.Members) != 2 {
		t.Fatalf("archived members count = %d, want 2: %+v", len(arch.Members), arch.Members)
	}

	// 2. New cycle state is clean and quota-only waiting.
	if pool.Reset != nextReset || pool.Start != nextReset-weekMS {
		t.Fatalf("new cycle bounds = [%d, %d], want [%d, %d]", pool.Start, pool.Reset, nextReset-weekMS, nextReset)
	}
	if !pool.QuotaOnly || pool.Reason != "quota-only" || pool.Coverage != "waiting" || !slices.Equal(pool.Issues, []string{"waiting"}) {
		t.Fatalf("unexpected quota-only waiting state: quotaOnly=%v reason=%q cov=%q issues=%v",
			pool.QuotaOnly, pool.Reason, pool.Coverage, pool.Issues)
	}
	if pool.Total.USD() != 0 || pool.CycleTotal != nil || pool.CycleStart != 0 ||
		len(pool.EarlyResets) != 0 || pool.earlyResetFloorMS != 0 || pool.LastUsageAt != 0 ||
		pool.AtRead != 0 || pool.Estimate != 0 || pool.SinglePoolEstimate != 0 ||
		pool.CycleEstimate != 0 || pool.ArchivedPreResetUSD != 0 || len(pool.UsageTimeline) != 0 {
		t.Fatalf("stale old-cycle pool fields not cleared: %+v", pool)
	}
	if pool.Used == nil || *pool.Used != 1.0 || pool.SessionUsed == nil || *pool.SessionUsed != 2.0 || pool.SessionReset != snapSessionReset || pool.QuotaRead != snapRead {
		t.Fatalf("new-cycle snapshot readings not applied: used=%v session=%v sReset=%d qRead=%d",
			pool.Used, pool.SessionUsed, pool.SessionReset, pool.QuotaRead)
	}

	// 3. Members rebuilt: non-exempt waiting & zeroed, exempt preserved.
	if len(pool.Members) != 3 {
		t.Fatalf("members len = %d, want 3", len(pool.Members))
	}
	for i := 0; i < 2; i++ {
		m := pool.Members[i]
		if m.At != 0 || m.USD() != 0 || m.AtRead != 0 || m.read != 0 ||
			len(m.Devices) != 0 || len(m.Timeline) != 0 || len(m.buckets) != 0 || len(m.fullBuckets) != 0 || m.PreReset != nil ||
			m.Coverage != "waiting" || !slices.Equal(m.Reasons, []string{"waiting"}) {
			t.Fatalf("tracked member[%d] not reset cleanly: %+v", i, m)
		}
	}
	if pool.Members[2].Coverage != "exempt" || !slices.Equal(pool.Members[2].Reasons, []string{"exempt"}) {
		t.Fatalf("exempt member not preserved: %+v", pool.Members[2])
	}

	// 4. Integration: populatePoolAlignment + detectPrejoinPollution must produce AtRead==0, no estimate spike, no prejoin_pollution.
	(*Server)(nil).populatePoolAlignment("Ultra-CrossCycle", pool)
	if pool.AtRead != 0 || pool.Estimate != 0 {
		t.Fatalf("after populatePoolAlignment: AtRead=%v Estimate=%v, want (0, 0)", pool.AtRead, pool.Estimate)
	}
	suspects := detectPrejoinPollution(
		pool.Members,
		pool.Start,
		pool.Reset,
		pool.Read,
		pool.Used,
		pool.QuotaBehindUsage,
		pool.Total.USD(),
		1000.0,
		pool.Observations,
		nil,
		"owner@example.invalid",
	)
	if len(suspects) != 0 {
		t.Fatalf("cross-cycle fused pool triggered false prejoin_pollution: %+v", suspects)
	}
}

func TestFuseQuotaSnapshotsResetJitterTolerance(t *testing.T) {
	base := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	oldReset := base.Add(3 * 24 * time.Hour).UnixMilli()
	oldStart := oldReset - weekMS
	oldRead := base.Add(-10 * time.Minute).UnixMilli()
	snapRead := base.UnixMilli()

	for _, jitter := range []time.Duration{3 * time.Minute, 5 * time.Minute} {
		rep := Report{
			Group: "Family-Jitter",
			Pools: []Pool{{
				Name:        "Gemini",
				Start:       oldStart,
				Reset:       oldReset,
				Read:        oldRead,
				Used:        floatPtr(20.0),
				QuotaRead:   oldRead,
				QuotaSource: obsSourceMember,
				Total:       Amount{Input: 200},
				Coverage:    "complete",
				Members: []Member{{
					Name:     "alice@example.invalid",
					At:       oldRead,
					Coverage: "complete",
					Amount:   Amount{Input: 200},
				}},
			}},
		}
		fuseQuotaSnapshots(&rep, directory{}, map[string]QuotaSnapshot{
			"Gemini": {
				Family: "Family-Jitter",
				Pool:   "Gemini",
				Used:   floatPtr(22.0),
				Reset:  oldReset + int64(jitter/time.Millisecond),
				Read:   snapRead,
				Source: vpsQuotaSource,
			},
		})
		pool := rep.Pools[0]
		if len(pool.History) != 0 {
			t.Fatalf("jitter=%v falsely archived history: %+v", jitter, pool.History)
		}
		if pool.QuotaOnly || math.Abs(pool.Total.USD()-200) > 1e-6 || math.Abs(pool.Members[0].USD()-200) > 1e-6 {
			t.Fatalf("jitter=%v falsely reset current-cycle spend: quotaOnly=%v total=%v member=%v",
				jitter, pool.QuotaOnly, pool.Total.USD(), pool.Members[0].USD())
		}
		if pool.Used == nil || *pool.Used != 22.0 || pool.Read != snapRead || pool.QuotaRead != snapRead {
			t.Fatalf("jitter=%v failed to update quota readings: used=%v read=%d quotaRead=%d",
				jitter, pool.Used, pool.Read, pool.QuotaRead)
		}
	}
}

func TestAlignedMemberUSDAtReadCycleLowerBound(t *testing.T) {
	base := time.Date(2026, 12, 28, 0, 10, 0, 0, time.UTC)
	cycleStart := base.Add(-10 * time.Minute).UnixMilli()
	cycleReset := cycleStart + weekMS
	readMS := base.UnixMilli()

	staleMember := Member{
		Name:     "alice@example.invalid",
		At:       cycleStart - int64(5*time.Minute/time.Millisecond),
		Coverage: "complete",
		Amount:   Amount{Input: 400},
	}
	freshMember := Member{
		Name:     "bob@example.invalid",
		At:       readMS,
		Coverage: "complete",
		Amount:   Amount{Input: 25},
	}

	// Guard using pool.Start directly.
	poolWithStart := &Pool{Name: "Gemini", Start: cycleStart, Reset: cycleReset, Read: readMS}
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Family-Bound", poolWithStart, staleMember, readMS); !ok || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead(staleMember, pool.Start) = (%v, %v), want (0, true)", usd, ok)
	}
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Family-Bound", poolWithStart, freshMember, readMS); !ok || math.Abs(usd-25) > 1e-6 {
		t.Fatalf("alignedMemberUSDAtRead(freshMember, pool.Start) = (%v, %v), want (25, true)", usd, ok)
	}

	// Guard falling back to pool.Reset - weekMS when pool.Start == 0.
	poolWithResetOnly := &Pool{Name: "Gemini", Reset: cycleReset, Read: readMS}
	if usd, ok := (*Server)(nil).alignedMemberUSDAtRead("Family-Bound", poolWithResetOnly, staleMember, readMS); !ok || usd != 0 {
		t.Fatalf("alignedMemberUSDAtRead(staleMember, pool.Reset-weekMS) = (%v, %v), want (0, true)", usd, ok)
	}
}

func TestEnrichAdminReportZeroUsageEvidenceDeviceSynthesis(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	twoMinAgo := now.Add(-2 * time.Minute).UnixMilli()
	threeMinAgo := now.Add(-3 * time.Minute).UnixMilli()

	zeroCustomer := Customer{Email: "zero@example.invalid", Family: "Ultra-A", Alias: "零消费成员"}
	activeCustomer := Customer{Email: "active@example.invalid", Family: "Ultra-A", Alias: "活跃成员"}
	book := directory{
		Name:      "Ultra-A",
		Families:  []string{"Ultra-A"},
		Customers: []Customer{zeroCustomer, activeCustomer},
	}

	records := map[string]authorization{
		zeroCustomer.person().id("Ultra-A"): {
			Devices: []deviceAccess{{
				DeviceID: "dev-zero-1",
				Label:    "Win-Desktop",
				Upload:   "upload-token-1",
				Permit:   Permit{From: now.Add(-time.Hour).UnixMilli(), Until: now.Add(24 * time.Hour).UnixMilli()},
				Client:   "agy-usage",
				Version:  "0.4.20",
				State:    "evidence",
				LastSeen: twoMinAgo,
			}},
		},
		activeCustomer.person().id("Ultra-A"): {
			Devices: []deviceAccess{
				{
					DeviceID: "dev-act-1",
					Label:    "Mac-Main",
					Upload:   "upload-token-2",
					Permit:   Permit{From: now.Add(-time.Hour).UnixMilli(), Until: now.Add(24 * time.Hour).UnixMilli()},
					Client:   "agy-usage",
					Version:  "0.4.20",
					State:    "sent",
					LastSeen: twoMinAgo,
				},
				{
					DeviceID: "dev-act-2",
					Label:    "Laptop-Idle",
					Upload:   "upload-token-3",
					Permit:   Permit{From: now.Add(-time.Hour).UnixMilli(), Until: now.Add(24 * time.Hour).UnixMilli()},
					Client:   "agy-usage",
					Version:  "0.4.20",
					State:    "evidence",
					LastSeen: threeMinAgo,
				},
			},
		},
	}

	rep := Report{
		Group: "Ultra-A",
		Now:   now.UnixMilli(),
		Pools: []Pool{{
			Name:  "Gemini",
			Start: now.Add(-24 * time.Hour).UnixMilli(),
			Reset: now.Add(6 * 24 * time.Hour).UnixMilli(),
			Members: []Member{
				{
					Name:     "zero@example.invalid",
					Coverage: "waiting",
				},
				{
					Name:     "active@example.invalid",
					At:       threeMinAgo,
					Coverage: "complete",
					Amount:   Amount{Input: 40, Output: 60},
					Devices: []MemberDeviceUsage{{
						DeviceID: "dev-act-1",
						USD:      100,
						amount:   Amount{Input: 40, Output: 60},
					}},
				},
			},
		}},
	}

	policy := storedPolicy{IntervalSeconds: 600, AutoUpgrade: true}
	enrichAdminReport(&rep, book, records, policy, true, quotaRefreshState{}, now)

	zeroM := rep.Pools[0].Members[0]
	if !zeroM.Online {
		t.Fatalf("zero-usage member Online = false, want true")
	}
	if zeroM.LastSeen != twoMinAgo {
		t.Fatalf("zero-usage member LastSeen = %d, want %d", zeroM.LastSeen, twoMinAgo)
	}
	if zeroM.ClientState != "evidence" {
		t.Fatalf("zero-usage member ClientState = %q, want %q", zeroM.ClientState, "evidence")
	}
	if len(zeroM.Devices) != 1 {
		t.Fatalf("zero-usage member Devices len = %d, want 1", len(zeroM.Devices))
	}
	synDev := zeroM.Devices[0]
	if synDev.State != "evidence" || !synDev.Online || synDev.LastSeen != twoMinAgo || synDev.USD != 0 || synDev.effectiveUSD() != 0 {
		t.Fatalf("unexpected synthesized zero-usage device: %+v", synDev)
	}

	activeM := rep.Pools[0].Members[1]
	if !activeM.Online || activeM.ClientState != "online" {
		t.Fatalf("active member Online=%v ClientState=%q, want true/online", activeM.Online, activeM.ClientState)
	}
	if math.Abs(activeM.USD()-100) > 1e-6 {
		t.Fatalf("active member USD = %v, want 100", activeM.USD())
	}
	if len(activeM.Devices) != 2 {
		t.Fatalf("active member Devices len = %d, want 2 (1 usage + 1 zero-usage online)", len(activeM.Devices))
	}
	if math.Abs(activeM.Devices[0].USD-100) > 1e-6 || !activeM.Devices[0].Online || activeM.Devices[0].State != "sent" {
		t.Fatalf("active member primary device altered: %+v", activeM.Devices[0])
	}
	if activeM.Devices[1].DeviceID != "dev-act-2" || activeM.Devices[1].State != "evidence" || !activeM.Devices[1].Online || activeM.Devices[1].USD != 0 {
		t.Fatalf("active member secondary zero-usage device unexpected: %+v", activeM.Devices[1])
	}
}

func TestEnrichAdminReportMarksRevokedAndRemovedDevicesReported(t *testing.T) {
	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)

	group := "Family-Archived"
	email := "member@example.invalid"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: group}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Revision: manager.book.Revision, Email: email,
		Source: "web", Intent: "active", Family: &group,
		Term: Term{Start: "2026-12-01", End: "2027-01-01"},
	}); err != nil {
		t.Fatal(err)
	}
	manager.service.Now = func() time.Time { return now }

	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	id := manager.book.Customers[0].person().id(group)
	permit := Permit{
		Salt:  strings.Repeat("a", 64),
		Code:  strings.Repeat("b", 16),
		From:  now.Add(-time.Hour).UnixMilli(),
		Until: now.Add(24 * time.Hour).UnixMilli(),
	}
	records[id] = authorization{
		Devices: []deviceAccess{
			{
				DeviceID: "d-active", Label: "Workstation", Upload: "u-active", Permit: permit,
				Client: "agy-family-usage", Version: "0.4.25", State: "restart-required", LastSeen: now.UnixMilli(),
			},
			{
				DeviceID: "d-revoked", Label: "Old Laptop", Upload: "u-revoked", Permit: permit,
				Revoked: true,
				Client:  "agy-family-usage", Version: "0.4.20", State: "sent", LastSeen: now.UnixMilli(),
			},
		},
	}
	if err := manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	report := Report{
		Basis: Basis,
		Group: group,
		Now:   now.UnixMilli(),
		Pools: []Pool{{
			Name: "Gemini",
			Members: []Member{{
				Name: email,
				Devices: []MemberDeviceUsage{
					{DeviceID: "d-active"},
					{DeviceID: "d-revoked"},
					{DeviceID: "d-removed", Label: "Retired PC", State: "sent", Online: true},
				},
			}},
		}},
	}
	recordsSnapshot, unlockRead, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	enrichAdminReport(&report, manager.book, recordsSnapshot, storedPolicy{IntervalSeconds: defaultSyncSeconds}, true, quotaRefreshState{}, now)
	unlockRead()

	devs := report.Pools[0].Members[0].Devices
	if len(devs) != 3 {
		t.Fatalf("want 3 devices, got %d", len(devs))
	}

	// Active slot passes through its real clientInfo state (restart-required) and stays online.
	if devs[0].State != "restart-required" || !devs[0].Online || devs[0].Label != "Workstation" || devs[0].Client != "agy-family-usage" || devs[0].Version != "0.4.25" {
		t.Fatalf("active device mismatch: %+v", devs[0])
	}

	// Revoked slot preserves historical label/client/version/lastSeen but forces State="reported" and Online=false.
	if devs[1].State != "reported" || devs[1].Online || devs[1].Label != "Old Laptop" || devs[1].Client != "agy-family-usage" || devs[1].Version != "0.4.20" || devs[1].LastSeen != now.UnixMilli() {
		t.Fatalf("revoked device mismatch: %+v", devs[1])
	}

	// Removed slot (missing from slotByID) preserves label and forces State="reported" and Online=false.
	if devs[2].State != "reported" || devs[2].Online || devs[2].Label != "Retired PC" {
		t.Fatalf("removed device mismatch: %+v", devs[2])
	}
}

func TestPresenceOnlySecondaryDevicePreservesAlignmentAndPrejoinAuditUnderQuotaLag(t *testing.T) {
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

	const groupName = "Ultra-PresenceLag"
	ownerEmail := "owner@example.invalid"
	suspectEmail := "suspect@example.invalid"
	suspectAlias := "小陈"

	adminCall(AdminRequest{Action: "create", Name: groupName, OwnerEmail: &ownerEmail})
	adminCall(AdminRequest{Action: "capacity", Name: groupName, Pool: "Gemini", CapacityX: floatPtr(20.0)})

	fam := groupName
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 20000, Product: "20x-Ultra"}
	adminCall(AdminRequest{
		Action: "add",
		Email:  ownerEmail,
		Source: "self",
		Intent: "active",
		Family: &fam,
		Alias:  strPtr("Owner"),
		Term:   term,
	})
	adminCall(AdminRequest{
		Action: "add",
		Email:  suspectEmail,
		Source: "self",
		Intent: "active",
		Family: &fam,
		Alias:  &suspectAlias,
		Term:   term,
	})

	httpSrv := httptest.NewServer(manager)
	defer httpSrv.Close()

	cycleStart := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	cycleReset := cycleStart.Add(Week)
	clock := cycleStart.Add(10 * time.Minute)
	manager.service.Now = func() time.Time { return clock }

	redeem := func(email string, history bool) redemption {
		t.Helper()
		inv := adminCall(AdminRequest{Action: "invite", Email: email, History: history}).Invite
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, httpSrv.URL+"/v1/redeem", nil)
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

	// Owner establishes steady baseline (~$2,000 full window: $200 at 10% used) over 40h.
	ownerCred := redeem(ownerEmail, true)
	for step := 1; step <= 10; step++ {
		clock = cycleStart.Add(time.Duration(step) * 4 * time.Hour)
		used := float64(step) // 1%..10%
		usd := float64(step) * 20.0
		sOwner := weekly(clock, cycleReset, used, usd)
		sOwner.Windows[0].Codes = []string{ownerCred.Permit.Code}
		upload(ownerCred.Upload, sOwner)
	}

	// Suspect joins after prejoinMinJoinDelayMS (50h into cycle).
	joinTime := cycleStart.Add(50 * time.Hour)
	clock = joinTime
	suspectCred := redeem(suspectEmail, true)

	// Record official quota reading at 51h: used grew only from 10% to 12% (+2%).
	quotaReadTime := joinTime.Add(time.Hour)
	clock = quotaReadTime
	sOwnerRead := weekly(quotaReadTime, cycleReset, 12.0, 200.0)
	sOwnerRead.Windows[0].Codes = []string{ownerCred.Permit.Code}
	upload(ownerCred.Upload, sOwnerRead)

	// 35 minutes after quotaReadTime (> 60s lag), suspect uploads $400 total with
	// $300 in a bucket before quotaReadTime and $100 in a bucket after quotaReadTime.
	// This makes QuotaBehindUsage=true and aligned suspect USD at quotaReadTime = $300.
	usageTime := quotaReadTime.Add(35 * time.Minute)
	clock = usageTime
	used12 := 12.0
	suspectSnap := Snapshot{
		Basis: Basis,
		At:    usageTime.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{suspectCred.Permit.Code},
			Read:   quotaReadTime.UnixMilli(),
			Reset:  cycleReset.UnixMilli(),
			Used:   &used12,
			AtRead: 300,
			Last:   usageTime.UnixMilli(),
			Amount: Amount{Input: 400},
			Buckets: []UsageBucket{
				{At: (quotaReadTime.Add(-30*time.Minute).Unix() / BucketSeconds) * BucketSeconds, Input: 300},
				{At: (usageTime.Unix() / BucketSeconds) * BucketSeconds, Input: 100},
			},
		}},
	}
	upload(suspectCred.Upload, suspectSnap)

	// Add an online zero-usage secondary device (state: "evidence") with audit & integrity metadata
	// to suspect's authorization record.
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	var suspectAuthKey string
	for _, c := range manager.book.Customers {
		if c.Email == suspectEmail {
			suspectAuthKey = c.person().id(groupName)
			break
		}
	}
	if suspectAuthKey == "" {
		unlock()
		t.Fatal("failed to locate suspect customer")
	}
	authRec := records[suspectAuthKey]
	wantAudit := []string{"env-check-ok", "proxy-clean"}
	authRec.Devices = append(authRec.Devices, deviceAccess{
		DeviceID:             "dev-idle-2",
		Label:                "Laptop-Idle",
		Upload:               "upload-token-idle",
		Permit:               Permit{From: joinTime.UnixMilli(), Until: cycleReset.UnixMilli()},
		Client:               "agy-usage",
		Version:              "0.4.25",
		State:                "evidence",
		LastSeen:             usageTime.UnixMilli(),
		IntegrityStatus:      "verified",
		IntegrityReason:      "sha256-ok",
		IntegrityHash:        "deadbeef",
		IntegrityRejectCount: 1,
		Audit:                wantAudit,
	})
	records[suspectAuthKey] = authRec
	if err := manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	// 1) Admin serveReports
	adminReq := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	adminReq.RemoteAddr = "127.0.0.1:41000"
	adminReq.Header.Set("Authorization", "Bearer "+manager.key)
	adminReq.Header.Set("Accept", auditMediaType)
	adminRec := httptest.NewRecorder()
	manager.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("serveReports status = %d, body = %s", adminRec.Code, adminRec.Body.String())
	}
	if strings.Contains(adminRec.Body.String(), `"presenceOnly"`) {
		t.Fatalf("serveReports JSON leaked presenceOnly field")
	}
	var adminReports AdminReports
	if err := json.Unmarshal(adminRec.Body.Bytes(), &adminReports); err != nil {
		t.Fatalf("decode AdminReports: %v", err)
	}
	if len(adminReports.Reports) != 1 || len(adminReports.Reports[0].Pools) != 1 {
		t.Fatalf("unexpected admin reports shape: %+v", adminReports.Reports)
	}
	adminPool := adminReports.Reports[0].Pools[0]

	// 2) Agent collectAgentSnapshot
	agentSnap, err := manager.collectAgentSnapshot()
	if err != nil {
		t.Fatalf("collectAgentSnapshot: %v", err)
	}
	agentRep, ok := agentSnap.reports[groupName]
	if !ok || len(agentRep.Pools) != 1 {
		t.Fatalf("unexpected agent snapshot reports: %+v", agentSnap.reports)
	}
	agentPool := agentRep.Pools[0]

	// 3) Member report (does not call enrichAdminReport)
	memberReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
	memberReq.RemoteAddr = "127.0.0.1:50002"
	memberReq.Header.Set("Authorization", "Bearer "+suspectCred.Upload)
	memberReq.Header.Set("Accept", "application/vnd.magpie.family-report+json")
	memberReq.Header.Set("X-Magpie-Family-Metrics", "1")
	memberRec := httptest.NewRecorder()
	manager.ServeHTTP(memberRec, memberReq)
	if memberRec.Code != http.StatusOK {
		t.Fatalf("member /v1/check status = %d, body = %s", memberRec.Code, memberRec.Body.String())
	}
	var memberRep memberReport
	if err := json.Unmarshal(memberRec.Body.Bytes(), &memberRep); err != nil {
		t.Fatalf("decode memberReport: %v", err)
	}
	if len(memberRep.Pools) != 1 {
		t.Fatalf("unexpected member report pools: %+v", memberRep.Pools)
	}
	memberPool := memberRep.Pools[0]

	// Verify QuotaBehindUsage is active (>60s lag).
	if !adminPool.QuotaBehindUsage || !agentPool.QuotaBehindUsage || !memberPool.QuotaBehindUsage {
		t.Fatalf("expected QuotaBehindUsage=true across all three views, got admin=%v agent=%v member=%v",
			adminPool.QuotaBehindUsage, agentPool.QuotaBehindUsage, memberPool.QuotaBehindUsage)
	}

	// Verify pool.AtRead and pool.Estimate match across admin, agent, and member reports.
	// Expected pool.AtRead = owner(200) + suspect(300) = 500.
	if math.Abs(adminPool.AtRead-500) > 1e-4 {
		t.Fatalf("adminPool.AtRead = %v, want 500", adminPool.AtRead)
	}
	if math.Abs(agentPool.AtRead-adminPool.AtRead) > 1e-4 || math.Abs(memberPool.AtRead-adminPool.AtRead) > 1e-4 {
		t.Fatalf("pool.AtRead mismatch: admin=%v agent=%v member=%v", adminPool.AtRead, agentPool.AtRead, memberPool.AtRead)
	}
	if adminPool.Estimate <= 0 || math.Abs(agentPool.Estimate-adminPool.Estimate) > 1e-4 || math.Abs(memberPool.Estimate-adminPool.Estimate) > 1e-4 {
		t.Fatalf("pool.Estimate mismatch: admin=%v agent=%v member=%v", adminPool.Estimate, agentPool.Estimate, memberPool.Estimate)
	}

	// Also verify in-memory member.AtRead parity between enriched (agent) and un-enriched (member) pipelines.
	rawMemberRep, err := manager.service.report(manager.service.groups[groupName], clock)
	if err != nil {
		t.Fatalf("service.report: %v", err)
	}
	manager.service.populatePoolAlignment(groupName, &rawMemberRep.Pools[0])
	var rawSuspectAtRead float64
	for _, m := range rawMemberRep.Pools[0].Members {
		if m.Name == suspectEmail {
			rawSuspectAtRead = m.AtRead
			break
		}
	}
	if math.Abs(rawSuspectAtRead-300) > 1e-4 {
		t.Fatalf("un-enriched member pipeline suspect.AtRead = %v, want 300", rawSuspectAtRead)
	}

	// Verify suspect member.AtRead and presence-only secondary device preservation in admin & agent reports.
	checkView := func(label string, pool Pool, checkMemberAtRead bool) {
		t.Helper()
		var suspectM *Member
		for i := range pool.Members {
			if pool.Members[i].Name == suspectEmail {
				suspectM = &pool.Members[i]
				break
			}
		}
		if suspectM == nil {
			t.Fatalf("%s: suspect member missing", label)
		}
		if checkMemberAtRead && math.Abs(suspectM.AtRead-rawSuspectAtRead) > 1e-4 {
			t.Fatalf("%s: suspect.AtRead = %v, want %v", label, suspectM.AtRead, rawSuspectAtRead)
		}
		var idleDev *MemberDeviceUsage
		for i := range suspectM.Devices {
			if suspectM.Devices[i].DeviceID == "dev-idle-2" {
				idleDev = &suspectM.Devices[i]
				break
			}
		}
		if idleDev == nil {
			t.Fatalf("%s: presence-only secondary device missing from Devices: %+v", label, suspectM.Devices)
		}
		if !idleDev.Online || idleDev.State != "evidence" || idleDev.LastSeen != usageTime.UnixMilli() ||
			idleDev.IntegrityStatus != "verified" || idleDev.IntegrityReason != "sha256-ok" ||
			idleDev.IntegrityHash != "deadbeef" || idleDev.IntegrityRejectCount != 1 ||
			!slices.Equal(idleDev.Audit, wantAudit) {
			t.Fatalf("%s: presence-only secondary device fields altered: %+v", label, *idleDev)
		}

		// Verify detectPrejoinPollution Check A and Check C both fired and used member's Alias.
		if pool.Audit == nil {
			t.Fatalf("%s: pool.Audit is nil", label)
		}
		foundPrejoin := false
		for _, sig := range pool.Audit.Signals {
			if sig.Kind == "prejoin_pollution" {
				foundPrejoin = true
				if !strings.Contains(sig.Detail, suspectAlias) {
					t.Fatalf("%s: prejoin_pollution detail missing alias %q: %s", label, suspectAlias, sig.Detail)
				}
				if !strings.Contains(sig.Detail, "已超过全组官方已用") {
					t.Fatalf("%s: prejoin_pollution missing Check A reason: %s", label, sig.Detail)
				}
				if !strings.Contains(sig.Detail, "入组后官方已用仅增") {
					t.Fatalf("%s: prejoin_pollution missing Check C reason: %s", label, sig.Detail)
				}
			}
		}
		if !foundPrejoin {
			t.Fatalf("%s: expected prejoin_pollution signal, got signals=%+v", label, pool.Audit.Signals)
		}
	}

	checkView("admin", adminPool, false)
	checkView("agent", agentPool, true)
}
