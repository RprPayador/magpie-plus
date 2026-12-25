package family

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedRaceReleases(t *testing.T, manager *Managed, dir string, versions ...string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))
	updateDir := filepath.Join(dir, "updates", "agy")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, version := range versions {
		payload := []byte("fake-signed-update-binary-payload-" + version)
		sum := sha256.Sum256(payload)
		shaHex := hex.EncodeToString(sum[:])
		sig := ed25519.Sign(priv, releaseSignMessage("agy", version, int64(len(payload)), shaHex))
		binPath := filepath.Join(updateDir, updateBinaryFile(version, defaultUpdatePlatform))
		if err := os.WriteFile(binPath, payload, 0600); err != nil {
			t.Fatal(err)
		}
		desc := updateRelease{
			Client:    "agy",
			Version:   version,
			Size:      int64(len(payload)),
			SHA256:    shaHex,
			Signature: hex.EncodeToString(sig),
		}
		raw, err := json.Marshal(desc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(updateDir, version+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConcurrentRedeemSingleUse(t *testing.T) {
	env := newAgentTestEnv(t)
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "RaceRedeem"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "race-redeem@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "family": "RaceRedeem",
		"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{"customerId": "1"}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue invite failed: %d", rw.Code)
	}
	code := resp["data"].(map[string]any)["inviteCode"].(string)
	proof := identityTag(code[:64], email)

	const workers = 16
	start := make(chan struct{})
	var succeeded atomic.Int32
	var unauthorized atomic.Int32
	var unexpected atomic.Int32
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
			req.RemoteAddr = fmt.Sprintf("198.51.100.%d:12345", idx+1)
			req.Header.Set("Authorization", "Bearer "+proof)
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusOK:
				succeeded.Add(1)
			case http.StatusUnauthorized:
				unauthorized.Add(1)
			default:
				unexpected.Add(1)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if succeeded.Load() != 1 {
		t.Fatalf("invite redeemed %d times concurrently, want exactly 1 (401=%d, other=%d)",
			succeeded.Load(), unauthorized.Load(), unexpected.Load())
	}
	if unexpected.Load() != 0 {
		t.Fatalf("unexpected status codes during concurrent redeem: %d", unexpected.Load())
	}
}

func TestManagedConcurrentMultiEndpointRace(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()
	reset := now.Add(4 * 24 * time.Hour)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "RaceFam",
		"capacities": map[string]float64{"Gemini": 50},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const primaryEmail = "multi@example.invalid"
	const inviteEmail = "invitee@example.invalid"
	for _, email := range []string{primaryEmail, inviteEmail} {
		rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
			"email": email, "family": "RaceFam",
			"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("create customer %s failed: %d %s", email, rw.Code, rw.Body.String())
		}
	}
	env.bindClock()
	seedRaceReleases(t, env.manager, env.dir, "0.4.5", "0.5.0")

	issueAndRedeem := func(customerID, email, label string) redemption {
		t.Helper()
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId":  customerID,
			"mode":        "add_device",
			"deviceLabel": label,
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue invite %s failed: %d %s", label, rw.Code, rw.Body.String())
		}
		code := resp["data"].(map[string]any)["inviteCode"].(string)
		req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		req.RemoteAddr = "198.51.100.100:12345"
		req.Header.Set("Authorization", "Bearer "+identityTag(code[:64], email))
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("redeem %s failed: %d", label, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	devA := issueAndRedeem("1", primaryEmail, "台式机")
	devB := issueAndRedeem("1", primaryEmail, "笔记本")
	// Advance clock past permit.From and leave headroom for per-step timestamps.
	baseTime := now.Add(10 * time.Minute)
	env.clock.Store(baseTime.Add(time.Minute).UnixMilli())

	// Seed legacy client version on devA so /v1/update has an offer to serve.
	helloBody := `{"client":"agy","version":"0.4.5","state":"sent"}`
	for idx, tok := range []string{devA.Upload, devB.Upload} {
		req := httptest.NewRequest(http.MethodPost, "/v1/policy", bytes.NewBufferString(helloBody))
		req.RemoteAddr = fmt.Sprintf("198.51.100.%d:12345", 110+idx)
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("initial /v1/policy failed: %d", rec.Code)
		}
	}

	const steps = 12
	var wg sync.WaitGroup
	errCh := make(chan string, 128)
	recordErr := func(format string, args ...any) {
		select {
		case errCh <- fmt.Sprintf(format, args...):
		default:
		}
	}

	// Goroutine 1 & 2: Two devices of the same member uploading monotonically increasing usage.
	for devIdx, dev := range []redemption{devA, devB} {
		wg.Add(1)
		go func(idx int, d redemption) {
			defer wg.Done()
			for step := 1; step <= steps; step++ {
				usd := float64(step) * float64(idx+1)
				toks := int64(step) * int64(idx+1) * 1000
				at := baseTime.Add(time.Duration(step) * time.Second).UnixMilli()
				used := float64(step * 2)
				bucketAt := (baseTime.Unix() / BucketSeconds) * BucketSeconds
				snap := Snapshot{
					Basis: Basis,
					At:    at,
					Windows: []Window{{
						Pool:   "Gemini",
						Codes:  []string{d.Permit.Code},
						Reset:  reset.UnixMilli(),
						Read:   at,
						Used:   &used,
						AtRead: usd,
						Last:   at,
						Amount: Amount{
							Input:       usd,
							InputTokens: toks,
							Incomplete:  true,
						},
						Buckets: []UsageBucket{{
							At:          bucketAt,
							Input:       usd,
							InputTokens: toks,
						}},
					}},
				}
				raw, _ := json.Marshal(snap)
				req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
				req.RemoteAddr = fmt.Sprintf("198.51.100.%d:12345", 10+idx)
				req.Header.Set("Authorization", "Bearer "+d.Upload)
				req.Header.Set(hdrClientVersion, "0.4.5")
				rec := httptest.NewRecorder()
				env.manager.ServeHTTP(rec, req)
				if rec.Code != http.StatusNoContent {
					recordErr("dev %d step %d /v1/usage: got %d", idx, step, rec.Code)
					return
				}
			}
		}(devIdx, dev)
	}

	// Goroutine 3: Concurrent /v1/check polling.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range steps {
			req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
			req.RemoteAddr = "198.51.100.30:12345"
			req.Header.Set("Authorization", "Bearer "+devA.Upload)
			req.Header.Set(hdrClientVersion, "0.4.5")
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				recordErr("/v1/check iter %d: got %d", i, rec.Code)
				return
			}
		}
	}()

	// Goroutine 4: Concurrent /v1/policy heartbeats.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range steps {
			req := httptest.NewRequest(http.MethodPost, "/v1/policy", bytes.NewBufferString(helloBody))
			req.RemoteAddr = "198.51.100.31:12345"
			req.Header.Set("Authorization", "Bearer "+devB.Upload)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				recordErr("/v1/policy iter %d: got %d", i, rec.Code)
				return
			}
		}
	}()

	// Goroutine 5: Concurrent /v1/update downloads.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range steps {
			req := httptest.NewRequest(http.MethodGet, "/v1/update", nil)
			req.RemoteAddr = "198.51.100.32:12345"
			req.Header.Set("Authorization", "Bearer "+devA.Upload)
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				recordErr("/v1/update iter %d: got %d", i, rec.Code)
				return
			}
		}
	}()

	// Goroutine 6: Concurrent /v1/admin list calls.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range steps {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", bytes.NewBufferString(`{"action":"list"}`))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header.Set("Authorization", "Bearer "+env.manager.key)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				recordErr("/v1/admin iter %d: got %d", i, rec.Code)
				return
			}
		}
	}()

	// Goroutine 7: Concurrent /v1/admin/reports polling asserting monotonic non-rollback.
	wg.Add(1)
	go func() {
		defer wg.Done()
		var prevUSD float64
		var prevTokens int64
		for i := range steps {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header.Set("Authorization", "Bearer "+env.manager.key)
			rec := httptest.NewRecorder()
			env.manager.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				recordErr("/v1/admin/reports iter %d: got %d", i, rec.Code)
				return
			}
			var out AdminReports
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				recordErr("/v1/admin/reports decode iter %d: %v", i, err)
				return
			}
			for _, rep := range out.Reports {
				for _, pool := range rep.Pools {
					for _, m := range pool.Members {
						if m.Name == primaryEmail {
							if m.USD()+1e-6 < prevUSD {
								recordErr("member USD rolled back: %.6f < %.6f", m.USD(), prevUSD)
								return
							}
							if m.Amount.TotalTokens() < prevTokens {
								recordErr("member tokens rolled back: %d < %d", m.Amount.TotalTokens(), prevTokens)
								return
							}
							prevUSD = m.USD()
							prevTokens = m.Amount.TotalTokens()
						}
					}
				}
			}
		}
	}()

	// Goroutine 8: Concurrent /v1/agent/invites + /v1/redeem on second customer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 4 {
			body, _ := json.Marshal(map[string]any{
				"customerId":  "2",
				"mode":        "replace",
				"deviceLabel": fmt.Sprintf("并发设备-%d", i),
			})
			invReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/agent/invites", bytes.NewReader(body))
			invReq.RemoteAddr = "127.0.0.1:12345"
			invReq.Header.Set("Authorization", "Bearer "+env.manager.key)
			invReq.Header.Set("Content-Type", "application/json")
			invRW := httptest.NewRecorder()
			env.manager.ServeHTTP(invRW, invReq)
			if invRW.Code != http.StatusOK {
				recordErr("/v1/agent/invites iter %d: got %d %s", i, invRW.Code, invRW.Body.String())
				return
			}
			var parsed map[string]any
			if err := json.Unmarshal(invRW.Body.Bytes(), &parsed); err != nil {
				recordErr("/v1/agent/invites decode iter %d: %v", i, err)
				return
			}
			code := parsed["data"].(map[string]any)["inviteCode"].(string)
			redReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
			redReq.RemoteAddr = fmt.Sprintf("198.51.100.%d:12345", 50+i)
			redReq.Header.Set("Authorization", "Bearer "+identityTag(code[:64], inviteEmail))
			redRW := httptest.NewRecorder()
			env.manager.ServeHTTP(redRW, redReq)
			if redRW.Code != http.StatusOK {
				recordErr("/v1/redeem iter %d: got %d", i, redRW.Code)
				return
			}
		}
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("concurrent multi-endpoint stress test deadlocked or timed out")
	}

	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}

	// Final ledger verification: devA reached steps*1=12 USD, devB reached steps*2=24 USD -> total 36 USD & 36000 tokens.
	finalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
	finalReq.RemoteAddr = "127.0.0.1:12345"
	finalReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	finalRW := httptest.NewRecorder()
	env.manager.ServeHTTP(finalRW, finalReq)
	if finalRW.Code != http.StatusOK {
		t.Fatalf("final /v1/admin/reports failed: %d", finalRW.Code)
	}
	var finalReports AdminReports
	if err := json.Unmarshal(finalRW.Body.Bytes(), &finalReports); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rep := range finalReports.Reports {
		for _, pool := range rep.Pools {
			for _, m := range pool.Members {
				if m.Name == primaryEmail {
					found = true
					wantUSD := float64(steps * 3)
					wantTokens := int64(steps * 3 * 1000)
					if math.Abs(m.USD()-wantUSD) > 1e-6 {
						t.Fatalf("final merged USD = %.6f, want %.6f", m.USD(), wantUSD)
					}
					if m.Amount.TotalTokens() != wantTokens {
						t.Fatalf("final merged tokens = %d, want %d", m.Amount.TotalTokens(), wantTokens)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("primary member not found in final /v1/admin/reports")
	}
}
