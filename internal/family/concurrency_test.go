package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedManagedFamilyMember(t *testing.T, manager *Managed, familyName, email string, now time.Time) (token string, permit Permit) {
	t.Helper()
	manager.mu.Lock()
	rev := manager.book.Revision
	hasFamily := false
	for _, f := range manager.book.Families {
		if f == familyName {
			hasFamily = true
			break
		}
	}
	if !hasFamily {
		if _, err := manager.handle(AdminRequest{
			Action:   "create",
			Name:     familyName,
			Revision: rev,
		}); err != nil {
			manager.mu.Unlock()
			t.Fatalf("create family %s: %v", familyName, err)
		}
		rev = manager.book.Revision
	}
	fam := familyName
	if _, err := manager.handle(AdminRequest{
		Action:   "add",
		Revision: rev,
		Email:    email,
		Source:   "direct",
		Intent:   "renew",
		Family:   &fam,
		Term:     Term{Start: "2026-12-01", End: "2027-01-01", Fen: 10000, Product: "Ultra"},
	}); err != nil {
		manager.mu.Unlock()
		t.Fatalf("add member %s: %v", email, err)
	}
	manager.mu.Unlock()

	return issueAndRedeemDevice(t, manager, familyName, email, "dev-1")
}

var testRedeemSeq atomic.Int64

func issueAndRedeemDevice(t *testing.T, manager *Managed, familyName, email, label string) (string, Permit) {
	t.Helper()
	manager.mu.Lock()
	rev := manager.book.Revision
	res, err := manager.handle(AdminRequest{
		Action:      "invite",
		Revision:    rev,
		Email:       email,
		Mode:        inviteModeAddDevice,
		DeviceLabel: label,
	})
	manager.mu.Unlock()
	if err != nil {
		t.Fatalf("issue invite for %s (%s): %v", email, label, err)
	}
	secret := res.Invite
	if len(secret) > 64 {
		secret = secret[:64]
	}
	proof := identityTag(secret, email)
	seq := testRedeemSeq.Add(1)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	req.RemoteAddr = "127.0.0.1:41000"
	req.Header.Set("X-Magpie-Edge", "member-proxy")
	req.Header.Set("X-Real-IP", fmt.Sprintf("198.51.%d.%d", (seq/250)%250+1, seq%250+1))
	req.Header.Set("Authorization", "Bearer "+proof)
	rec := httptest.NewRecorder()
	manager.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem for %s (%s) got %d: %s", email, label, rec.Code, rec.Body.String())
	}
	var exchanged redemption
	if err := json.Unmarshal(rec.Body.Bytes(), &exchanged); err != nil {
		t.Fatalf("decode redeem response: %v", err)
	}
	return exchanged.Upload, exchanged.Permit
}

func makeUsageSnapshot(now time.Time, reset time.Time, code string, inputUSD, outputUSD float64) []byte {
	used := 12.5
	snap := Snapshot{
		Basis: Basis,
		At:    now.UnixMilli(),
		Windows: []Window{
			{
				Pool:   "Gemini",
				Codes:  []string{code},
				Read:   now.UnixMilli(),
				Reset:  reset.UnixMilli(),
				Used:   &used,
				Last:   now.UnixMilli(),
				AtRead: inputUSD + outputUSD,
				Amount: Amount{
					Input:        inputUSD,
					Output:       outputUSD,
					InputTokens:  1000,
					OutputTokens: 500,
				},
			},
		},
	}
	snap.Windows[0].Incomplete = true
	raw, _ := json.Marshal(snap)
	return raw
}

func TestConcurrencyNoABBADeadlock(t *testing.T) {
	t.Run("DeterministicUnlockBeforeOnUsageSaved", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		reset := now.Add(4 * 24 * time.Hour)

		manager, err := NewManaged(dir)
		if err != nil {
			t.Fatal(err)
		}
		manager.SetNow(func() time.Time { return now })

		token, permit := seedManagedFamilyMember(t, manager, "Fam-Deadlock", "alice@example.invalid", now)

		inCallback := make(chan struct{}, 1)
		origOnUsage := manager.service.onUsageSaved
		manager.service.onUsageSaved = func(fam string, deltaUSD float64, lastUsageMS int64) {
			select {
			case inCallback <- struct{}{}:
			default:
			}
			origOnUsage(fam, deltaUSD, lastUsageMS)
		}

		// Grab the current Server (as Managed.ServeHTTP does at L731 before calling
		// service.serve) and then hold manager.mu.Lock() so onUsageSaved will block
		// at manager.mu.RLock(). If access.json.lock were still held during
		// onUsageSaved, calling svc.lockAccess() below would deterministically
		// deadlock until the 10-second filelock timeout.
		svc := manager.service
		manager.mu.Lock()

		usageDone := make(chan int, 1)
		go func() {
			body := makeUsageSnapshot(now, reset, permit.Code, 1.5, 0.5)
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(body))
			req.RemoteAddr = "127.0.0.1:42001"
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, req)
			usageDone <- rec.Code
		}()

		select {
		case <-inCallback:
		case <-time.After(3 * time.Second):
			manager.mu.Unlock()
			t.Fatal("timed out waiting for /v1/usage to reach onUsageSaved")
		}

		lockStart := time.Now()
		_, unlock, lockErr := svc.lockAccess()
		lockElapsed := time.Since(lockStart)
		if lockErr != nil {
			manager.mu.Unlock()
			t.Fatalf("lockAccess failed while manager.mu was held (AB-BA deadlock): %v (elapsed %v)", lockErr, lockElapsed)
		}
		unlock()
		manager.mu.Unlock()

		if lockElapsed > 2*time.Second {
			t.Fatalf("lockAccess waited %v, expected immediate acquisition without AB-BA contention", lockElapsed)
		}

		select {
		case code := <-usageDone:
			if code != http.StatusNoContent {
				t.Fatalf("POST /v1/usage got %d, want 204", code)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for /v1/usage to finish after releasing manager.mu")
		}
	})

	t.Run("StressUsageAdminInvitesUpdate", func(t *testing.T) {
		dir := t.TempDir()
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		reset := now.Add(4 * 24 * time.Hour)

		manager, err := NewManaged(dir)
		if err != nil {
			t.Fatal(err)
		}
		manager.SetNow(func() time.Time { return now })

		tokenA, permitA := seedManagedFamilyMember(t, manager, "Fam-Stress", "alice@example.invalid", now)
		tokenB, permitB := seedManagedFamilyMember(t, manager, "Fam-Stress", "bob@example.invalid", now)

		origOnUsage := manager.service.onUsageSaved
		manager.service.onUsageSaved = func(fam string, deltaUSD float64, lastUsageMS int64) {
			time.Sleep(2 * time.Millisecond)
			origOnUsage(fam, deltaUSD, lastUsageMS)
		}

		start := time.Now()
		var wg sync.WaitGroup
		var errs atomic.Int64
		errCh := make(chan string, 64)
		recordErr := func(msg string) {
			errs.Add(1)
			select {
			case errCh <- msg:
			default:
			}
		}

		// 1. Concurrent /v1/usage uploaders
		for idx, pair := range []struct {
			tok    string
			permit Permit
		}{{tokenA, permitA}, {tokenB, permitB}} {
			wg.Add(1)
			go func(worker int, tok string, perm Permit) {
				defer wg.Done()
				for i := 1; i <= 25; i++ {
					body := makeUsageSnapshot(now.Add(time.Duration(i)*time.Second), reset, perm.Code, float64(i), 0.5)
					req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(body))
					req.RemoteAddr = fmt.Sprintf("127.0.0.1:%d", 43000+worker)
					req.Header.Set("Authorization", "Bearer "+tok)
					rec := httptest.NewRecorder()
					manager.ServeHTTP(rec, req)
					if rec.Code != http.StatusNoContent {
						recordErr(fmt.Sprintf("usage worker %d iter %d got %d", worker, i, rec.Code))
						return
					}
				}
			}(idx, pair.tok, pair.permit)
		}

		// 2. Concurrent POST /v1/admin (acquires manager.mu.Lock -> access.json.lock)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(`{"action":"list"}`))
				req.RemoteAddr = "127.0.0.1:43100"
				req.Header.Set("Authorization", "Bearer "+manager.key)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", adminMediaType)
				rec := httptest.NewRecorder()
				manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					recordErr(fmt.Sprintf("admin list iter %d got %d", i, rec.Code))
					return
				}
			}
		}()

		// 3. Concurrent POST /v1/agent/invites (dryRun revoke acquires manager.mu.Lock -> access.json.lock)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				body := `{"action":"revoke","customerId":"1","dryRun":true}`
				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/agent/invites", strings.NewReader(body))
				req.RemoteAddr = "127.0.0.1:43101"
				req.Header.Set("Authorization", "Bearer "+manager.key)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					recordErr(fmt.Sprintf("agent invites iter %d got %d: %s", i, rec.Code, rec.Body.String()))
					return
				}
			}
		}()

		// 4. Concurrent GET /v1/update (reads manager.service under RLock, then openUpdate -> access.json.lock)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
				req.RemoteAddr = "127.0.0.1:43102"
				req.Header.Set("Authorization", "Bearer "+tokenA)
				rec := httptest.NewRecorder()
				manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound {
					recordErr(fmt.Sprintf("update iter %d got %d, want 404", i, rec.Code))
					return
				}
			}
		}()

		wg.Wait()
		elapsed := time.Since(start)
		if errs.Load() > 0 {
			t.Fatalf("stress test had %d errors, first: %s", errs.Load(), <-errCh)
		}
		if elapsed > 8*time.Second {
			t.Fatalf("stress test took %v (suspiciously close to 10s filelock timeout)", elapsed)
		}
	})
}

func TestHandleValidationErrorDoesNotPolluteBook(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(func() time.Time { return now })

	owner := "owner@example.invalid"
	if _, err := manager.handle(AdminRequest{
		Action:     "create",
		Name:       "Fam-Clean",
		Revision:   0,
		OwnerEmail: &owner,
	}); err != nil {
		t.Fatal(err)
	}
	capVal := 42.0
	if _, err := manager.handle(AdminRequest{
		Action:    "capacity",
		Name:      "Fam-Clean",
		Pool:      "Gemini",
		CapacityX: &capVal,
		Revision:  manager.book.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	fam := "Fam-Clean"
	if _, err := manager.handle(AdminRequest{
		Action:   "add",
		Revision: manager.book.Revision,
		Email:    "alice@example.invalid",
		Source:   "wechat",
		Intent:   "renew",
		Note:     "original-note",
		Family:   &fam,
		Term:     Term{Start: "2026-12-01", End: "2027-01-01", Fen: 10000, Product: "Ultra"},
	}); err != nil {
		t.Fatal(err)
	}

	before := cloneDirectory(manager.book)

	// 1. Invalid alias after mutating Source/Intent/Note.
	badAlias := "bad@alias"
	if _, err := manager.handle(AdminRequest{
		Action:   "profile",
		Revision: manager.book.Revision,
		Email:    "alice@example.invalid",
		Source:   "mutated-source",
		Intent:   "mutated-intent",
		Note:     "mutated-note",
		Alias:    &badAlias,
	}); err == nil {
		t.Fatal("expected error for invalid alias")
	}
	if !reflect.DeepEqual(manager.book, before) {
		t.Fatalf("manager.book mutated after bad alias:\ngot:  %+v\nwant: %+v", manager.book, before)
	}

	// 2. Invalid negative QuotaLimitX after mutating Source/Note.
	badLimit := -10.0
	if _, err := manager.handle(AdminRequest{
		Action:      "profile",
		Revision:    manager.book.Revision,
		Email:       "alice@example.invalid",
		Source:      "mutated-source-2",
		Intent:      "mutated-intent-2",
		Note:        "mutated-note-2",
		QuotaLimitX: &badLimit,
	}); err == nil {
		t.Fatal("expected error for negative quotaLimitX")
	}
	if !reflect.DeepEqual(manager.book, before) {
		t.Fatalf("manager.book mutated after bad quotaLimitX")
	}

	// 3. Overlapping renewal term after mutating customer fields.
	if _, err := manager.handle(AdminRequest{
		Action:   "renew",
		Revision: manager.book.Revision,
		Email:    "alice@example.invalid",
		Source:   "mutated-source-3",
		Intent:   "mutated-intent-3",
		Note:     "mutated-note-3",
		Term:     Term{Start: "2026-12-15", End: "2027-01-15", Fen: 10000, Product: "Ultra"},
	}); err == nil {
		t.Fatal("expected error for overlapping term")
	}
	if !reflect.DeepEqual(manager.book, before) {
		t.Fatalf("manager.book mutated after overlapping term")
	}

	// 4. Create family with invalid OwnerEmail after Families slice was appended.
	badOwner := "not-an-email"
	if _, err := manager.handle(AdminRequest{
		Action:     "create",
		Name:       "Fam-BadOwner",
		Revision:   manager.book.Revision,
		OwnerEmail: &badOwner,
	}); err == nil {
		t.Fatal("expected error for invalid owner email")
	}
	if !reflect.DeepEqual(manager.book, before) {
		t.Fatalf("manager.book mutated after create with bad owner email")
	}
}

func TestConcurrencyReportsAndDirectoryMutations(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(func() time.Time { return now })

	seedManagedFamilyMember(t, manager, "Fam-Rep", "alice@example.invalid", now)
	seedManagedFamilyMember(t, manager, "Fam-Rep", "bob@example.invalid", now)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var readErrs atomic.Int64

	// 4 concurrent report readers (plain + audit)
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
				req.RemoteAddr = fmt.Sprintf("127.0.0.1:%d", 44000+id)
				req.Header.Set("Authorization", "Bearer "+manager.key)
				if id%2 == 0 {
					req.Header.Set("Accept", auditMediaType)
				}
				rec := httptest.NewRecorder()
				manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					readErrs.Add(1)
					return
				}
			}
		}(r)
	}

	// Concurrent directory mutations modifying Owners, Capacities, Families, Customers.
	for i := 0; i < 40; i++ {
		manager.mu.Lock()
		rev := manager.book.Revision
		var req AdminRequest
		switch i % 4 {
		case 0:
			capVal := float64(10 + i)
			req = AdminRequest{Action: "capacity", Name: "Fam-Rep", Pool: "Gemini", CapacityX: &capVal, Revision: rev}
		case 1:
			owner := fmt.Sprintf("owner%d@example.invalid", i%3)
			req = AdminRequest{Action: "family-owner", Name: "Fam-Rep", OwnerEmail: &owner, Revision: rev}
		case 2:
			lim := float64(5 + i%10)
			req = AdminRequest{Action: "set-member-limit", Email: "alice@example.invalid", QuotaLimitX: &lim, Revision: rev}
		case 3:
			req = AdminRequest{
				Action:   "profile",
				Email:    "bob@example.invalid",
				Source:   "direct",
				Intent:   "renew",
				Note:     "note-" + strconv.Itoa(i),
				Revision: rev,
			}
		}
		_, err := manager.handle(req)
		manager.mu.Unlock()
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("mutation %d failed: %v", i, err)
		}
	}

	close(stop)
	wg.Wait()
	if n := readErrs.Load(); n > 0 {
		t.Fatalf("report readers encountered %d non-200 responses", n)
	}
}

func TestConcurrencyClockReadDuringReload(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(func() time.Time { return now })
	seedManagedFamilyMember(t, manager, "Fam-Clock", "alice@example.invalid", now)

	stop := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent readers calling manager.now() outside manager.mu:
	// 1. GET /v1/admin/reports
	// 2. POST /v1/admin (list)
	// 3. GET /v1/agent/overview (requireAdmin)
	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/admin/reports", ""},
		{http.MethodPost, "/v1/admin", `{"action":"list"}`},
		{http.MethodGet, "/v1/agent/overview", ""},
	}
	for idx, ep := range endpoints {
		wg.Add(1)
		go func(id int, method, path, body string) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				var rdr *strings.Reader
				if body != "" {
					rdr = strings.NewReader(body)
				} else {
					rdr = strings.NewReader("")
				}
				req := httptest.NewRequest(method, "http://127.0.0.1:3496"+path, rdr)
				req.RemoteAddr = fmt.Sprintf("127.0.0.1:%d", 45000+id)
				req.Header.Set("Authorization", "Bearer "+manager.key)
				if body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				rec := httptest.NewRecorder()
				manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("%s %s got %d: %s", method, path, rec.Code, rec.Body.String())
					return
				}
			}
		}(idx, ep.method, ep.path, ep.body)
	}

	// Repeatedly trigger directory reloads that replace manager.service under manager.mu.Lock().
	for i := 0; i < 40; i++ {
		manager.mu.Lock()
		capVal := float64(20 + i)
		_, err := manager.handle(AdminRequest{
			Action:    "capacity",
			Name:      "Fam-Clock",
			Pool:      "Gemini",
			CapacityX: &capVal,
			Revision:  manager.book.Revision,
		})
		manager.mu.Unlock()
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("reload %d failed: %v", i, err)
		}
	}

	close(stop)
	wg.Wait()
}

func TestConcurrencyCrossReloadLedgerConsistency(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reset := now.Add(4 * 24 * time.Hour)

	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetNow(func() time.Time { return now })

	const (
		familyName   = "Fam-Ledger"
		numMembers   = 25
		devsPerUser  = 4
		totalUploads = numMembers * devsPerUser // 100 concurrent /v1/usage uploads
		inputPerDev  = 0.75
		outputPerDev = 0.50
		usdPerDev    = inputPerDev + outputPerDev
	)

	// Seed a separate member whose UsageSince will be updated repeatedly to trigger
	// Server rebuilds + scrubMemberUsageSince on the same ledger file.
	scrubEmail := "scrub-target@example.invalid"
	seedManagedFamilyMember(t, manager, familyName, scrubEmail, now)

	type deviceCred struct {
		email  string
		token  string
		permit Permit
	}
	creds := make([]deviceCred, 0, totalUploads)
	for m := 0; m < numMembers; m++ {
		email := fmt.Sprintf("member%02d@example.invalid", m)
		tok0, perm0 := seedManagedFamilyMember(t, manager, familyName, email, now)
		creds = append(creds, deviceCred{email: email, token: tok0, permit: perm0})
		for d := 1; d < devsPerUser; d++ {
			tok, perm := issueAndRedeemDevice(t, manager, familyName, email, fmt.Sprintf("dev-%d", d+1))
			creds = append(creds, deviceCred{email: email, token: tok, permit: perm})
		}
	}

	initialLedgerMu := manager.service.mu
	if initialLedgerMu == nil || initialLedgerMu != manager.ledgerMu {
		t.Fatalf("expected service.mu to share manager.ledgerMu")
	}

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	var uploadFails atomic.Int64
	failCh := make(chan string, 16)

	// Launch 100 concurrent /v1/usage requests.
	for i, cred := range creds {
		wg.Add(1)
		go func(idx int, c deviceCred) {
			defer wg.Done()
			<-startGate
			body := makeUsageSnapshot(now, reset, c.permit.Code, inputPerDev, outputPerDev)
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(body))
			req.RemoteAddr = fmt.Sprintf("127.0.0.1:%d", 46000+idx)
			req.Header.Set("Authorization", "Bearer "+c.token)
			rec := httptest.NewRecorder()
			manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				uploadFails.Add(1)
				select {
				case failCh <- fmt.Sprintf("upload %d (%s) got %d", idx, c.email, rec.Code):
				default:
				}
			}
		}(i, cred)
	}

	// Launch concurrent directory reloads + scrubMemberUsageSince on the same family ledger.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-startGate
		for r := 1; r <= 25; r++ {
			since := now.Add(-time.Duration(100-r) * time.Minute).UnixMilli()
			manager.mu.Lock()
			_, err := manager.handle(AdminRequest{
				Action:     "profile",
				Revision:   manager.book.Revision,
				Email:      scrubEmail,
				Source:     "direct",
				Intent:     "renew",
				Note:       "reload-" + strconv.Itoa(r),
				UsageSince: &since,
			})
			rebuiltMu := manager.service.mu
			manager.mu.Unlock()
			if err != nil {
				uploadFails.Add(1)
				select {
				case failCh <- fmt.Sprintf("reload %d failed: %v", r, err):
				default:
				}
				return
			}
			if rebuiltMu != initialLedgerMu {
				uploadFails.Add(1)
				select {
				case failCh <- fmt.Sprintf("reload %d created a new ledger mutex instead of sharing ledgerMu", r):
				default:
				}
				return
			}
		}
	}()

	close(startGate)
	wg.Wait()

	if n := uploadFails.Load(); n > 0 {
		t.Fatalf("cross-reload stress had %d failures, first: %s", n, <-failCh)
	}

	// Verify on-disk ledger retained 100% of all 25 members x 4 devices = 100 device records.
	manager.mu.RLock()
	svc := manager.service
	manager.mu.RUnlock()

	pools, err := svc.read(svc.path(familyName))
	if err != nil {
		t.Fatalf("read persisted ledger: %v", err)
	}
	book := pools["Gemini"]
	if book == nil {
		t.Fatal("missing Gemini pool in persisted ledger")
	}

	var totalUSD float64
	totalDeviceRecords := 0
	for m := 0; m < numMembers; m++ {
		email := fmt.Sprintf("member%02d@example.invalid", m)
		memberKey := digest(email)
		entry, ok := book.Current.Entries[memberKey]
		if !ok {
			t.Fatalf("lost member entry for %s", email)
		}
		devs := book.Current.memberDevices(memberKey)
		if len(devs) != devsPerUser {
			t.Fatalf("member %s has %d device records, want %d (lost %d updates)", email, len(devs), devsPerUser, devsPerUser-len(devs))
		}
		totalDeviceRecords += len(devs)
		wantMemberUSD := float64(devsPerUser) * usdPerDev
		if math.Abs(entry.USD()-wantMemberUSD) > 1e-6 {
			t.Fatalf("member %s USD = %.4f, want %.4f", email, entry.USD(), wantMemberUSD)
		}
		totalUSD += entry.USD()
	}

	if totalDeviceRecords != totalUploads {
		t.Fatalf("persisted device records = %d, want %d", totalDeviceRecords, totalUploads)
	}
	wantTotalUSD := float64(totalUploads) * usdPerDev
	if math.Abs(totalUSD-wantTotalUSD) > 1e-6 {
		t.Fatalf("total persisted USD = %.4f, want %.4f", totalUSD, wantTotalUSD)
	}
}
