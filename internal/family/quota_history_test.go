package family

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestFamilyQuotaHistoryAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	save := func(input AdminRequest) {
		t.Helper()
		input.Revision = manager.book.Revision
		if _, err := manager.handle(input); err != nil {
			t.Fatal(input.Action, err)
		}
	}
	for _, group := range []string{"first", "second"} {
		save(AdminRequest{Action: "create", Name: group})
		save(AdminRequest{Action: "add", Email: group + "@example.invalid", Family: &group,
			Source: "web", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01"}})
	}
	request := AdminRequest{Action: "capacity", Name: "first", Pool: "Gemini", CapacityX: new(20.0)}
	save(request)
	if _, err := manager.handle(request); err == nil {
		t.Fatal("outdated revision accepted")
	}
	for _, invalid := range []*float64{nil, new(-1.0), new(10001.0)} {
		bad := request
		bad.CapacityX, bad.Revision = invalid, manager.book.Revision
		if _, err := manager.handle(bad); err == nil {
			t.Fatal("invalid capacity accepted")
		}
	}
	now := time.Unix(1800000000, 0)
	service := manager.service
	for _, group := range manager.book.Families {
		access := grant{group: service.groups[group], writer: group + "@example.invalid"}
		for index, dollars := range []float64{0, 100, 200, 300, 400, 450} {
			stamp := now.Add(time.Duration(index-5) * 5 * time.Minute).UnixMilli()
			line := Window{Pool: "Gemini", Read: stamp, Reset: now.UnixMilli() + weekMS/2,
				Used: new(5.0 * float64(index)), Codes: []string{"0123456789abcdef"}, AtRead: dollars}
			if dollars > 0 {
				line.Last = stamp
				line.Input = dollars
				line.addModel("neon", Amount{Input: dollars})
			}
			snap := Snapshot{Basis: Basis, At: stamp, Windows: []Window{line}}
			if !snap.valid() {
				t.Fatal("invalid fixture")
			}
			for repeat := 0; repeat < 2; repeat++ {
				if err := service.save(access, snap, now.UnixMilli()-weekMS); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	manager, err = NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.service.Now = func() time.Time { return now }
	host := httptest.NewServer(manager)
	defer host.Close()
	client := Client{base: host.URL, admin: manager.key, view: viewerKey(manager.key)}
	reports, err := client.Reports(t.Context())
	if err != nil || len(reports.Reports) != 2 || reports.Revision != manager.book.Revision {
		t.Fatal("admin reports unavailable", err)
	}
	first := reports.Reports[0].Pools[0].Audit
	second := reports.Reports[1].Pools[0].Audit
	observations := reports.Reports[1].Pools[0].Observations
	if len(observations) != 6 || observations[5].Used != 25 || observations[5].USD == nil || *observations[5].USD != 450 {
		t.Fatal("pool readings missing without a configured multiplier")
	}
	if first == nil || first.CapacityX == nil || *first.CapacityX != 20 || first.Status != "review" ||
		first.UnknownX == nil || *first.UnknownX != .5 || len(first.Rates) != 1 || first.Rates[0].USDPerX != 100 {
		t.Fatalf("unexplained consumption was not detected: %+v", first)
	}
	if second == nil || second.CapacityX != nil || second.UnknownX != nil {
		t.Fatal("capacity crossed a family boundary")
	}
	change := AdminRequest{Action: "capacity", LedgerOnly: true, Name: "second", Pool: "Gemini",
		CapacityX: new(96.5), Revision: reports.Revision}
	body, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.request(t.Context(), http.MethodPost, "/v1/admin", client.admin, body)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var saved AdminResult
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&saved) != nil ||
		saved.Revision != change.Revision+1 || len(saved.Capacities) != 0 {
		t.Fatal("capacity change through the admin endpoint failed")
	}
	refreshed, err := client.Reports(t.Context())
	if err != nil || refreshed.Revision != saved.Revision || refreshed.Reports[1].Pools[0].Audit.CapacityX == nil ||
		*refreshed.Reports[1].Pools[0].Audit.CapacityX != 96.5 || *refreshed.Reports[0].Pools[0].Audit.CapacityX != 20 {
		t.Fatal("capacity readback did not match the saved group")
	}
	change.CapacityX = new(0.0)
	save(change)
	view, err := client.Report(t.Context())
	if err != nil || view.Pools[0].Audit != nil || len(view.Pools[0].Observations) != 0 {
		t.Fatal("audit visible to non-admin viewer", err)
	}
	legacy := httptest.NewRequest(http.MethodGet, "/v1/admin/reports", nil)
	legacy.RemoteAddr = "127.0.0.1:12345"
	legacy.Header.Set("Authorization", "Bearer "+manager.key)
	response := httptest.NewRecorder()
	manager.ServeHTTP(response, legacy)
	if response.Code != 200 || bytes.Contains(response.Body.Bytes(), []byte(`"audit"`)) ||
		bytes.Contains(response.Body.Bytes(), []byte(`"revision"`)) {
		t.Fatal("legacy reply incompatible with strict client")
	}
	member, err := manager.service.memberReport(grant{group: manager.service.groups["first"], writer: "first@example.invalid"}, now, true)
	body, marshalErr := json.Marshal(member)
	if err != nil || marshalErr != nil || !bytes.Contains(body, []byte("audit")) || bytes.Contains(body, []byte("example.invalid")) ||
		bytes.Contains(body, []byte("customers")) || bytes.Contains(body, []byte("private order")) {
		t.Fatal("member audit missing or private information leaked")
	}
	path := service.quotaPath("first", "first@example.invalid", "Gemini")
	data, err := os.ReadFile(path)
	if err != nil || bytes.Count(data, []byte{'\n'}) != 6 || bytes.Contains(data, []byte("example.invalid")) {
		t.Fatal("duplicate snapshots or plaintext account in history", err)
	}
	if err := os.WriteFile(path, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	reports, err = client.Reports(t.Context())
	if err != nil || reports.Reports[0].Pools[0].Audit.Status != "limited" {
		t.Fatal("corrupt evidence should limit the audit without losing the report", err)
	}
	host.Close()
	request.CapacityX = new(0.0)
	save(request)
	if len(manager.book.Capacities) != 0 {
		t.Fatal("clearing the configured capacity failed")
	}
}

func TestFamilySharedQuotaObservations(t *testing.T) {
	point := func(name string, at int64, used, usd float64) QuotaPoint {
		return QuotaPoint{Name: name, At: at, Window: Window{Read: at, Used: &used, AtRead: usd}}
	}
	series := quotaObservations(QuotaInput{Limited: true, Points: []QuotaPoint{
		point("first", 1, 10, 1), point("second", 1, 10, 3), point("second", 2, 11, 5),
		point("first", 3, 14, 3), point("second", 3, 15, 6), point("first", 4, 16, 4),
	}})
	if len(series) != 3 || series[0].Used != 10 || *series[0].USD != 4 ||
		*series[1].USD != 6 || series[2].At != 4 || *series[2].USD != 10 {
		t.Fatalf("shared readings repeated or contradictory readings accepted: %+v", series)
	}
}
