package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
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

func TestParseAgyUsageJSONParityWithSharedParser(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	raw := []byte("\xef\xbb\xbfnotice: header\n" + `{
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {
          "name": "Gemini Models",
          "buckets": [
            {
              "id": "gemini-5h",
              "window": "5h",
              "remaining_fraction": 0.9810498952865601,
              "reset_time": "2026-12-29T17:00:00Z"
            },
            {
              "id": "gemini-weekly",
              "window": "weekly",
              "remaining_fraction": 0.9662105441093445,
              "reset_time": "2027-01-05T00:00:00Z"
            },
            {
              "id": "gemini-disabled",
              "window": "weekly",
              "remaining_fraction": 0.1,
              "disabled": true
            }
          ]
        },
        {
          "name": "Claude and GPT models",
          "buckets": [
            {
              "id": "3p-5h",
              "window": "5h",
              "reset_time": "2026-12-29T17:00:00Z"
            },
            {
              "id": "3p-weekly",
              "window": "7d",
              "remaining_fraction": 0,
              "reset_time": "2027-01-05T00:00:00Z"
            }
          ]
        },
        {
          "name": "GPT",
          "buckets": [
            {
              "id": "gpt-weekly",
              "window": "weekly"
            }
          ]
        }
      ]
    }
  }
}`)

	vpsSnaps, err := family.ParseVPSAgyUsageJSON("Fam-Parity", raw, now)
	if err != nil {
		t.Fatalf("ParseVPSAgyUsageJSON failed: %v", err)
	}
	localItems, err := ParseAgyUsageJSON("Owner@Example.com", raw, now)
	if err != nil {
		t.Fatalf("ParseAgyUsageJSON failed: %v", err)
	}
	if len(localItems) != len(vpsSnaps) || len(localItems) != 2 {
		t.Fatalf("parity mismatch: vps=%d local=%d", len(vpsSnaps), len(localItems))
	}
	for i := range vpsSnaps {
		if localItems[i].Pool != vpsSnaps[i].Pool {
			t.Fatalf("pool[%d] mismatch: local=%q vps=%q", i, localItems[i].Pool, vpsSnaps[i].Pool)
		}
		if localItems[i].Source != "agy-live" {
			t.Fatalf("expected Source=agy-live, got %q", localItems[i].Source)
		}
		if vpsSnaps[i].Used == nil || math.Abs(localItems[i].Used-*vpsSnaps[i].Used) > 1e-9 {
			t.Fatalf("used[%d] mismatch: local=%v vps=%v", i, localItems[i].Used, vpsSnaps[i].Used)
		}
		if localItems[i].Reset != vpsSnaps[i].Reset || localItems[i].Read != vpsSnaps[i].Read || localItems[i].SessionReset != vpsSnaps[i].SessionReset {
			t.Fatalf("timestamps[%d] mismatch: local=%+v vps=%+v", i, localItems[i], vpsSnaps[i])
		}
		if (localItems[i].SessionUsed == nil) != (vpsSnaps[i].SessionUsed == nil) {
			t.Fatalf("sessionUsed presence[%d] mismatch: local=%v vps=%v", i, localItems[i].SessionUsed, vpsSnaps[i].SessionUsed)
		}
		if localItems[i].SessionUsed != nil && math.Abs(*localItems[i].SessionUsed-*vpsSnaps[i].SessionUsed) > 1e-9 {
			t.Fatalf("sessionUsed[%d] mismatch: local=%v vps=%v", i, *localItems[i].SessionUsed, *vpsSnaps[i].SessionUsed)
		}
	}
	if localItems[0].Used != 3.3789 || *localItems[0].SessionUsed != 1.895 {
		t.Fatalf("unexpected 4-decimal precision on Gemini: %+v", localItems[0])
	}
	if localItems[1].Used != 100 || localItems[1].SessionUsed != nil {
		t.Fatalf("unexpected explicit-zero / missing-5h result on Claude & GPT: %+v", localItems[1])
	}

	noValid := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-weekly","window":"weekly"},{"id":"gemini-disabled","window":"weekly","remaining_fraction":0.2,"disabled":true}]}]}}}`)
	if _, err := ParseAgyUsageJSON("owner@example.com", noValid, now); !errors.Is(err, ErrNoQuota) {
		t.Fatalf("expected ErrNoQuota when no valid weekly pools exist, got %v", err)
	}
}

func TestRefreshAllQuotasTimestampsReflectCompletion(t *testing.T) {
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
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Name: "Fam-TS-Live", OwnerEmail: strPtr("ts-live@example.invalid")}); err != nil {
		t.Fatal(err)
	}
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: 1, Name: "Fam-TS-NoLogin", OwnerEmail: strPtr("ts-nologin@example.invalid")}); err != nil {
		t.Fatal(err)
	}
	if _, err := family.Admin(t.Context(), "", "", family.AdminRequest{Action: "create", Revision: 2, Name: "Fam-TS-Err", OwnerEmail: strPtr("ts-err@example.invalid")}); err != nil {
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
	runOrcaAccountList = func(ctx context.Context) ([]byte, error) {
		return nil, ErrNoQuota
	}

	resetMS := time.Now().Add(3 * 24 * time.Hour).UnixMilli()
	var liveDoneMS, noLoginDoneMS, errDoneMS atomic.Int64
	runIsolatedAgyUsage = func(ctx context.Context, email string) ([]LocalAccountQuota, bool, error) {
		time.Sleep(35 * time.Millisecond)
		doneMS := time.Now().UnixMilli()
		switch email {
		case "ts-live@example.invalid":
			liveDoneMS.Store(doneMS)
			return []LocalAccountQuota{{
				Email:  email,
				Pool:   "Gemini",
				Used:   12.5,
				Reset:  resetMS,
				Read:   doneMS,
				Source: "agy-live",
			}}, true, nil
		case "ts-nologin@example.invalid":
			noLoginDoneMS.Store(doneMS)
			return nil, false, nil
		case "ts-err@example.invalid":
			errDoneMS.Store(doneMS)
			return nil, true, errors.New("simulated agy failure")
		default:
			return nil, false, nil
		}
	}

	startMS := time.Now().UnixMilli()
	res, err := RefreshAllQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.LiveCount != 1 || res.NeedsLoginCount != 1 {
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

	stLive := reports.RefreshStatuses["Fam-TS-Live"]
	stNoLogin := reports.RefreshStatuses["Fam-TS-NoLogin"]
	stErr := reports.RefreshStatuses["Fam-TS-Err"]

	if stLive.UpdatedAt < liveDoneMS.Load() || stLive.UpdatedAt <= startMS {
		t.Fatalf("Fam-TS-Live UpdatedAt=%d should be >= liveDoneMS=%d and > startMS=%d", stLive.UpdatedAt, liveDoneMS.Load(), startMS)
	}
	if stNoLogin.UpdatedAt < noLoginDoneMS.Load() {
		t.Fatalf("Fam-TS-NoLogin UpdatedAt=%d should be >= noLoginDoneMS=%d", stNoLogin.UpdatedAt, noLoginDoneMS.Load())
	}
	if stErr.UpdatedAt < errDoneMS.Load() {
		t.Fatalf("Fam-TS-Err UpdatedAt=%d should be >= errDoneMS=%d", stErr.UpdatedAt, errDoneMS.Load())
	}
	maxDone := max(liveDoneMS.Load(), max(noLoginDoneMS.Load(), errDoneMS.Load()))
	if res.CompletedAt < maxDone {
		t.Fatalf("CompletedAt=%d should be >= latest family completion=%d", res.CompletedAt, maxDone)
	}
}
