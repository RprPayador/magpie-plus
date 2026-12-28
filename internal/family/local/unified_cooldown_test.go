package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

func TestUnifiedLocalCooldownAndBidirectionalQuotasSync(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	provider.ForgetKeptCardsForTest()
	resetAutoRefreshForTest()
	t.Cleanup(func() {
		provider.ForgetKeptCardsForTest()
		resetAutoRefreshForTest()
	})

	dir := t.TempDir()
	manager, err := family.NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(manager)
	defer srv.Close()

	keyBytes, err := os.ReadFile(filepath.Join(dir, "admin.key"))
	if err != nil {
		t.Fatal(err)
	}
	adminKey := string(keyBytes)
	viewHash := sha256.Sum256([]byte("family-view:" + adminKey))
	cfg, _ := json.Marshal(map[string]string{
		"server": srv.URL,
		"admin":  adminKey,
		"view":   hex.EncodeToString(viewHash[:]),
	})
	if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}

	owner := "unified@example.com"
	strPtr := func(s string) *string { return &s }
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Name: "Family-U1", OwnerEmail: strPtr(owner)}); err != nil {
		t.Fatal(err)
	}

	prevHas := HasLocalQuotaSources
	prevIso := runIsolatedAgyUsage
	prevOrca := runOrcaAccountList
	t.Cleanup(func() {
		HasLocalQuotaSources = prevHas
		runIsolatedAgyUsage = prevIso
		runOrcaAccountList = prevOrca
	})

	HasLocalQuotaSources = func() bool { return true }
	runOrcaAccountList = func(ctx context.Context) ([]byte, error) { return nil, nil }

	readAt := time.Now().Truncate(time.Second)
	resetMS := readAt.Add(5 * 24 * time.Hour).UnixMilli()
	sessUsed := 8.5
	var isoCalls atomic.Int32
	runIsolatedAgyUsage = func(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
		isoCalls.Add(1)
		return []LocalAccountQuota{{
			Email:        email,
			Pool:         "Gemini",
			Used:         27.25,
			Reset:        resetMS,
			Read:         readAt.UnixMilli(),
			SessionUsed:  &sessUsed,
			SessionReset: readAt.Add(3 * time.Hour).UnixMilli(),
			Source:       "agy-live",
		}}, true, nil
	}

	// 1. First RefreshAllQuotas runs isolated agy usage once and writes back to quotas.json.
	res1, err := RefreshAllQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !res1.OK || res1.LiveCount != 1 || isoCalls.Load() != 1 {
		t.Fatalf("unexpected first refresh: res=%+v isoCalls=%d", res1, isoCalls.Load())
	}

	// 2. provider.CachedAgyCards immediately reflects the agy-live reading with matching ReadAt.
	cards := provider.CachedAgyCards(owner, time.Now().Add(time.Second))
	if len(cards) != 1 || cards[0].ReadAt == nil || !cards[0].ReadAt.Equal(readAt) {
		t.Fatalf("CachedAgyCards did not reflect RefreshAllQuotas reading: %+v", cards)
	}
	var foundWeekly bool
	for _, w := range cards[0].Windows {
		if w.Pool == "Gemini" && w.Name == "7 days" && w.Used == 27.25 {
			foundWeekly = true
		}
	}
	if !foundWeekly {
		t.Fatalf("CachedAgyCards missing Gemini 7d 27.25%% window: %+v", cards[0].Windows)
	}

	// 3. Second RefreshAllQuotas within 3-minute cooldown reuses cached reading without calling runIsolatedAgyUsage.
	res2, err := RefreshAllQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !res2.OK || res2.LiveCount != 1 || isoCalls.Load() != 1 {
		t.Fatalf("second refresh within cooldown unexpectedly ran agy: res=%+v isoCalls=%d", res2, isoCalls.Load())
	}

	// 4. Local scheduler canAutoRefresh also respects the unified per-account cooldown.
	if canAutoRefresh("upload-slot-1", owner, time.Now()) {
		t.Fatal("canAutoRefresh returned true despite fresh unified per-account cooldown")
	}
}

func TestRefreshAllQuotasPerOwnerSingleflightAndParallelOwners(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg-cache"))
	provider.ForgetKeptCardsForTest()
	resetAutoRefreshForTest()
	t.Cleanup(func() {
		provider.ForgetKeptCardsForTest()
		resetAutoRefreshForTest()
	})

	prevIso := runIsolatedAgyUsage
	t.Cleanup(func() { runIsolatedAgyUsage = prevIso })

	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	now := time.Now().Truncate(time.Second)
	resetMS := now.Add(4 * 24 * time.Hour).UnixMilli()

	runIsolatedAgyUsage = func(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return []LocalAccountQuota{{
			Email:  email,
			Pool:   "Gemini",
			Used:   19.0,
			Reset:  resetMS,
			Read:   now.UnixMilli(),
			Source: "agy-live",
		}}, true, nil
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, signedIn, _, _, err := refreshOwnerQuota(t.Context(), "SameOwner@Example.com", now)
			if err != nil || !signedIn || len(items) != 1 || items[0].Used != 19.0 {
				t.Errorf("unexpected refreshOwnerQuota result: items=%+v signedIn=%v err=%v", items, signedIn, err)
			}
		}()
	}

	<-started
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 6 concurrent callers to 1 runIsolatedAgyUsage call, got %d", got)
	}
}
