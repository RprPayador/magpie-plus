package family

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestMain(main *testing.M) { testenv.Main(main) }

func temporaryToken() string {
	var token [32]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func TestRevokeDuringUpload(t *testing.T) {
	dir := t.TempDir()
	config := []byte(`[{"name":"Home","members":[{"name":"Alice"}]}]`)
	writer := temporaryToken()
	testWriters(t, config, dir, map[string]string{personID("Home", "Alice"): writer})
	service, err := NewServer(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	manager := &Managed{service: service, dir: dir}
	reader, body := io.Pipe()
	defer body.Close()
	defer reader.Close()
	request := httptest.NewRequest(http.MethodPost, "/v1/usage", reader)
	request.Header.Set("Authorization", "Bearer "+writer)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer reader.Close()
		manager.ServeHTTP(response, request)
	}()
	now := time.Now()
	data, err := json.Marshal(weekly(now, now.Add(time.Hour), 30, 3))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := body.Write(data); err != nil {
		t.Fatal(err)
	}
	revoked := make(chan error, 1)
	go func() {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		revoked <- service.Revoke("Home", "Alice")
	}()
	select {
	case err := <-revoked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a slow upload blocked revocation")
	}
	body.Close()
	<-done
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("upload after revocation: %d", response.Code)
	}
	if _, err := os.Stat(service.path("Home")); !os.IsNotExist(err) {
		t.Fatalf("revoked upload touched the ledger: %v", err)
	}
}

func TestFamilyGrantsAndSnapshots(t *testing.T) {
	alice, bob, other, home, away := temporaryToken(), temporaryToken(), temporaryToken(), temporaryToken(), temporaryToken()
	config := []byte(`[{"name":"Home","viewers":["` + digest(home) + `"],"members":[{"name":"Alice"},{"name":"Bob"}]},
		{"name":"Away","viewers":["` + digest(away) + `"],"members":[{"name":"Alice"}]}]`)
	dir := t.TempDir()
	if _, err := NewServer(bytes.ReplaceAll(config, []byte(digest(away)), []byte(digest(home))), dir); err == nil {
		t.Fatal("one credential was accepted for two grants")
	}
	start := func() *httptest.Server {
		handler, err := NewServer(config, dir)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		return srv
	}
	testWriters(t, config, dir, map[string]string{personID("Home", "Alice"): alice, personID("Home", "Bob"): bob, personID("Away", "Alice"): other})
	srv := start()
	now := time.Now().Add(-time.Minute)
	reset := now.Add(time.Hour)
	snap := weekly(now, reset, 30, 3)
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, path, key string, body []byte, want int) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || len(raw) != 0 || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s status %d want %d, %d bytes", method, path, res.StatusCode, want, len(raw))
		}
	}
	check("GET", "/v1/report", "", nil, 401)
	check("GET", "/v1/report", temporaryToken(), nil, 401)
	check("POST", "/v1/usage", "", data, 401)
	check("GET", "/v1/report", alice, nil, 403)
	check("GET", "/v1/report?group=Away", home, nil, 403)
	check("GET", "/backup", alice, nil, 403)
	check("GET", "/v1/usage", alice, nil, 403)
	check("POST", "/v1/usage", home, data, 403)
	check("POST", "/v1/usage?member=Bob", alice, data, 403)
	check("POST", "/v1/usage?", alice, data, 403)
	check("POST", "/v1/usage", alice, bytes.Repeat([]byte(" "), 256<<10+1), http.StatusRequestEntityTooLarge)
	for _, extra := range []string{`"member":"Bob"`, `"group":"Away"`, `"prompt":"private"`, `"session":{}`, `"credential":"private"`} {
		check("POST", "/v1/usage", alice, append([]byte("{"+extra+","), data[1:]...), 400)
	}
	check("POST", "/v1/usage", alice, append(data, []byte("{}")...), 400)
	check("POST", "/v1/usage", alice, bytes.Replace(data, []byte(`"input":3`), []byte(`"input":-1`), 1), 400)
	check("POST", "/v1/usage", alice, bytes.Replace(data, []byte(Basis), []byte("codex-api-usd-v1"), 1), 400)
	check("POST", "/v1/usage", alice, bytes.Replace(data, []byte(Basis), nil, 1), 400)
	check("POST", "/v1/usage", alice, data, 204)
	check("POST", "/v1/usage", alice, data, 204)
	check("POST", "/v1/usage", bob, data, 204)
	check("POST", "/v1/usage", other, data, 204)
	newer := weekly(now.Add(time.Second), reset, 30, 9)
	if err := (Client{base: srv.URL, upload: alice}).Upload(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	check("POST", "/v1/usage", alice, data, 204)
	srv.Close()
	srv = start()
	for key, want := range map[string]float64{home: 12, away: 3} {
		report, err := (Client{base: srv.URL, view: key}).Report(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pool := report.Pools[0]
		got := pool.Total.Input
		if got != want || (key == home && (len(pool.Members) != 2 || pool.Members[1].Name != "Bob")) ||
			(key == away && (len(pool.Members) != 1 || report.Group != "Away")) {
			t.Fatalf("wrong group or replay after restart, got %g USD want %g", got, want)
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, strings.Repeat("?", 64)+".json"))
	if err != nil || len(files) != 2 {
		t.Fatalf("expected one file per group: %v", err)
	}
	for _, file := range files {
		saved, err := os.ReadFile(file)
		if err != nil || bytes.Contains(saved, []byte(alice)) || bytes.Contains(saved, []byte("private")) || bytes.Contains(saved, []byte("Bob")) {
			t.Fatal("unexpected stored data")
		}
	}
}

func testWriters(t *testing.T, config []byte, dir string, writers map[string]string) {
	t.Helper()
	service, err := NewServer(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]authorization{}
	for id, key := range writers {
		records[id] = authorization{Upload: digest(key), Permit: Permit{Salt: randomKey(), Code: "0123456789abcdef", From: time.Now().Add(-2 * Week).UnixMilli(), Until: time.Now().Add(Week).UnixMilli(), FullLedger: true}}
	}
	if err := service.storeAccess(records); err != nil {
		t.Fatal(err)
	}
}

func TestFamilyClientBoundaries(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	if client, err := Load(); err != nil || client.CanView() || client.CanUpload() {
		t.Fatal("default enabled")
	}
	token := temporaryToken()
	for _, address := range []string{"http://example.invalid", "https://example.invalid?key=fake", "https://user@example.invalid", "https://example.invalid/#foo", "https://example.invalid/db"} {
		if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), []byte(`{"server":"`+address+`","view":"`+token+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil {
			t.Fatal("accepted unsafe URL")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/report" || strings.Contains(req.RequestURI, token) {
			t.Error("followed redirect or sent secret in URL")
		}
		http.Redirect(rw, req, "/elsewhere", 307)
	}))
	defer srv.Close()
	if _, err := (Client{base: srv.URL, view: token}).Report(t.Context()); err == nil {
		t.Fatal("accepted redirect")
	}
}

func weekly(now, reset time.Time, used, amount float64) Snapshot {
	snap := NewSnapshot(now)
	snap.Windows = []Window{{Pool: "Gemini", Codes: []string{"0123456789abcdef"}, Read: snap.At, Reset: reset.UnixMilli(), Used: &used, AtRead: amount, Last: snap.At, Amount: Amount{Input: amount}}}
	return snap
}

func TestFamilyWindowScope(t *testing.T) {
	now := time.Now()
	snap := weekly(now, now.Add(time.Hour), 30, .54)
	window := snap.Windows[0]
	if !snap.valid() {
		t.Fatal("rejected active account window")
	}
	for _, change := range []func(*Window){
		func(entry *Window) { entry.Pool = "private" },
		func(entry *Window) { entry.Used = nil },
		func(entry *Window) { entry.Codes = []string{"private"} },
		func(entry *Window) { entry.Reset = now.Add(-time.Minute).UnixMilli() },
		func(entry *Window) { entry.Reset = now.Add(Week + time.Hour).UnixMilli() },
		func(entry *Window) { entry.AtRead = -1 },
		func(entry *Window) { entry.Overlap = true },
		func(entry *Window) { entry.Retained, entry.Incomplete = true, true },
		func(entry *Window) { entry.AtRead = 2 },
		func(entry *Window) { entry.Last = now.Add(-Week).UnixMilli() },
	} {
		modified := window
		change(&modified)
		snap.Windows = []Window{modified}
		if snap.valid() {
			t.Fatal("accepted mismatched estimate")
		}
	}
	snap.Windows = []Window{window, window}
	if snap.valid() {
		t.Fatal("accepted duplicate windows")
	}
	window.Codes = append(window.Codes, window.Codes[0])
	snap.Windows = []Window{window}
	if snap.valid() {
		t.Fatal("accepted duplicate accounts")
	}
}

func TestAmountAndSnapshotProtocolBoundaries(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)

	amountCases := []struct {
		name   string
		amount Amount
		want   bool
	}{
		{
			name: "valid single-level model with internal spaces",
			amount: Amount{
				Input:        1,
				InputTokens:  5e13,
				OutputTokens: 5e13,
				Models: []ModelAmount{
					{Model: "Claude 3.5 Sonnet", Amount: Amount{Input: 1, InputTokens: 5e13, OutputTokens: 5e13}},
				},
			},
			want: true,
		},
		{
			name: "reject nested models",
			amount: Amount{
				Input: 1,
				Models: []ModelAmount{
					{
						Model: "claude-3.5",
						Amount: Amount{
							Input: 1,
							Models: []ModelAmount{
								{Model: "nested-model", Amount: Amount{Input: 1}},
							},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "reject whitespace-only model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "   ", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject invalid UTF-8 model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "gpt-\xff\xfe", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject control char newline in model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "claude\n3.5", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject control char NUL in model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "claude\x003.5", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject control char tab in model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "claude\t3.5", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject overlong model name",
			amount: Amount{
				Models: []ModelAmount{
					{Model: strings.Repeat("a", 201), Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject case and whitespace duplicate model names",
			amount: Amount{
				Models: []ModelAmount{
					{Model: "Claude-3.5", Amount: Amount{Input: 1}},
					{Model: " claude-3.5 ", Amount: Amount{Input: 1}},
				},
			},
			want: false,
		},
		{
			name: "reject int64 overflow in Amount token sum",
			amount: Amount{
				InputTokens:  math.MaxInt64,
				OutputTokens: 1,
			},
			want: false,
		},
		{
			name: "reject int64 overflow across two half-max fields in Amount",
			amount: Amount{
				InputTokens:  math.MaxInt64/2 + 1,
				OutputTokens: math.MaxInt64/2 + 1,
			},
			want: false,
		},
		{
			name: "reject Amount token sum above maxTokens",
			amount: Amount{
				InputTokens:  1e14,
				OutputTokens: 1,
			},
			want: false,
		},
	}

	for _, tc := range amountCases {
		t.Run("Amount/"+tc.name, func(t *testing.T) {
			if got := tc.amount.valid(); got != tc.want {
				t.Fatalf("Amount.valid() = %v, want %v", got, tc.want)
			}
		})
	}

	bucketCases := []struct {
		name   string
		bucket UsageBucket
		want   bool
	}{
		{
			name: "valid bucket at maxTokens",
			bucket: UsageBucket{
				At:           now.Unix(),
				Input:        1,
				InputTokens:  5e13,
				OutputTokens: 5e13,
			},
			want: true,
		},
		{
			name: "reject int64 overflow in UsageBucket token sum",
			bucket: UsageBucket{
				At:           now.Unix(),
				InputTokens:  math.MaxInt64,
				OutputTokens: 1,
			},
			want: false,
		},
		{
			name: "reject UsageBucket.At multiplication overflow",
			bucket: UsageBucket{
				At:    math.MaxInt64/1000 + 1,
				Input: 1,
			},
			want: false,
		},
	}

	for _, tc := range bucketCases {
		t.Run("UsageBucket/"+tc.name, func(t *testing.T) {
			if got := tc.bucket.valid(); got != tc.want {
				t.Fatalf("UsageBucket.valid() = %v, want %v", got, tc.want)
			}
		})
	}

	snapCases := []struct {
		name   string
		mutate func(*Window)
		want   bool
	}{
		{
			name: "reject nested models in snapshot window",
			mutate: func(w *Window) {
				w.Models = []ModelAmount{
					{
						Model: "claude-3.5",
						Amount: Amount{
							Input: 0.54,
							Models: []ModelAmount{
								{Model: "nested", Amount: Amount{Input: 0.54}},
							},
						},
					},
				}
			},
			want: false,
		},
		{
			name: "reject bucket.At multiplication overflow in snapshot",
			mutate: func(w *Window) {
				w.Buckets = []UsageBucket{
					{At: math.MaxInt64/1000 + 1, Input: 0.1},
				}
			},
			want: false,
		},
		{
			name: "reject bucket token accumulation exceeding maxTokens",
			mutate: func(w *Window) {
				baseSec := now.Add(-2 * time.Hour).Unix()
				w.Buckets = []UsageBucket{
					{At: baseSec, Input: 0.1, InputTokens: 6e13},
					{At: baseSec + BucketSeconds, Input: 0.1, InputTokens: 6e13},
				}
			},
			want: false,
		},
		{
			name: "reject bucket token accumulation int64 overflow",
			mutate: func(w *Window) {
				baseSec := now.Add(-2 * time.Hour).Unix()
				w.Buckets = []UsageBucket{
					{At: baseSec, Input: 0.1, InputTokens: math.MaxInt64, OutputTokens: 1},
					{At: baseSec + BucketSeconds, Input: 0.1, InputTokens: 1e14},
				}
			},
			want: false,
		},
		{
			name: "reject duplicate normalized model names in snapshot window",
			mutate: func(w *Window) {
				w.Models = []ModelAmount{
					{Model: "Gemini-2.5", Amount: Amount{Input: 0.2}},
					{Model: " gemini-2.5 ", Amount: Amount{Input: 0.34}},
				}
			},
			want: false,
		},
		{
			name: "accept valid buckets within maxTokens",
			mutate: func(w *Window) {
				baseSec := now.Add(-2 * time.Hour).Unix()
				w.Buckets = []UsageBucket{
					{At: baseSec, Input: 0.2, InputTokens: 5e13},
					{At: baseSec + BucketSeconds, Input: 0.3, InputTokens: 5e13},
				}
			},
			want: true,
		},
	}

	for _, tc := range snapCases {
		t.Run("Snapshot/"+tc.name, func(t *testing.T) {
			snap := weekly(now, reset, 30, 0.54)
			tc.mutate(&snap.Windows[0])
			if got := snap.valid(); got != tc.want {
				t.Fatalf("Snapshot.valid() = %v, want %v", got, tc.want)
			}
		})
	}
}
