package family

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

func hasTempFilesFor(t *testing.T, dir, base string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	prefix := "." + base + "."
	var found []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			found = append(found, entry.Name())
		}
	}
	return found
}

func TestPersistenceAtomicWriteFailureCleanup(t *testing.T) {
	t.Run("NewManaged admin.key sync failure leaves no corrupt file or temp", func(t *testing.T) {
		dir := t.TempDir()
		origSync := steady.Sync
		syncErr := errors.New("injected admin.key sync failure")
		steady.Sync = func(f *os.File) error {
			if strings.HasPrefix(filepath.Base(f.Name()), ".admin.key.") {
				return syncErr
			}
			return origSync(f)
		}
		defer func() { steady.Sync = origSync }()

		if _, err := NewManaged(dir); !errors.Is(err, syncErr) {
			t.Fatalf("expected injected sync error, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "admin.key")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("admin.key must not exist after sync failure, stat err=%v", err)
		}
		if temps := hasTempFilesFor(t, dir, "admin.key"); len(temps) != 0 {
			t.Fatalf("leftover admin.key temp files after failure: %v", temps)
		}

		// Recovery after disk error resolves must succeed cleanly instead of returning ErrDenied.
		steady.Sync = origSync
		manager, err := NewManaged(dir)
		if err != nil {
			t.Fatalf("NewManaged recovery failed: %v", err)
		}
		if !validHex(manager.key, 64) {
			t.Fatalf("recovered admin.key is invalid: %q", manager.key)
		}
	})

	t.Run("NewManaged concurrent cold start yields single identical admin.key", func(t *testing.T) {
		dir := t.TempDir()
		const workers = 12
		start := make(chan struct{})
		keys := make([]string, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				m, err := NewManaged(dir)
				if err != nil {
					errs[idx] = err
					return
				}
				keys[idx] = m.key
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("worker %d failed: %v", i, err)
			}
			if !validHex(keys[i], 64) {
				t.Fatalf("worker %d got invalid key %q", i, keys[i])
			}
			if keys[i] != keys[0] {
				t.Fatalf("worker %d got mismatched key %q != %q", i, keys[i], keys[0])
			}
		}
	})

	t.Run("NewManaged reads admin.key under admin.key.lock", func(t *testing.T) {
		dir := t.TempDir()
		initial, err := NewManaged(dir)
		if err != nil {
			t.Fatalf("initial NewManaged failed: %v", err)
		}

		path := filepath.Join(dir, "admin.key")
		unlock, held := filelock.Lock(path+".lock", filelock.Wait)
		if !held {
			t.Fatalf("failed to acquire admin.key.lock in test")
		}
		unlocked := false
		defer func() {
			if !unlocked {
				unlock()
			}
		}()

		type result struct {
			key string
			err error
		}
		done := make(chan result, 1)
		go func() {
			m, err := NewManaged(dir)
			if err != nil {
				done <- result{err: err}
				return
			}
			done <- result{key: m.key}
		}()

		time.Sleep(50 * time.Millisecond)
		updatedKey := randomKey()
		if updatedKey == initial.key {
			t.Fatalf("randomKey returned duplicate key")
		}
		if err := steady.WriteFile(path, []byte(updatedKey), 0600); err != nil {
			t.Fatalf("update admin.key under lock: %v", err)
		}
		unlock()
		unlocked = true

		res := <-done
		if res.err != nil {
			t.Fatalf("NewManaged failed: %v", res.err)
		}
		if res.key != updatedKey {
			t.Fatalf("NewManaged read stale admin.key without waiting for admin.key.lock: got %q, want %q (initial %q)", res.key, updatedKey, initial.key)
		}
	})

	t.Run("Initialize groups.json sync failure leaves no target or temp", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "init-dir")
		origSync := steady.Sync
		syncErr := errors.New("injected groups.json sync failure")
		steady.Sync = func(f *os.File) error {
			if strings.HasPrefix(filepath.Base(f.Name()), ".groups.json.") {
				return syncErr
			}
			return origSync(f)
		}
		defer func() { steady.Sync = origSync }()

		err := Initialize(dir, "https://family.example.invalid:3497", "Home", []string{"alice@example.invalid"})
		if !errors.Is(err, syncErr) {
			t.Fatalf("expected injected sync error, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "groups.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("groups.json must not exist after sync failure, stat err=%v", err)
		}
		if temps := hasTempFilesFor(t, dir, "groups.json"); len(temps) != 0 {
			t.Fatalf("leftover groups.json temp files after failure: %v", temps)
		}
	})
}

func setupContractServer(t *testing.T) (*Managed, *agentTestEnv, string, Permit) {
	t.Helper()
	env := newAgentTestEnv(t)
	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "ContractFam",
		"capacities": map[string]float64{"Gemini": 20},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d %s", rw.Code, rw.Body.String())
	}
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": "member@example.invalid", "salutation": "成员", "family": "ContractFam",
		"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d %s", rw.Code, rw.Body.String())
	}
	env.bindClock()

	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"deviceLabel": "主力机",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("issue invite failed: %d %s", rw.Code, rw.Body.String())
	}
	code := resp["data"].(map[string]any)["inviteCode"].(string)
	req := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	req.RemoteAddr = "203.0.113.10:12345"
	req.Header.Set("Authorization", "Bearer "+identityTag(code[:64], "member@example.invalid"))
	rec := httptest.NewRecorder()
	env.manager.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem failed: %d %s", rec.Code, rec.Body.String())
	}
	var out redemption
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	// Advance clock slightly past permit.From so uploads have clean Read >= From.
	env.clock.Store(env.now().Add(10 * time.Minute).UnixMilli())
	return env.manager, env, out.Upload, out.Permit
}

func makeValidSnapshot(now time.Time, permit Permit) Snapshot {
	used := 12.5
	reset := now.Add(4 * 24 * time.Hour).UnixMilli()
	at := now.UnixMilli()
	return Snapshot{
		Basis: Basis,
		At:    at,
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{permit.Code},
			Reset:  reset,
			Read:   at,
			Used:   &used,
			AtRead: 1.5,
			Last:   at,
			Amount: Amount{
				Input:        1.0,
				Output:       0.5,
				InputTokens:  1000,
				OutputTokens: 500,
				Incomplete:   true,
				Models: []ModelAmount{{
					Model: "gemini-2.5-pro",
					Amount: Amount{
						Input:        1.0,
						Output:       0.5,
						InputTokens:  1000,
						OutputTokens: 500,
						Incomplete:   true,
					},
				}},
			},
			Buckets: []UsageBucket{{
				At:           (at / 1000) - ((at / 1000) % BucketSeconds),
				Input:        1.0,
				Output:       0.5,
				InputTokens:  1000,
				OutputTokens: 500,
			}},
		}},
	}
}

func TestPolicyAndAccessErrorsReturn503(t *testing.T) {
	t.Run("missing policy.json uses default policy and succeeds", func(t *testing.T) {
		manager, env, token, permit := setupContractServer(t)

		// /v1/check with no policy.json -> 200
		checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		checkReq.RemoteAddr = "127.0.0.1:12345"
		checkReq.Header.Set("Authorization", "Bearer "+token)
		checkRW := httptest.NewRecorder()
		manager.ServeHTTP(checkRW, checkReq)
		if checkRW.Code != http.StatusOK {
			t.Fatalf("/v1/check without policy.json: got %d, want 200", checkRW.Code)
		}

		// /v1/usage with no policy.json -> 204
		raw, _ := json.Marshal(makeValidSnapshot(env.now(), permit))
		usageReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		usageReq.RemoteAddr = "127.0.0.1:12345"
		usageReq.Header.Set("Authorization", "Bearer "+token)
		usageRW := httptest.NewRecorder()
		manager.ServeHTTP(usageRW, usageReq)
		if usageRW.Code != http.StatusNoContent {
			t.Fatalf("/v1/usage without policy.json: got %d, want 204", usageRW.Code)
		}
	})

	t.Run("corrupted policy.json returns 503 on /v1/check and /v1/usage", func(t *testing.T) {
		manager, env, token, permit := setupContractServer(t)
		if err := os.WriteFile(filepath.Join(env.dir, "policy.json"), []byte("{corrupt json"), 0600); err != nil {
			t.Fatal(err)
		}

		checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		checkReq.RemoteAddr = "127.0.0.1:12345"
		checkReq.Header.Set("Authorization", "Bearer "+token)
		checkRW := httptest.NewRecorder()
		manager.ServeHTTP(checkRW, checkReq)
		if checkRW.Code != http.StatusServiceUnavailable {
			t.Fatalf("/v1/check with corrupt policy.json: got %d, want 503", checkRW.Code)
		}
		if got := checkRW.Header().Get("Retry-After"); got != "5" {
			t.Fatalf("/v1/check with corrupt policy.json Retry-After = %q, want %q", got, "5")
		}

		raw, _ := json.Marshal(makeValidSnapshot(env.now(), permit))
		usageReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		usageReq.RemoteAddr = "127.0.0.1:12345"
		usageReq.Header.Set("Authorization", "Bearer "+token)
		usageRW := httptest.NewRecorder()
		manager.ServeHTTP(usageRW, usageReq)
		if usageRW.Code != http.StatusServiceUnavailable {
			t.Fatalf("/v1/usage with corrupt policy.json: got %d, want 503", usageRW.Code)
		}
		if got := usageRW.Header().Get("Retry-After"); got != "5" {
			t.Fatalf("/v1/usage with corrupt policy.json Retry-After = %q, want %q", got, "5")
		}
	})

	t.Run("unwritable access.json returns 503 on /v1/check and /v1/usage", func(t *testing.T) {
		manager, env, token, permit := setupContractServer(t)
		origSync := steady.Sync
		steady.Sync = func(f *os.File) error {
			if strings.HasPrefix(filepath.Base(f.Name()), ".access.json.") {
				return errors.New("injected access.json write failure")
			}
			return origSync(f)
		}
		defer func() { steady.Sync = origSync }()

		// Legacy version header triggers integrity state change -> storeAccess -> 503.
		checkReq := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		checkReq.RemoteAddr = "203.0.113.11:12345"
		checkReq.Header.Set("Authorization", "Bearer "+token)
		checkReq.Header.Set(hdrClientVersion, "0.4.5")
		checkRW := httptest.NewRecorder()
		manager.ServeHTTP(checkRW, checkReq)
		if checkRW.Code != http.StatusServiceUnavailable {
			t.Fatalf("/v1/check with unwritable access.json: got %d, want 503", checkRW.Code)
		}

		raw, _ := json.Marshal(makeValidSnapshot(env.now(), permit))
		usageReq := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(raw))
		usageReq.RemoteAddr = "203.0.113.11:12345"
		usageReq.Header.Set("Authorization", "Bearer "+token)
		usageReq.Header.Set(hdrClientVersion, "0.4.5")
		usageRW := httptest.NewRecorder()
		manager.ServeHTTP(usageRW, usageReq)
		if usageRW.Code != http.StatusServiceUnavailable {
			t.Fatalf("/v1/usage with unwritable access.json: got %d, want 503", usageRW.Code)
		}
	})
}

func TestProtocolContracts(t *testing.T) {
	t.Run("/v1/redeem duplicate, expired, and non-empty body", func(t *testing.T) {
		env := newAgentTestEnv(t)
		rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{"name": "RedeemFam"}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("create family failed: %d", rw.Code)
		}
		rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
			"email": "redeem@example.invalid", "family": "RedeemFam",
			"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900},
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("create customer failed: %d", rw.Code)
		}
		env.bindClock()

		// Issue invite #1 and test non-empty body -> 401, valid redeem -> 200, duplicate redeem -> 401.
		rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{"customerId": "1"}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue invite 1 failed: %d", rw.Code)
		}
		code1 := resp["data"].(map[string]any)["inviteCode"].(string)
		proof1 := identityTag(code1[:64], "redeem@example.invalid")

		nonEmptyReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", strings.NewReader(`{"extra":1}`))
		nonEmptyReq.RemoteAddr = "203.0.113.20:12345"
		nonEmptyReq.Header.Set("Authorization", "Bearer "+proof1)
		nonEmptyRW := httptest.NewRecorder()
		env.manager.ServeHTTP(nonEmptyRW, nonEmptyReq)
		if nonEmptyRW.Code != http.StatusUnauthorized {
			t.Fatalf("/v1/redeem with non-empty body: got %d, want 401", nonEmptyRW.Code)
		}

		validReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		validReq.RemoteAddr = "203.0.113.21:12345"
		validReq.Header.Set("Authorization", "Bearer "+proof1)
		validRW := httptest.NewRecorder()
		env.manager.ServeHTTP(validRW, validReq)
		if validRW.Code != http.StatusOK {
			t.Fatalf("/v1/redeem valid: got %d, want 200", validRW.Code)
		}

		dupReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		dupReq.RemoteAddr = "203.0.113.22:12345"
		dupReq.Header.Set("Authorization", "Bearer "+proof1)
		dupRW := httptest.NewRecorder()
		env.manager.ServeHTTP(dupRW, dupReq)
		if dupRW.Code != http.StatusUnauthorized {
			t.Fatalf("/v1/redeem duplicate: got %d, want 401", dupRW.Code)
		}

		// Issue invite #2 with 5m TTL, advance clock past expiry -> 401.
		rw, resp = env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
			"customerId": "1",
			"mode":       "add_device",
			"ttlMinutes": 5,
		}, nil, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("issue invite 2 failed: %d", rw.Code)
		}
		code2 := resp["data"].(map[string]any)["inviteCode"].(string)
		proof2 := identityTag(code2[:64], "redeem@example.invalid")
		env.clock.Store(env.now().Add(6 * time.Minute).UnixMilli())

		expReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
		expReq.RemoteAddr = "203.0.113.23:12345"
		expReq.Header.Set("Authorization", "Bearer "+proof2)
		expRW := httptest.NewRecorder()
		env.manager.ServeHTTP(expRW, expReq)
		if expRW.Code != http.StatusUnauthorized {
			t.Fatalf("/v1/redeem expired: got %d, want 401", expRW.Code)
		}
	})

	t.Run("/v1/policy content-type and 4096B body cap", func(t *testing.T) {
		manager, env, token, _ := setupContractServer(t)
		seedRaceReleases(t, manager, env.dir, "0.4.5")

		// Valid /v1/policy request
		validBody := `{"client":"agy","version":"0.4.5","state":"sent"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/policy", strings.NewReader(validBody))
		req.RemoteAddr = "203.0.113.30:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rw := httptest.NewRecorder()
		manager.ServeHTTP(rw, req)
		if rw.Code != http.StatusOK {
			t.Fatalf("/v1/policy valid: got %d, want 200", rw.Code)
		}

		// Parameterized application/json Content-Type accepted
		charsetReq := httptest.NewRequest(http.MethodPost, "/v1/policy", strings.NewReader(validBody))
		charsetReq.RemoteAddr = "203.0.113.31:12345"
		charsetReq.Header.Set("Authorization", "Bearer "+token)
		charsetReq.Header.Set("Content-Type", "application/json; charset=utf-8")
		charsetRW := httptest.NewRecorder()
		manager.ServeHTTP(charsetRW, charsetReq)
		if charsetRW.Code != http.StatusOK {
			t.Fatalf("/v1/policy with charset=utf-8: got %d, want 200", charsetRW.Code)
		}

		// Non-JSON Content-Type rejected
		badTypeReq := httptest.NewRequest(http.MethodPost, "/v1/policy", strings.NewReader(validBody))
		badTypeReq.RemoteAddr = "203.0.113.33:12345"
		badTypeReq.Header.Set("Authorization", "Bearer "+token)
		badTypeReq.Header.Set("Content-Type", "text/plain")
		badTypeRW := httptest.NewRecorder()
		manager.ServeHTTP(badTypeRW, badTypeReq)
		if badTypeRW.Code != http.StatusBadRequest {
			t.Fatalf("/v1/policy with text/plain: got %d, want 400", badTypeRW.Code)
		}

		// Body > 4096 bytes rejected
		oversized := `{"client":"agy","version":"0.4.5","state":"sent","manifestIssues":["` + strings.Repeat("a", 4100) + `"]}`
		bigReq := httptest.NewRequest(http.MethodPost, "/v1/policy", strings.NewReader(oversized))
		bigReq.RemoteAddr = "203.0.113.32:12345"
		bigReq.Header.Set("Authorization", "Bearer "+token)
		bigReq.Header.Set("Content-Type", "application/json")
		bigRW := httptest.NewRecorder()
		manager.ServeHTTP(bigRW, bigReq)
		if bigRW.Code != http.StatusBadRequest {
			t.Fatalf("/v1/policy >4096B body: got %d, want 400", bigRW.Code)
		}
	})

	t.Run("/v1/check non-empty body rejected", func(t *testing.T) {
		manager, _, token, _ := setupContractServer(t)

		req := httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader("{}"))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		rw := httptest.NewRecorder()
		manager.ServeHTTP(rw, req)
		if rw.Code != http.StatusForbidden {
			t.Fatalf("/v1/check with non-empty body: got %d, want 403", rw.Code)
		}
	})

	t.Run("/v1/usage malicious boundary inputs rejected", func(t *testing.T) {
		manager, env, token, permit := setupContractServer(t)
		now := env.now()

		postUsageStatus := func(name string, payload []byte, want int) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(payload))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header.Set("Authorization", "Bearer "+token)
			rw := httptest.NewRecorder()
			manager.ServeHTTP(rw, req)
			if rw.Code != want {
				t.Fatalf("/v1/usage %s: got %d, want %d", name, rw.Code, want)
			}
		}
		postUsage := func(name string, payload []byte) {
			t.Helper()
			postUsageStatus(name, payload, http.StatusBadRequest)
		}

		// 1. >256KiB request body
		postUsageStatus(">256KiB body", bytes.Repeat([]byte(" "), (256<<10)+1), http.StatusRequestEntityTooLarge)

		// 2. Nested models inside ModelAmount
		nested := makeValidSnapshot(now, permit)
		nested.Windows[0].Models[0].Models = []ModelAmount{{
			Model: "nested-child",
			Amount: Amount{
				Input:      0.1,
				Incomplete: true,
			},
		}}
		if nested.valid() {
			t.Fatalf("Snapshot.valid() accepted nested models")
		}
		rawNested, _ := json.Marshal(nested)
		postUsage("nested models", rawNested)

		// 3. int64 token sum overflow in Amount (MaxInt64 + 1 wraps to MinInt64 <= 1e14)
		tokOverflow := makeValidSnapshot(now, permit)
		tokOverflow.Windows[0].InputTokens = math.MaxInt64
		tokOverflow.Windows[0].OutputTokens = 1
		tokOverflow.Windows[0].CacheTokens = 0
		if tokOverflow.valid() {
			t.Fatalf("Snapshot.valid() accepted int64 Amount token overflow")
		}
		rawTokOverflow, _ := json.Marshal(tokOverflow)
		postUsage("int64 Amount token overflow", rawTokOverflow)

		// 4. int64 token sum overflow in UsageBucket
		bucketTokOverflow := makeValidSnapshot(now, permit)
		bucketTokOverflow.Windows[0].Buckets[0].InputTokens = math.MaxInt64
		bucketTokOverflow.Windows[0].Buckets[0].OutputTokens = 1
		if bucketTokOverflow.valid() {
			t.Fatalf("Snapshot.valid() accepted int64 UsageBucket token overflow")
		}
		rawBucketTokOverflow, _ := json.Marshal(bucketTokOverflow)
		postUsage("int64 UsageBucket token overflow", rawBucketTokOverflow)

		// 5. Bucket timestamp * 1000 multiplication overflow
		bucketAtOverflow := makeValidSnapshot(now, permit)
		bucketAtOverflow.Windows[0].Buckets[0].At = math.MaxInt64/1000 + 1
		if bucketAtOverflow.valid() {
			t.Fatalf("Snapshot.valid() accepted bucket timestamp multiplication overflow")
		}
		rawBucketAtOverflow, _ := json.Marshal(bucketAtOverflow)
		postUsage("bucket timestamp * 1000 overflow", rawBucketAtOverflow)

		// 6. Invalid UTF-8 model name (both direct struct validation and raw HTTP JSON)
		badUTF8 := makeValidSnapshot(now, permit)
		badUTF8.Windows[0].Models[0].Model = "bad-\xff\xfe-model"
		if badUTF8.valid() {
			t.Fatalf("Snapshot.valid() accepted invalid UTF-8 model name")
		}
		validRaw, _ := json.Marshal(makeValidSnapshot(now, permit))
		rawBadUTF8 := bytes.Replace(validRaw, []byte("gemini-2.5-pro"), []byte("bad-\xff\xfe-model"), 1)
		postUsage("invalid UTF-8 model name", rawBadUTF8)
	})
}

func TestLegacyAndMultiDeviceMixedLedgerRegression(t *testing.T) {
	env := newAgentTestEnv(t)
	now := env.now()
	reset := now.Add(4 * 24 * time.Hour)

	rw, _ := env.do(http.MethodPost, "/v1/agent/families", map[string]any{
		"name":       "MixedFam",
		"capacities": map[string]float64{"Gemini": 20},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create family failed: %d", rw.Code)
	}
	const email = "mixed@example.invalid"
	rw, _ = env.do(http.MethodPost, "/v1/agent/customers", map[string]any{
		"email": email, "salutation": "混跑用户", "family": "MixedFam",
		"order": map[string]any{"start": "2026-12-01", "end": "2027-01-21", "fen": 19900, "product": "Ultra"},
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("create customer failed: %d", rw.Code)
	}
	env.bindClock()

	// Seed a legacy single-device flat authorization in access.json (no Devices slice -> defaultDeviceID).
	memberID := ""
	for id, g := range env.manager.service.people {
		if g.writer == email {
			memberID = id
			break
		}
	}
	if memberID == "" {
		t.Fatal("member ID not found")
	}
	legacyToken := randomKey()
	legacySalt := randomKey()
	legacyCode := identityTag(legacySalt, email)[:16]
	legacyPermit := Permit{
		Salt:  legacySalt,
		Code:  legacyCode,
		From:  now.UnixMilli(),
		Until: now.Add(30 * 24 * time.Hour).UnixMilli(),
	}
	seedRaceReleases(t, env.manager, env.dir, "0.4.4")
	records, unlock, err := env.manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	records[memberID] = authorization{
		Upload:  digest(legacyToken),
		Permit:  legacyPermit,
		Client:  "agy",
		Version: "0.4.4",
		State:   "sent",
	}
	if err := env.manager.service.storeAccess(records); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()

	// Add a new multi-device client via add_device invite while preserving the legacy slot.
	rw, resp := env.do(http.MethodPost, "/v1/agent/invites", map[string]any{
		"customerId":  "1",
		"mode":        "add_device",
		"deviceLabel": "新设备",
	}, nil, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("add_device failed: %d %s", rw.Code, rw.Body.String())
	}
	newCode := resp["data"].(map[string]any)["inviteCode"].(string)
	redeemReq := httptest.NewRequest(http.MethodPost, "/v1/redeem", nil)
	redeemReq.RemoteAddr = "203.0.113.60:12345"
	redeemReq.Header.Set("Authorization", "Bearer "+identityTag(newCode[:64], email))
	redeemRW := httptest.NewRecorder()
	env.manager.ServeHTTP(redeemRW, redeemReq)
	if redeemRW.Code != http.StatusOK {
		t.Fatalf("redeem new device failed: %d", redeemRW.Code)
	}
	var newDev redemption
	if err := json.Unmarshal(redeemRW.Body.Bytes(), &newDev); err != nil {
		t.Fatal(err)
	}

	// Advance clock 10 minutes past permit.From.
	t1 := now.Add(10 * time.Minute)
	env.clock.Store(t1.UnixMilli())

	// Legacy client uploads flat usage without buckets or models.
	used1 := 10.0
	legacySnap := Snapshot{
		Basis: Basis,
		At:    t1.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{legacyPermit.Code},
			Reset:  reset.UnixMilli(),
			Read:   t1.UnixMilli(),
			Used:   &used1,
			AtRead: 3.0,
			Last:   t1.UnixMilli(),
			Amount: Amount{
				Input:        2.0,
				Output:       1.0,
				InputTokens:  2000,
				OutputTokens: 1000,
				Incomplete:   true,
			},
		}},
	}
	rawLegacy, _ := json.Marshal(legacySnap)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawLegacy))
	req1.RemoteAddr = "203.0.113.61:12345"
	req1.Header.Set("Authorization", "Bearer "+legacyToken)
	req1.Header.Set(hdrClientVersion, "0.4.4")
	rw1 := httptest.NewRecorder()
	env.manager.ServeHTTP(rw1, req1)
	if rw1.Code != http.StatusNoContent {
		t.Fatalf("legacy upload failed: %d %s", rw1.Code, rw1.Body.String())
	}

	// New multi-device client uploads usage with buckets and models.
	t2 := t1.Add(5 * time.Minute)
	env.clock.Store(t2.UnixMilli())
	used2 := 15.0
	bucketAt := (t2.Unix() / BucketSeconds) * BucketSeconds
	newSnap := Snapshot{
		Basis: Basis,
		At:    t2.UnixMilli(),
		Windows: []Window{{
			Pool:   "Gemini",
			Codes:  []string{newDev.Permit.Code},
			Reset:  reset.UnixMilli(),
			Read:   t2.UnixMilli(),
			Used:   &used2,
			AtRead: 4.5,
			Last:   t2.UnixMilli(),
			Amount: Amount{
				Input:        3.0,
				Output:       1.5,
				InputTokens:  3000,
				OutputTokens: 1500,
				Incomplete:   true,
				Models: []ModelAmount{{
					Model: "gemini-2.5-pro",
					Amount: Amount{
						Input:        3.0,
						Output:       1.5,
						InputTokens:  3000,
						OutputTokens: 1500,
						Incomplete:   true,
					},
				}},
			},
			Buckets: []UsageBucket{{
				At:           bucketAt,
				Input:        3.0,
				Output:       1.5,
				InputTokens:  3000,
				OutputTokens: 1500,
			}},
		}},
	}
	rawNew, _ := json.Marshal(newSnap)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/usage", bytes.NewReader(rawNew))
	req2.RemoteAddr = "127.0.0.1:12345"
	req2.Header.Set("Authorization", "Bearer "+newDev.Upload)
	rw2 := httptest.NewRecorder()
	env.manager.ServeHTTP(rw2, req2)
	if rw2.Code != http.StatusNoContent {
		t.Fatalf("new device upload failed: %d %s", rw2.Code, rw2.Body.String())
	}

	// Verify /v1/admin/reports merges both legacy + new device into a single member total (3.0 + 4.5 = 7.5 USD).
	repReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/admin/reports", nil)
	repReq.RemoteAddr = "127.0.0.1:12345"
	repReq.Header.Set("Authorization", "Bearer "+env.manager.key)
	repRW := httptest.NewRecorder()
	env.manager.ServeHTTP(repRW, repReq)
	if repRW.Code != http.StatusOK {
		t.Fatalf("/v1/admin/reports failed: %d", repRW.Code)
	}
	var reports AdminReports
	if err := json.Unmarshal(repRW.Body.Bytes(), &reports); err != nil {
		t.Fatal(err)
	}
	if len(reports.Reports) != 1 || len(reports.Reports[0].Pools) != 1 || len(reports.Reports[0].Pools[0].Members) != 1 {
		t.Fatalf("unexpected report structure: %+v", reports)
	}
	member := reports.Reports[0].Pools[0].Members[0]
	if math.Abs(member.USD()-7.5) > 1e-6 {
		t.Fatalf("merged member USD = %.6f, want 7.5 (legacy 3.0 + new 4.5)", member.USD())
	}
	if member.Amount.TotalTokens() != 7500 {
		t.Fatalf("merged member tokens = %d, want 7500", member.Amount.TotalTokens())
	}
	if member.DeviceCount != 2 {
		t.Fatalf("merged member deviceCount = %d, want 2", member.DeviceCount)
	}
}
