package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/testenv"
)

func TestParseAgyUsageJSON(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.43,"reset_time":"2026-12-25T08:51:40Z"},{"id":"gemini-5h","window":"5h","remaining_fraction":1,"reset_time":"2026-12-20T17:29:21Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":0.85,"reset_time":"1970-01-01T00:00:00Z"},{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`)
	now := time.Date(2026, 12, 20, 12, 30, 0, 0, time.UTC)
	items, err := ParseAgyUsageJSON("Owner@Example.com", raw, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("want 2 pools, got %d: %+v", len(items), items)
	}
	gem := items[0]
	if gem.Email != "owner@example.com" || gem.Pool != "Gemini" || gem.Used != 57 || gem.Source != "agy-live" || gem.Reset == 0 || gem.SessionUsed == nil || *gem.SessionUsed != 0 {
		t.Fatalf("unexpected Gemini item: %+v", gem)
	}
	tp := items[1]
	if tp.Pool != "Claude & GPT" || tp.Used != 15 || tp.Reset != 0 || tp.SessionReset != 0 {
		t.Fatalf("unexpected 3p item: %+v", tp)
	}
}

func TestRefreshAllQuotasLiveAndFallback(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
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

	strPtr := func(s string) *string { return &s }
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Name: "Family-A", OwnerEmail: strPtr("owner1@example.com")}); err != nil {
		t.Fatal(err)
	}
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: 1, Name: "Family-B", OwnerEmail: strPtr("owner2@example.com")}); err != nil {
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
	nowMS := time.Now().UnixMilli()
	resetMS := time.Now().Add(3 * 24 * time.Hour).UnixMilli()
	sessZero := 0.0
	runIsolatedAgyUsage = func(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
		if email == "owner1@example.com" {
			return []LocalAccountQuota{{
				Email: email, Pool: "Gemini", Used: 41.5, Reset: resetMS, Read: nowMS,
				SessionUsed: &sessZero, SessionReset: nowMS + 3600000, Source: "agy-live",
			}}, true, nil
		}
		return nil, false, nil
	}
	runOrcaAccountList = func(ctx context.Context) ([]byte, error) {
		return json.Marshal(map[string]any{
			"ok": true,
			"result": map[string]any{
				"rateLimits": map[string]any{
					"antigravityAccounts": []map[string]any{
						{
							"accountId": "acc2",
							"email":     "owner2@example.com",
							"rateLimits": map[string]any{
								"status":    "ok",
								"updatedAt": nowMS - 60000,
								"buckets": []map[string]any{
									{"id": "gemini-weekly", "group": "Gemini Models", "usedPercent": 22, "windowMinutes": 10080, "resetsAt": resetMS},
								},
							},
						},
					},
				},
			},
		})
	}

	res, err := RefreshAllQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.LiveCount != 1 || res.CachedCount != 1 || res.NeedsLoginCount != 1 || res.Synced != 2 {
		t.Fatalf("unexpected refresh result: %+v", res)
	}
	client, err := family.Load()
	if err != nil {
		t.Fatal(err)
	}
	reports, err := client.Reports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if reports.RefreshCompletedAt == 0 || len(reports.Reports) != 2 {
		t.Fatalf("unexpected reports after refresh: %+v", reports)
	}
	if reports.Reports[0].RefreshStatus == nil || reports.Reports[0].RefreshStatus.Mode != "live-agy" || *reports.Reports[0].Pools[0].Used != 41.5 {
		t.Fatalf("unexpected Family-A after live refresh: %+v", reports.Reports[0])
	}
	if reports.Reports[1].RefreshStatus == nil || reports.Reports[1].RefreshStatus.Mode != "orca-cache" || !reports.Reports[1].RefreshStatus.NeedsLogin || *reports.Reports[1].Pools[0].Used != 22 {
		t.Fatalf("unexpected Family-B after fallback refresh: %+v", reports.Reports[1])
	}
}

func TestRunDoesNotPollAdminRefreshLoop(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	var adminHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/admin" {
			adminHits.Add(1)
		}
		rw.WriteHeader(http.StatusOK)
		_, _ = rw.Write([]byte(`{"families":["Family-A"],"owners":{"Family-A":"owner1@example.com"},"refreshRequestedAt":9999999999999}`))
	}))
	defer srv.Close()

	adminKey := strings.Repeat("a", 64)
	viewHash := sha256.Sum256([]byte("family-view:" + adminKey))
	cfg, _ := json.Marshal(map[string]string{
		"server": srv.URL,
		"admin":  adminKey,
		"view":   hex.EncodeToString(viewHash[:]),
	})
	if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), cfg, 0600); err != nil {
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

	var hasCalls, isoCalls, orcaCalls atomic.Int32
	HasLocalQuotaSources = func() bool {
		hasCalls.Add(1)
		return true
	}
	runIsolatedAgyUsage = func(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
		isoCalls.Add(1)
		return nil, false, nil
	}
	runOrcaAccountList = func(ctx context.Context) ([]byte, error) {
		orcaCalls.Add(1)
		return nil, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !Running() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !Running() {
		cancel()
		<-done
		t.Fatal("Run() did not mark Running() true")
	}

	// Give any stray background goroutine time to fire; the removed
	// runAdminQuotaRefreshLoop checked HasLocalQuotaSources() immediately.
	time.Sleep(120 * time.Millisecond)
	cancel()
	<-done

	if Running() {
		t.Fatal("Running() remained true after context cancel")
	}
	if hasCalls.Load() != 0 || isoCalls.Load() != 0 || orcaCalls.Load() != 0 || adminHits.Load() != 0 {
		t.Fatalf("Run() unexpectedly triggered local admin quota refresh loop: hasLocal=%d iso=%d orca=%d adminHits=%d",
			hasCalls.Load(), isoCalls.Load(), orcaCalls.Load(), adminHits.Load())
	}
}

func TestLocalQuotaCommandsUseProc(t *testing.T) {
	bareExec := regexp.MustCompile(`\bexec\.Command(Context)?\(`)
	for _, rel := range []string{"agy_refresh.go", "orca_quotas.go", filepath.Join("..", "vps_refresher.go")} {
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(data)
		if bareExec.MatchString(text) {
			t.Fatalf("%s must use proc.CommandContext instead of exec.CommandContext", rel)
		}
		if !strings.Contains(text, "proc.CommandContext(") {
			t.Fatalf("%s expected to invoke proc.CommandContext", rel)
		}
	}
}
