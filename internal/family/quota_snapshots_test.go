package family

import (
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
