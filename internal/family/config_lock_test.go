package family

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/testenv"
)

func seedManagedMemberInvite(t *testing.T, manager *Managed, familyName, email string) string {
	t.Helper()
	manager.mu.Lock()
	defer manager.mu.Unlock()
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
			t.Fatalf("create family %s: %v", familyName, err)
		}
		rev = manager.book.Revision
	}
	fam := familyName
	if _, err := manager.handle(AdminRequest{
		Action:   "add",
		Revision: rev,
		Email:    email,
		Source:   "self",
		Intent:   "active",
		Family:   &fam,
		Term:     Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100},
	}); err != nil {
		t.Fatalf("add member %s: %v", email, err)
	}
	rev = manager.book.Revision
	res, err := manager.handle(AdminRequest{
		Action:   "invite",
		Revision: rev,
		Email:    email,
	})
	if err != nil {
		t.Fatalf("invite member %s: %v", email, err)
	}
	return res.Invite
}

func assertLockFreeNow(t *testing.T, lockPath string) {
	t.Helper()
	start := time.Now()
	unlock, held := filelock.Lock(lockPath, 150*time.Millisecond)
	elapsed := time.Since(start)
	if !held {
		t.Fatalf("expected %s to be unlocked during slow HTTP request, timed out after %v", lockPath, elapsed)
	}
	unlock()
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("expected immediate lock acquisition (<150ms), took %v", elapsed)
	}
}

func TestConfigLockNotHeldDuringSlowRequests(t *testing.T) {
	t.Run("UploadIfEnrolled", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)
		lockPath := filepath.Join(home, ".magpie-family.json.lock")

		manager, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		const (
			loginA = "slow-upload-a@example.invalid"
			loginB = "slow-upload-b@example.invalid"
		)
		invA := seedManagedMemberInvite(t, manager, "Fam-Lock-Upload", loginA)
		invB := seedManagedMemberInvite(t, manager, "Fam-Lock-Upload", loginB)

		inUsage := make(chan struct{}, 1)
		releaseUsage := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/usage" {
				select {
				case inUsage <- struct{}{}:
				default:
				}
				select {
				case <-releaseUsage:
				case <-req.Context().Done():
					return
				}
			}
			manager.ServeHTTP(rw, req)
		}))
		defer srv.Close()

		if err := Join(t.Context(), srv.URL, invA, loginA); err != nil {
			t.Fatalf("Join A: %v", err)
		}
		if err := Join(t.Context(), srv.URL, invB, loginB); err != nil {
			t.Fatalf("Join B: %v", err)
		}
		client, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		slotA, ok := client.SlotForLogin(loginA)
		if !ok {
			t.Fatal("missing slot A")
		}
		slotB, ok := client.SlotForLogin(loginB)
		if !ok {
			t.Fatal("missing slot B")
		}

		now := time.Now().Add(time.Second)
		snapA := weekly(now, now.Add(time.Hour), 20, 4)
		snapA.Windows[0].Codes = []string{slotA.Permit.Code}
		snapA.Windows[0].Incomplete = true
		snapA.Binding = LoginBinding(loginA)
		snapA.PermitBinding = slotA.PermitHash()

		uploadErrCh := make(chan error, 1)
		go func() {
			uploadErrCh <- client.UploadIfEnrolled(t.Context(), snapA)
		}()

		select {
		case <-inUsage:
		case <-time.After(3 * time.Second):
			close(releaseUsage)
			t.Fatal("timed out waiting for /v1/usage to start")
		}

		defer func() {
			select {
			case <-releaseUsage:
			default:
				close(releaseUsage)
			}
		}()

		assertLockFreeNow(t, lockPath)

		updatedPermit := slotB.Permit
		updatedPermit.Until += 60_000
		client.cacheSlotPermit(slotB.Binding, slotB.Upload, updatedPermit, slotB.Binding)
		afterCache, err := Load()
		if err != nil {
			t.Fatalf("Load after cacheSlotPermit: %v", err)
		}
		gotB, ok := afterCache.SlotForLogin(loginB)
		if !ok || gotB.Permit.Until != updatedPermit.Until {
			t.Fatalf("cacheSlotPermit did not persist while /v1/usage was blocked: got %+v, want Until=%d", gotB, updatedPermit.Until)
		}

		if err := StopUpload(LoginBinding(loginB)); err != nil {
			t.Fatalf("StopUpload(B) while /v1/usage blocked: %v", err)
		}
		afterStop, err := Load()
		if err != nil {
			t.Fatalf("Load after StopUpload: %v", err)
		}
		if _, ok := afterStop.SlotForLogin(loginB); ok {
			t.Fatal("slot B still present after StopUpload")
		}

		close(releaseUsage)
		if err := <-uploadErrCh; err != nil {
			t.Fatalf("UploadIfEnrolled failed: %v", err)
		}
	})

	t.Run("Join", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)
		lockPath := filepath.Join(home, ".magpie-family.json.lock")

		manager, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		const (
			loginA = "slow-join-a@example.invalid"
			loginB = "slow-join-b@example.invalid"
		)
		invA := seedManagedMemberInvite(t, manager, "Fam-Lock-Join", loginA)
		invB := seedManagedMemberInvite(t, manager, "Fam-Lock-Join", loginB)

		var blockNextRedeem sync.Mutex
		blockRedeem := false
		inRedeem := make(chan struct{}, 1)
		releaseRedeem := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/redeem" {
				blockNextRedeem.Lock()
				shouldBlock := blockRedeem
				blockNextRedeem.Unlock()
				if shouldBlock {
					select {
					case inRedeem <- struct{}{}:
					default:
					}
					select {
					case <-releaseRedeem:
					case <-req.Context().Done():
						return
					}
				}
			}
			manager.ServeHTTP(rw, req)
		}))
		defer srv.Close()

		if err := Join(t.Context(), srv.URL, invA, loginA); err != nil {
			t.Fatalf("Join A: %v", err)
		}
		client, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		slotA, ok := client.SlotForLogin(loginA)
		if !ok {
			t.Fatal("missing slot A")
		}

		blockNextRedeem.Lock()
		blockRedeem = true
		blockNextRedeem.Unlock()

		joinErrCh := make(chan error, 1)
		go func() {
			joinErrCh <- Join(t.Context(), srv.URL, invB, loginB)
		}()

		select {
		case <-inRedeem:
		case <-time.After(3 * time.Second):
			close(releaseRedeem)
			t.Fatal("timed out waiting for /v1/redeem to start")
		}

		defer func() {
			select {
			case <-releaseRedeem:
			default:
				close(releaseRedeem)
			}
		}()

		assertLockFreeNow(t, lockPath)

		updatedPermit := slotA.Permit
		updatedPermit.Until += 60_000
		client.cacheSlotPermit(slotA.Binding, slotA.Upload, updatedPermit, slotA.Binding)
		afterCache, err := Load()
		if err != nil {
			t.Fatalf("Load after cacheSlotPermit: %v", err)
		}
		gotA, ok := afterCache.SlotForLogin(loginA)
		if !ok || gotA.Permit.Until != updatedPermit.Until {
			t.Fatalf("cacheSlotPermit did not persist while /v1/redeem was blocked: got %+v", gotA)
		}

		if err := StopUpload(LoginBinding(loginA)); err != nil {
			t.Fatalf("StopUpload(A) while /v1/redeem blocked: %v", err)
		}

		close(releaseRedeem)
		if err := <-joinErrCh; err != nil {
			t.Fatalf("Join B failed: %v", err)
		}

		finalCfg, err := Load()
		if err != nil {
			t.Fatalf("final Load: %v", err)
		}
		if _, ok := finalCfg.SlotForLogin(loginB); !ok {
			t.Fatal("expected slot B to be persisted")
		}
		if _, ok := finalCfg.SlotForLogin(loginA); ok {
			t.Fatal("Join B overwrote concurrent StopUpload(A) with stale snapshot")
		}
	})

	t.Run("AdminReadOnly", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)
		lockPath := filepath.Join(home, ".magpie-family.json.lock")

		manager, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		const loginA = "slow-admin-ro@example.invalid"
		invA := seedManagedMemberInvite(t, manager, "Fam-Lock-AdminRO", loginA)

		var blockMu sync.Mutex
		blockAdmin := false
		inAdmin := make(chan struct{}, 1)
		releaseAdmin := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/admin" {
				blockMu.Lock()
				shouldBlock := blockAdmin
				blockMu.Unlock()
				if shouldBlock {
					select {
					case inAdmin <- struct{}{}:
					default:
					}
					select {
					case <-releaseAdmin:
					case <-req.Context().Done():
						return
					}
				}
			}
			manager.ServeHTTP(rw, req)
		}))
		defer srv.Close()

		if _, err := Admin(t.Context(), srv.URL, manager.key, AdminRequest{Action: "list"}); err != nil {
			t.Fatalf("Admin connect: %v", err)
		}
		if err := Join(t.Context(), srv.URL, invA, loginA); err != nil {
			t.Fatalf("Join A: %v", err)
		}
		client, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		slotA, ok := client.SlotForLogin(loginA)
		if !ok {
			t.Fatal("missing slot A")
		}

		blockMu.Lock()
		blockAdmin = true
		blockMu.Unlock()

		adminErrCh := make(chan error, 1)
		go func() {
			_, err := Admin(t.Context(), "", "", AdminRequest{Action: "list"})
			adminErrCh <- err
		}()

		select {
		case <-inAdmin:
		case <-time.After(3 * time.Second):
			close(releaseAdmin)
			t.Fatal("timed out waiting for /v1/admin to start")
		}

		defer func() {
			select {
			case <-releaseAdmin:
			default:
				close(releaseAdmin)
			}
		}()

		assertLockFreeNow(t, lockPath)

		updatedPermit := slotA.Permit
		updatedPermit.Until += 60_000
		client.cacheSlotPermit(slotA.Binding, slotA.Upload, updatedPermit, slotA.Binding)
		if err := StopUpload(LoginBinding(loginA)); err != nil {
			t.Fatalf("StopUpload(A) while read-only Admin blocked: %v", err)
		}

		close(releaseAdmin)
		if err := <-adminErrCh; err != nil {
			t.Fatalf("read-only Admin failed: %v", err)
		}
	})

	t.Run("AdminConnect", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)
		lockPath := filepath.Join(home, ".magpie-family.json.lock")

		manager, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		const loginA = "slow-admin-connect@example.invalid"
		invA := seedManagedMemberInvite(t, manager, "Fam-Lock-AdminConn", loginA)

		inAdmin := make(chan struct{}, 1)
		releaseAdmin := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/admin" {
				select {
				case inAdmin <- struct{}{}:
				default:
				}
				select {
				case <-releaseAdmin:
				case <-req.Context().Done():
					return
				}
			}
			manager.ServeHTTP(rw, req)
		}))
		defer srv.Close()

		if err := Join(t.Context(), srv.URL, invA, loginA); err != nil {
			t.Fatalf("Join A: %v", err)
		}
		client, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		slotA, ok := client.SlotForLogin(loginA)
		if !ok {
			t.Fatal("missing slot A")
		}

		adminErrCh := make(chan error, 1)
		go func() {
			_, err := Admin(t.Context(), srv.URL, manager.key, AdminRequest{Action: "list"})
			adminErrCh <- err
		}()

		select {
		case <-inAdmin:
		case <-time.After(3 * time.Second):
			close(releaseAdmin)
			t.Fatal("timed out waiting for /v1/admin connect to start")
		}

		defer func() {
			select {
			case <-releaseAdmin:
			default:
				close(releaseAdmin)
			}
		}()

		assertLockFreeNow(t, lockPath)

		updatedPermit := slotA.Permit
		updatedPermit.Until += 60_000
		client.cacheSlotPermit(slotA.Binding, slotA.Upload, updatedPermit, slotA.Binding)
		if err := StopUpload(LoginBinding(loginA)); err != nil {
			t.Fatalf("StopUpload(A) while Admin connect blocked: %v", err)
		}

		close(releaseAdmin)
		if err := <-adminErrCh; err != nil {
			t.Fatalf("Admin connect failed: %v", err)
		}

		finalCfg, err := Load()
		if err != nil {
			t.Fatalf("final Load: %v", err)
		}
		if !finalCfg.CanAdmin() || !finalCfg.CanView() || finalCfg.BaseServer() != srv.URL {
			t.Fatalf("Admin connect did not persist admin credentials: %+v", finalCfg)
		}
		if _, ok := finalCfg.SlotForLogin(loginA); ok {
			t.Fatal("Admin connect overwrote concurrent StopUpload(A) with stale snapshot")
		}
	})
}

func TestConcurrentJoinRMWPreservesAllSlots(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const (
		loginA = "rmw-join-a@example.invalid"
		loginB = "rmw-join-b@example.invalid"
	)
	invA := seedManagedMemberInvite(t, manager, "Fam-RMW-Join", loginA)
	invB := seedManagedMemberInvite(t, manager, "Fam-RMW-Join", loginB)

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/redeem" {
			entered <- struct{}{}
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
		}
		manager.ServeHTTP(rw, req)
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = Join(t.Context(), srv.URL, invA, loginA)
	}()
	go func() {
		defer wg.Done()
		errs[1] = Join(t.Context(), srv.URL, invB, loginB)
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			wg.Wait()
			t.Fatalf("timed out waiting for both concurrent Join requests to reach /v1/redeem (got %d/2)", i)
		}
	}
	close(release)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("Join %d failed: %v", i, err)
		}
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Slots()) != 2 {
		t.Fatalf("expected 2 slots after concurrent Join, got %d", len(loaded.Slots()))
	}
	now := time.Now().Add(time.Second)
	if !loaded.LocalPermit(loginA, now) || !loaded.LocalPermit(loginB, now) {
		t.Fatalf("expected both slots to retain valid permits after concurrent Join: slots=%+v", loaded.Slots())
	}
}

func TestConcurrentJoinAndAdminConnectRMWPreservesBoth(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const loginA = "rmw-join-admin@example.invalid"
	invA := seedManagedMemberInvite(t, manager, "Fam-RMW-Both", loginA)

	entered := make(chan string, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/redeem" || req.URL.Path == "/v1/admin" {
			entered <- req.URL.Path
			select {
			case <-release:
			case <-req.Context().Done():
				return
			}
		}
		manager.ServeHTTP(rw, req)
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	var joinErr, adminErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		joinErr = Join(t.Context(), srv.URL, invA, loginA)
	}()
	go func() {
		defer wg.Done()
		_, adminErr = Admin(t.Context(), srv.URL, manager.key, AdminRequest{Action: "list"})
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			close(release)
			wg.Wait()
			t.Fatalf("timed out waiting for both Join and Admin to enter HTTP handlers (got %d/2)", i)
		}
	}
	close(release)
	wg.Wait()

	if joinErr != nil {
		t.Fatalf("Join failed: %v", joinErr)
	}
	if adminErr != nil {
		t.Fatalf("Admin connect failed: %v", adminErr)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.CanAdmin() || !loaded.CanView() || loaded.BaseServer() != srv.URL {
		t.Fatalf("expected admin credentials to be preserved, got %+v", loaded)
	}
	now := time.Now().Add(time.Second)
	if !loaded.LocalPermit(loginA, now) {
		t.Fatalf("expected joined slot A to be preserved alongside admin config, got slots=%+v", loaded.Slots())
	}
}

func TestConcurrentAdminConnectConflictRejected(t *testing.T) {
	t.Run("DifferentServers", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)

		mgr1, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		mgr2, err := NewManaged(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		entered := make(chan int, 2)
		release := make(chan struct{})
		wrap := func(id int, m *Managed) *httptest.Server {
			return httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/v1/admin" {
					entered <- id
					select {
					case <-release:
					case <-req.Context().Done():
						return
					}
				}
				m.ServeHTTP(rw, req)
			}))
		}
		srv1 := wrap(1, mgr1)
		defer srv1.Close()
		srv2 := wrap(2, mgr2)
		defer srv2.Close()

		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[0] = Admin(t.Context(), srv1.URL, mgr1.key, AdminRequest{Action: "list"})
		}()
		go func() {
			defer wg.Done()
			_, errs[1] = Admin(t.Context(), srv2.URL, mgr2.key, AdminRequest{Action: "list"})
		}()

		for i := 0; i < 2; i++ {
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				close(release)
				wg.Wait()
				t.Fatalf("timed out waiting for both Admin connect calls to enter /v1/admin (got %d/2)", i)
			}
		}
		close(release)
		wg.Wait()

		var okCount, deniedCount int
		for _, err := range errs {
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, ErrDenied):
				deniedCount++
			default:
				t.Fatalf("unexpected Admin error: %v", err)
			}
		}
		if okCount != 1 || deniedCount != 1 {
			t.Fatalf("expected 1 success and 1 ErrDenied, got errs=%v", errs)
		}

		loaded, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if errs[0] == nil {
			if loaded.BaseServer() != srv1.URL || loaded.admin != mgr1.key {
				t.Fatalf("saved config does not match winner 1: %+v", loaded)
			}
		} else {
			if loaded.BaseServer() != srv2.URL || loaded.admin != mgr2.key {
				t.Fatalf("saved config does not match winner 2: %+v", loaded)
			}
		}
	})

	t.Run("DifferentKeysSameServer", func(t *testing.T) {
		home := t.TempDir()
		testenv.SetHome(t, home)

		key1 := strings.Repeat("a", 64)
		key2 := strings.Repeat("b", 64)

		entered := make(chan string, 2)
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/admin" {
				entered <- req.Header.Get("Authorization")
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
				rw.Header().Set("Content-Type", "application/json")
				_, _ = rw.Write([]byte(`{}`))
				return
			}
			http.NotFound(rw, req)
		}))
		defer srv.Close()

		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[0] = Admin(context.Background(), srv.URL, key1, AdminRequest{Action: "list"})
		}()
		go func() {
			defer wg.Done()
			_, errs[1] = Admin(context.Background(), srv.URL, key2, AdminRequest{Action: "list"})
		}()

		for i := 0; i < 2; i++ {
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				close(release)
				wg.Wait()
				t.Fatalf("timed out waiting for both Admin connect calls to enter /v1/admin (got %d/2)", i)
			}
		}
		close(release)
		wg.Wait()

		var okCount, deniedCount int
		for _, err := range errs {
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, ErrDenied):
				deniedCount++
			default:
				t.Fatalf("unexpected Admin error: %v", err)
			}
		}
		if okCount != 1 || deniedCount != 1 {
			t.Fatalf("expected 1 success and 1 ErrDenied, got errs=%v", errs)
		}

		loaded, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if errs[0] == nil {
			if loaded.admin != key1 || loaded.view != viewerKey(key1) {
				t.Fatalf("saved config does not match winner key1: %+v", loaded)
			}
		} else {
			if loaded.admin != key2 || loaded.view != viewerKey(key2) {
				t.Fatalf("saved config does not match winner key2: %+v", loaded)
			}
		}
	})
}
