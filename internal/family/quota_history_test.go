package family

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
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

func captureFamilyLogs(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prevWriter := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevWriter)
		log.SetFlags(prevFlags)
	}()
	fn()
	return buf.String()
}

func TestRecordOfficialQuotaOversizedRollingTrimAndReadOnlyPrefix(t *testing.T) {
	dir := t.TempDir()
	const group = "Fam-Big"
	const poolName = "Gemini"
	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	baseRead := resetMS - 3*24*int64(time.Hour/time.Millisecond)
	path := officialQuotaPath(dir, group, poolName)

	// Build a valid newest-first official quota history file larger than 256KiB.
	var raw bytes.Buffer
	const totalLines = 3000
	for i := totalLines; i >= 1; i-- {
		s := officialQuotaSample{
			Pool:   poolName,
			Reset:  resetMS,
			Read:   baseRead + int64(i)*60_000,
			Used:   float64(i%90) + 1.0,
			Source: vpsQuotaSource,
		}
		enc, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		raw.Write(enc)
		raw.WriteByte('\n')
	}
	if raw.Len() <= officialQuotaHistoryBytes {
		t.Fatalf("fixture too small: %d <= %d", raw.Len(), officialQuotaHistoryBytes)
	}
	if err := os.WriteFile(path, raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	// Read-only mergeOfficialQuotaObservationsWithJoin must use bounded newest prefix instead of returning empty.
	pool := &Pool{
		Name:  poolName,
		Start: resetMS - weekMS,
		Reset: resetMS,
		Used:  new(42.0),
	}
	readLogs := captureFamilyLogs(t, func() {
		obs := mergeOfficialQuotaObservationsWithJoin(dir, group, pool, nil, nil, "")
		if len(obs) == 0 {
			t.Fatalf("expected bounded newest observations from oversized file, got 0")
		}
		newestExpected := baseRead + int64(totalLines)*60_000
		if obs[len(obs)-1].At != newestExpected {
			t.Fatalf("expected newest observation at %d, got %d", newestExpected, obs[len(obs)-1].At)
		}
	})
	if !strings.Contains(readLogs, "exceeded") || !strings.Contains(readLogs, group) {
		t.Fatalf("expected truncation warning log on oversized read, got %q", readLogs)
	}

	// Writing a new sample must preserve recent history and trim oldest tail cleanly within limits.
	newRead := baseRead + int64(totalLines+1)*60_000
	writeLogs := captureFamilyLogs(t, func() {
		err := recordOfficialQuota(dir, QuotaSnapshot{
			Family: group,
			Pool:   poolName,
			Used:   new(55.5),
			Reset:  resetMS,
			Read:   newRead,
			Source: vpsQuotaSource,
		})
		if err != nil {
			t.Fatalf("recordOfficialQuota failed on oversized valid file: %v", err)
		}
	})
	if !strings.Contains(writeLogs, "exceeded") || !strings.Contains(writeLogs, "trimming oldest tail") {
		t.Fatalf("expected trim warning log, got %q", writeLogs)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > officialQuotaHistoryBytes {
		t.Fatalf("expected trimmed file <= %d bytes, got %d", officialQuotaHistoryBytes, len(after))
	}
	lines := bytes.Split(bytes.TrimRight(after, "\n"), []byte{'\n'})
	if len(lines) != officialQuotaMaxLines {
		t.Fatalf("expected %d lines after rolling trim, got %d", officialQuotaMaxLines, len(lines))
	}
	var first, second officialQuotaSample
	if err := json.Unmarshal(lines[0], &first); err != nil || first.Read != newRead || first.Used != 55.5 {
		t.Fatalf("unexpected newest line: %+v err=%v", first, err)
	}
	if err := json.Unmarshal(lines[1], &second); err != nil || second.Read != baseRead+int64(totalLines)*60_000 {
		t.Fatalf("existing newest history was lost: %+v err=%v", second, err)
	}
}

func TestRecordOfficialQuotaRefusesOverwriteOnReadErrorsAndCorruptOversized(t *testing.T) {
	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	readMS := resetMS - int64(time.Hour/time.Millisecond)

	t.Run("missing file creates cleanly without warning", func(t *testing.T) {
		dir := t.TempDir()
		logs := captureFamilyLogs(t, func() {
			err := recordOfficialQuota(dir, QuotaSnapshot{
				Family: "Fam-New",
				Pool:   "Gemini",
				Used:   new(12.0),
				Reset:  resetMS,
				Read:   readMS,
				Source: vpsQuotaSource,
			})
			if err != nil {
				t.Fatalf("recordOfficialQuota on missing file failed: %v", err)
			}
		})
		if strings.TrimSpace(logs) != "" {
			t.Fatalf("expected no warning logs on first-time file creation, got %q", logs)
		}
	})

	t.Run("oversized file without newline refuses overwrite", func(t *testing.T) {
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Fam-NoNL", "Gemini")
		orig := bytes.Repeat([]byte("A"), officialQuotaHistoryBytes+1024)
		if err := os.WriteFile(path, orig, 0600); err != nil {
			t.Fatal(err)
		}
		err := recordOfficialQuota(dir, QuotaSnapshot{
			Family: "Fam-NoNL",
			Pool:   "Gemini",
			Used:   new(20.0),
			Reset:  resetMS,
			Read:   readMS,
			Source: vpsQuotaSource,
		})
		if !errors.Is(err, errOfficialQuotaTruncated) {
			t.Fatalf("expected errOfficialQuotaTruncated, got %v", err)
		}
		got, rErr := os.ReadFile(path)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if !bytes.Equal(got, orig) {
			t.Fatalf("expected original oversized file bytes to remain untouched")
		}
	})

	t.Run("oversized file with invalid first JSON line refuses overwrite", func(t *testing.T) {
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Fam-BadHead", "Gemini")
		var buf bytes.Buffer
		buf.WriteString("{not-valid-json\n")
		buf.Write(bytes.Repeat([]byte(`{"pool":"Gemini","reset":1,"read":1,"used":1}`+"\n"), 6500))
		if buf.Len() <= officialQuotaHistoryBytes {
			t.Fatalf("fixture too small: %d", buf.Len())
		}
		orig := buf.Bytes()
		if err := os.WriteFile(path, orig, 0600); err != nil {
			t.Fatal(err)
		}
		err := recordOfficialQuota(dir, QuotaSnapshot{
			Family: "Fam-BadHead",
			Pool:   "Gemini",
			Used:   new(20.0),
			Reset:  resetMS,
			Read:   readMS,
			Source: vpsQuotaSource,
		})
		if !errors.Is(err, errOfficialQuotaTruncated) {
			t.Fatalf("expected errOfficialQuotaTruncated on corrupt oversized head, got %v", err)
		}
		got, rErr := os.ReadFile(path)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if !bytes.Equal(got, orig) {
			t.Fatalf("expected original corrupt oversized file bytes to remain untouched")
		}
	})

	t.Run("directory at official history path returns error", func(t *testing.T) {
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Fam-Dir", "Gemini")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		err := recordOfficialQuota(dir, QuotaSnapshot{
			Family: "Fam-Dir",
			Pool:   "Gemini",
			Used:   new(20.0),
			Reset:  resetMS,
			Read:   readMS,
			Source: vpsQuotaSource,
		})
		if err == nil {
			t.Fatalf("expected error when official history path is a directory")
		}
		info, sErr := os.Stat(path)
		if sErr != nil || !info.IsDir() {
			t.Fatalf("expected directory at path to remain intact, stat err=%v", sErr)
		}
	})

	t.Run("unreadable history file returns error without overwriting", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0000 read-restriction not enforced as root or on Windows")
		}
		dir := t.TempDir()
		path := officialQuotaPath(dir, "Fam-Perm", "Gemini")
		orig := []byte(`{"pool":"Gemini","reset":1,"read":1,"used":10}` + "\n")
		if err := os.WriteFile(path, orig, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(path, 0600)

		err := recordOfficialQuota(dir, QuotaSnapshot{
			Family: "Fam-Perm",
			Pool:   "Gemini",
			Used:   new(25.0),
			Reset:  resetMS,
			Read:   readMS,
			Source: vpsQuotaSource,
		})
		if err == nil {
			t.Fatalf("expected error on unreadable official quota history file")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		got, rErr := os.ReadFile(path)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if !bytes.Equal(got, orig) {
			t.Fatalf("expected unreadable file bytes to remain untouched, got %q", string(got))
		}
	})
}

func TestOfficialQuotaConcurrentRefreshReportAndReconcile(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	fam := "Fam-Race"
	if _, err := manager.handle(AdminRequest{Action: "create", Name: fam, Revision: manager.book.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.handle(AdminRequest{
		Action: "add", Email: "owner@example.invalid", Family: &fam,
		Source: "web", Intent: "active",
		Term:     Term{Start: "2026-12-01", End: "2027-01-01"},
		Revision: manager.book.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	resetMS := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC).UnixMilli()
	baseRead := resetMS - 24*int64(time.Hour/time.Millisecond)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			manager.onVPSRefreshDone(fam, []QuotaSnapshot{{
				Family: fam,
				Pool:   "Gemini",
				Used:   new(float64(i%50) + 1),
				Reset:  resetMS,
				Read:   baseRead + int64(i)*60_000,
				Source: vpsQuotaSource,
			}}, FamilyRefreshStatus{Mode: "live-agy", Source: vpsQuotaSource})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			manager.mu.RLock()
			svc := manager.service
			grp := svc.groups[fam]
			manager.mu.RUnlock()
			if grp != nil {
				_, _ = svc.report(grp, time.UnixMilli(baseRead+int64(i)*60_000))
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			manager.mu.RLock()
			svc := manager.service
			grp := svc.groups[fam]
			manager.mu.RUnlock()
			if grp != nil {
				_ = svc.reconcileGroupEarlyResets(grp)
			}
		}
	}()
	wg.Wait()

	raw, truncated, err := readOfficialQuotaHistoryBounded(officialQuotaPath(dir, fam, "Gemini"))
	if err != nil || truncated || len(raw) == 0 {
		t.Fatalf("expected intact official quota history after concurrent operations: len=%d truncated=%v err=%v", len(raw), truncated, err)
	}
}
