package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	familyupdate "github.com/RprPayador/magpie-plus/community-plugins/family-update"
)

const account = "a@example.invalid"

func testPermit(now time.Time) permit {
	salt := digest(strings.Repeat("a", 64))
	return permit{Salt: salt, Code: proof(salt, account)[:16], From: now.Add(-time.Hour).UnixMilli(), Until: now.Add(time.Hour).UnixMilli()}
}

func TestInviteAndBinding(test *testing.T) {
	grant := testPermit(time.Now())
	secret := strings.Repeat("a", 64)
	invite := secret + grant.Code
	upload := strings.Repeat("b", 64)
	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(request.Body)
		if request.Method != "POST" || len(body) > 0 || request.URL.RawQuery != "" {
			test.Error("unexpected data")
		}
		token := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
		switch request.URL.Path {
		case "/v1/redeem":
			if token != proof(secret, account) {
				test.Error("unexpected proof")
			}
			json.NewEncoder(writer).Encode(redemption{Permit: grant, Upload: upload})
		case "/v1/check":
			if token != upload {
				test.Error("unexpected upload authorization")
			}
			changed := grant
			changed.Until++
			json.NewEncoder(writer).Encode(changed)
		default:
			test.Error("unexpected route")
		}
	}))
	defer remote.Close()
	member, code, err := parseInvite(remote.URL+"#"+invite, scope{CLI: true})
	if err != nil {
		test.Fatal(err)
	}
	if member.redeem(test.Context(), code, "b@example.invalid") != identityMissing || hits.Load() != 0 {
		test.Fatal("wrong account reached the service")
	}
	if err := member.redeem(test.Context(), code, account); err != nil {
		test.Fatal(err)
	}
	if member.check(test.Context()) != denied {
		test.Fatal("permit changed without a fresh invitation")
	}
	if grant.matches(account, grant.Until) || grant.matches("", grant.From) || grant.matches(account, grant.From-1) {
		test.Fatal("invalid grant accepted")
	}
	for _, server := range []string{"http://example.invalid", "https://one.invalid@two.invalid", "https://example.invalid/path", "https://example.invalid?mail=x", "https://example.invalid:70000", "http://localhost:4321", "https://bad.invalid\\path"} {
		if _, _, err := parseInvite(server+"#"+invite, scope{CLI: true}); err == nil {
			test.Errorf("accepted %q", server)
		}
	}
	if member, _, err := parseInvite(remote.URL+"#"+invite, scope{}); err != nil || member.Scope != (scope{}) {
		test.Fatal("read-only enrollment must not require any local source")
	}
}

func TestPinnedLeafAndRedirect(test *testing.T) {
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		test.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, private)
	if err != nil {
		test.Fatal(err)
	}
	var redirected atomic.Bool
	remote := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/v1/usage":
			writer.WriteHeader(204)
		case "/v1/check":
			http.Redirect(writer, request, "/other", 307)
		default:
			redirected.Store(true)
		}
	}))
	remote.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}
	remote.StartTLS()
	defer remote.Close()
	member := membership{Server: remote.URL, Cert: base64.RawURLEncoding.EncodeToString(der), redemption: redemption{Upload: strings.Repeat("a", 64)}}
	if err := member.post(test.Context(), "/v1/usage", member.Upload, &snapshot{}, nil); err != nil {
		test.Fatal(err)
	}
	if member.check(test.Context()) == nil || redirected.Load() {
		test.Fatal("followed redirect")
	}
	member.Server = "https://example.invalid"
	if _, err := member.transport(); err == nil {
		test.Fatal("wrong certificate hostname accepted")
	}
	member.Server = remote.URL
	member.Cert = ""
	if member.post(test.Context(), "/v1/usage", member.Upload, &snapshot{}, nil) == nil {
		test.Fatal("untrusted certificate accepted")
	}
}

func TestCredentialAndStorage(test *testing.T) {
	id := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"email":"a@example.invalid"}`)) + ".signature"
	raw := []byte(`{"token":{"refresh_token":"synthetic"},"id_token":"` + id + `","auth_method":"consumer"}`)
	if parseLogin(raw) != account {
		test.Fatal("missing JWT email")
	}
	for _, bad := range [][]byte{
		bytes.Replace(raw, []byte("consumer"), []byte("enterprise"), 1),
		bytes.Replace(raw, []byte("synthetic"), nil, 1),
		bytes.Replace(raw, []byte(`"token":`), []byte(`"id_token_email":"other@example.invalid","token":`), 1),
		[]byte(`{"id_token_email":"a@example.invalid"}`),
	} {
		if parseLogin(bad) != "" {
			test.Fatal("ambiguous login accepted")
		}
	}
	dirs := paths{data: test.TempDir(), config: test.TempDir()}
	original := membership{Server: "https://example.invalid", Scope: scope{Desktop: true}, redemption: redemption{Permit: testPermit(time.Now()), Upload: strings.Repeat("e", 64)}}
	if err := dirs.save(authorizationFile, original); err != nil {
		test.Fatal(err)
	}
	path := filepath.Join(dirs.data, authorizationFile)
	sealed, err := os.ReadFile(path)
	if err != nil || bytes.Contains(sealed, []byte(original.Upload)) || bytes.Contains(sealed, []byte(original.Server)) {
		test.Fatal("exposed enrollment")
	}
	var restored membership
	if dirs.load(authorizationFile, &restored) != nil || restored != original {
		test.Fatal("enrollment failed to round trip")
	}
	sealed[len(sealed)-1] ^= 1
	if os.WriteFile(path, sealed, 0600) != nil || dirs.load(authorizationFile, &restored) == nil {
		test.Fatal("tamper accepted")
	}
	worker := controller{dirs: dirs}
	worker.restore()
	if worker.status.State != "storage" || worker.member.Upload != "" {
		test.Fatal("broken storage accepted")
	}
	worker.stop("off")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		test.Fatal("stop left permit")
	}
	test.Setenv("GEMINI_API_KEY", "synthetic")
	if dirs.allowed() {
		test.Fatal("environment override accepted")
	}
}

func TestPanelRequiresLocalCapability(test *testing.T) {
	address := "127.0.0.1:48661"
	handler := panel(address, "test", paths{folder: test.TempDir()}, nil)
	for _, testCase := range []struct{ host, origin, token string }{
		{"example.invalid", "null", "test"}, {address, "null", ""}, {address, "https://example.invalid", "test"}, {address, "", "test"},
	} {
		req := httptest.NewRequest("POST", "http://"+testCase.host+"/member", strings.NewReader(`{"op":"stop","consent":true}`))
		req.Header.Set("Origin", testCase.origin)
		req.Header.Set("Authorization", "Bearer "+testCase.token)
		req.Header.Set("Content-Type", "application/json")
		output := httptest.NewRecorder()
		handler.ServeHTTP(output, req)
		if output.Code != 403 {
			test.Fatal("untrusted page reached member API")
		}
	}
}

func TestJoinAndExpiry(test *testing.T) {
	test.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	dirs := testPaths(test)
	fixture(test, filepath.Join(dirs.folder, "host.mjs"), "")
	list := filepath.Join(dirs.config, "plugins.json")
	entry := map[string]any{"spec": dirs.folder}
	fixture(test, list, map[string]any{"plugins": []any{entry}})
	if !dirs.enabled() {
		test.Fatal("enabled local plugin not found")
	}
	grant := testPermit(time.Now())
	join := action{Op: "join", Server: "https://example.invalid", Scope: scope{CLI: true}}
	join.Invite = join.Server + "#" + strings.Repeat("a", 64) + grant.Code
	join.Server = "https://other.invalid"
	if dirs.join(test.Context(), join).err != invalidInvite {
		test.Fatal("accepted a different service from the confirmed one")
	}
	member := membership{Server: "https://example.invalid", Scope: join.Scope, redemption: redemption{Permit: grant, Upload: strings.Repeat("e", 64)}}
	if dirs.save(authorizationFile, member) != nil {
		test.Fatal("could not save test authorization")
	}
	worker := controller{dirs: dirs}
	worker.restore()
	worker.persist()
	if worker.status.State != "waiting" {
		test.Fatal("did not restore the encrypted authorization")
	}
	worker.sample(test.Context(), time.UnixMilli(grant.Until))
	if worker.status.State != "expired" || worker.running != nil || worker.member.Upload != "" {
		test.Fatal("expired enrollment remained active")
	}
	for _, name := range []string{authorizationFile, historyFile} {
		if _, err := os.Stat(filepath.Join(dirs.data, name)); !os.IsNotExist(err) {
			test.Fatal("expired enrollment left local data")
		}
	}
	entry["off"] = true
	fixture(test, list, map[string]any{"plugins": []any{entry}})
	if dirs.enabled() {
		test.Fatal("disabled plugin remained enabled")
	}
	fixture(test, list, `{"plugins":[`)
	if dirs.enabled() {
		test.Fatal("incomplete plugin list allowed collection")
	}
}

func TestReportRetainedModelsAndAddModel(test *testing.T) {
	upload := strings.Repeat("c", 64)
	now := time.Now().UnixMilli()
	payload := `{"group":"family","now":` + string(mustJSON(test, now)) + `,"uploadAllowed":true,"pools":[],"members":[{"name":"alice","you":true,"usage":[{"pool":"Gemini","at":` + string(mustJSON(test, now)) + `,"input":1.5,"output":2.5,"cache":0.5,"unpriced":0,"incomplete":false,"retained":true,"models":[{"model":"gemini-2.5-pro","input":1.5,"output":2.5,"cache":0.5,"unpriced":0,"incomplete":false,"retained":true},{"model":"gemini-2.5-flash","input":0.2,"output":0.3,"cache":0,"unpriced":0,"incomplete":false}]}]}]}`
	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/check" {
			test.Errorf("unexpected route %q", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.Header().Set("Content-Type", reportMediaType)
		writer.Write([]byte(payload))
	}))
	defer remote.Close()

	member := membership{Server: remote.URL, redemption: redemption{Upload: upload}}
	report, err := member.report(test.Context())
	if err != nil {
		test.Fatalf("report() failed with model-level retained: %v", err)
	}
	if len(report.Members) != 1 || len(report.Members[0].Usage) != 1 {
		test.Fatalf("unexpected report shape: %+v", report)
	}
	use := report.Members[0].Usage[0]
	if !use.Retained {
		test.Fatal("outer usage retained flag was lost")
	}
	if len(use.Models) != 2 || !use.Models[0].Retained || use.Models[1].Retained {
		test.Fatalf("unexpected model retained flags: %+v", use.Models)
	}

	encoded := mustJSON(test, report)
	if !bytes.Contains(encoded, []byte(`"model":"gemini-2.5-pro"`)) || bytes.Count(encoded, []byte(`"retained":true`)) != 2 {
		test.Fatalf("re-encoded report did not preserve both outer and model retained flags: %s", encoded)
	}

	uploadPayload := mustJSON(test, snapshot{
		Basis:   "family",
		At:      now,
		Windows: []window{{Pool: "Gemini", amount: amount{Input: 1, Models: []modelAmount{{Model: "gemini-2.5-pro", amount: amount{Input: 1}}}}}},
	})
	if bytes.Contains(uploadPayload, []byte(`"retained"`)) {
		test.Fatalf("upload snapshot unexpectedly emitted retained field: %s", uploadPayload)
	}

	var bill amount
	bill.addModel("gemini-2.5-pro", amount{Input: 1.0})
	bill.addModel("gemini-2.5-pro", amount{Output: 2.0, Retained: true})
	bill.addModel("gemini-2.5-pro", amount{Cache: 0.5, Retained: false})
	if len(bill.Models) != 1 || !bill.Models[0].Retained {
		test.Fatalf("addModel did not preserve Retained across merges: %+v", bill.Models)
	}
}

func TestServerResponseForwardCompatibleDecode(test *testing.T) {
	grant := testPermit(time.Now())
	secret := strings.Repeat("a", 64)
	invite := secret + grant.Code
	upload := strings.Repeat("d", 64)
	now := time.Now().UnixMilli()

	var mode atomic.Value
	mode.Store("unknown-fields")

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		currentMode := mode.Load().(string)
		if request.URL.Path == "/v1/check" && request.Header.Get("Accept") == reportMediaType {
			writer.Header().Set("Content-Type", reportMediaType)
		}
		switch currentMode {
		case "unknown-fields":
			switch request.URL.Path {
			case "/v1/redeem":
				writer.Write([]byte(`{"permit":{"salt":` + string(mustJSON(test, grant.Salt)) + `,"code":` + string(mustJSON(test, grant.Code)) + `,"from":` + string(mustJSON(test, grant.From)) + `,"until":` + string(mustJSON(test, grant.Until)) + `,"fullLedger":false,"futurePermitFlag":true},"upload":` + string(mustJSON(test, upload)) + `,"deviceCount":3,"futureFlag":true}`))
			case "/v1/policy":
				writer.Write([]byte(`{"intervalSeconds":120,"uploadAllowed":true,"deviceCount":3,"futureFlag":true}`))
			case "/v1/check":
				if request.Header.Get("Accept") == reportMediaType {
					writer.Write([]byte(`{"group":"family","now":` + string(mustJSON(test, now)) + `,"uploadAllowed":true,"deviceCount":3,"futureFlag":true,"pools":[],"members":[{"name":"alice","you":true,"futureMemberField":"x","usage":[{"pool":"Gemini","at":` + string(mustJSON(test, now)) + `,"input":1,"output":0,"cache":0,"unpriced":0,"incomplete":false,"futureUsageField":1}]}]}`))
				} else {
					writer.Write([]byte(`{"salt":` + string(mustJSON(test, grant.Salt)) + `,"code":` + string(mustJSON(test, grant.Code)) + `,"from":` + string(mustJSON(test, grant.From)) + `,"until":` + string(mustJSON(test, grant.Until)) + `,"fullLedger":false,"futureFlag":true}`))
				}
			default:
				writer.WriteHeader(http.StatusNotFound)
			}
		case "trailing-json":
			switch request.URL.Path {
			case "/v1/redeem":
				writer.Write([]byte(`{"permit":{"salt":` + string(mustJSON(test, grant.Salt)) + `,"code":` + string(mustJSON(test, grant.Code)) + `,"from":` + string(mustJSON(test, grant.From)) + `,"until":` + string(mustJSON(test, grant.Until)) + `,"fullLedger":false},"upload":` + string(mustJSON(test, upload)) + `}{"extra":1}`))
			case "/v1/policy":
				writer.Write([]byte(`{"intervalSeconds":120,"uploadAllowed":true}{"extra":1}`))
			case "/v1/check":
				writer.Write([]byte(`{"group":"family","now":` + string(mustJSON(test, now)) + `,"uploadAllowed":true,"pools":[],"members":[{"name":"alice","usage":[]}]}{"extra":1}`))
			default:
				writer.WriteHeader(http.StatusNotFound)
			}
		case "malformed-json":
			writer.Write([]byte(`{"broken":`))
		}
	}))
	defer remote.Close()

	member, code, err := parseInvite(remote.URL+"#"+invite, scope{CLI: true})
	if err != nil {
		test.Fatal(err)
	}
	if err := member.redeem(test.Context(), code, account); err != nil {
		test.Fatalf("redeem() failed with unknown fields: %v", err)
	}
	if err := member.check(test.Context()); err != nil {
		test.Fatalf("check() failed with unknown fields: %v", err)
	}
	report, err := member.report(test.Context())
	if err != nil || report.Group != "family" {
		test.Fatalf("report() failed with unknown fields: report=%+v err=%v", report, err)
	}
	policy, err := member.policy(test.Context(), "family-usage", "1.0.0", "ok")
	if err != nil || policy.IntervalSeconds != 120 || !policy.UploadAllowed {
		test.Fatalf("policy() failed with unknown fields: policy=%+v err=%v", policy, err)
	}

	for _, badMode := range []string{"trailing-json", "malformed-json"} {
		mode.Store(badMode)
		if _, err := member.report(test.Context()); err != offline {
			test.Fatalf("report() with %s = %v, want offline", badMode, err)
		}
		if _, err := member.policy(test.Context(), "family-usage", "1.0.0", "ok"); err != offline {
			test.Fatalf("policy() with %s = %v, want offline", badMode, err)
		}
		fresh := membership{Server: remote.URL}
		if err := fresh.redeem(test.Context(), code, account); err != offline {
			test.Fatalf("redeem() with %s = %v, want offline", badMode, err)
		}
	}
}

func TestStrictRejectsUnknownFields(test *testing.T) {
	var policy clientPolicy
	if strict([]byte(`{"intervalSeconds":120,"uploadAllowed":true,"futureFlag":true}`), &policy) {
		test.Fatal("strict() accepted unknown field")
	}
	if strict([]byte(`{"intervalSeconds":120,"uploadAllowed":true}{"extra":1}`), &policy) {
		test.Fatal("strict() accepted trailing JSON value")
	}
	if !strict([]byte(`{"intervalSeconds":120,"uploadAllowed":true}`), &policy) {
		test.Fatal("strict() rejected valid known-fields payload")
	}
}

func TestPolicyAutoUpgradeDecode(test *testing.T) {
	// Default (omitted autoUpgrade) -> allowed (true).
	var defPolicy clientPolicy
	if !decodeResponse([]byte(`{"intervalSeconds":300,"uploadAllowed":true}`), &defPolicy) {
		test.Fatal("decodeResponse failed on legacy policy")
	}
	if !defPolicy.autoUpgradeAllowed() {
		test.Fatal("omitted autoUpgrade must default to allowed")
	}

	// Explicit autoUpgrade:false + targetVersion -> disallowed, forward-compatible.
	var offPolicy clientPolicy
	if !decodeResponse([]byte(`{"intervalSeconds":300,"uploadAllowed":true,"autoUpgrade":false,"targetVersion":"1.2.7","futureField":1}`), &offPolicy) {
		test.Fatal("decodeResponse failed on extended policy")
	}
	if offPolicy.autoUpgradeAllowed() {
		test.Fatal("autoUpgrade:false must disable autoUpgradeAllowed()")
	}
	if offPolicy.TargetVersion != "1.2.7" {
		test.Fatalf("TargetVersion = %q, want 1.2.7", offPolicy.TargetVersion)
	}
}

func TestReportEarlyResetHeaderAndRoundTrip(test *testing.T) {
	upload := strings.Repeat("f", 64)
	now := time.Now().UnixMilli()
	cycleStart := now - 48*int64(time.Hour/time.Millisecond)
	earlyResetAt := now - 6*int64(time.Hour/time.Millisecond)
	resetAt := now + 120*int64(time.Hour/time.Millisecond)

	var gotMetrics, gotEstimateMeta, gotEarlyReset string
	payload := `{"group":"early-family","now":` + string(mustJSON(test, now)) + `,"uploadAllowed":true,` +
		`"pools":[{"name":"Gemini","start":` + string(mustJSON(test, earlyResetAt)) + `,"cycleStart":` + string(mustJSON(test, cycleStart)) +
		`,"used":15,"read":` + string(mustJSON(test, now)) + `,"reset":` + string(mustJSON(test, resetAt)) +
		`,"estimate":1000,"earlyResetCount":1,"earlyResetAt":` + string(mustJSON(test, earlyResetAt)) +
		`,"earlyResets":[` + string(mustJSON(test, earlyResetAt)) + `]` +
		`,"observations":[{"at":` + string(mustJSON(test, now)) + `,"used":15,"usd":150}]` +
		`,"cycleObservations":[{"at":` + string(mustJSON(test, cycleStart+3600000)) + `,"used":40,"usd":400},{"at":` + string(mustJSON(test, now)) + `,"used":15,"usd":150}]` +
		`,"usageTimeline":[{"at":` + string(mustJSON(test, now)) + `,"usd":150}]` +
		`,"cycleUsageTimeline":[{"at":` + string(mustJSON(test, cycleStart+3600000)) + `,"usd":400},{"at":` + string(mustJSON(test, now)) + `,"usd":550}]}],` +
		`"members":[` +
		`{"name":"主号","you":true,"usage":[{"pool":"Gemini","at":` + string(mustJSON(test, now)) + `,"input":100,"output":50,"cache":0,"totalTokens":150000,"unpriced":0,"incomplete":false,` +
		`"preReset":{"input":250,"output":150,"cache":0,"inputTokens":400000,"outputTokens":200000,"unpriced":0,"incomplete":false},` +
		`"preResetTokens":600000,"preResetEstimatedTokens":true,` +
		`"timeline":[{"at":` + string(mustJSON(test, now)) + `,"usd":150}],` +
		`"cycleTimeline":[{"at":` + string(mustJSON(test, cycleStart+3600000)) + `,"usd":400},{"at":` + string(mustJSON(test, now)) + `,"usd":550}]}]},` +
		`{"name":"仅重置前","usage":[{"pool":"Gemini","at":0,"input":0,"output":0,"cache":0,"unpriced":0,"incomplete":false,` +
		`"preReset":{"input":120,"output":80,"cache":0,"unpriced":0,"incomplete":false},` +
		`"preResetTokens":250000,"preResetEstimatedTokens":true,` +
		`"cycleTimeline":[{"at":` + string(mustJSON(test, cycleStart+3600000)) + `,"usd":200}]}]}]}`

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/check" {
			test.Errorf("unexpected route %q", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		gotMetrics = request.Header.Get("X-Magpie-Family-Metrics")
		gotEstimateMeta = request.Header.Get("X-Magpie-Family-Estimate-Meta")
		gotEarlyReset = request.Header.Get("X-Magpie-Family-Early-Reset")
		writer.Header().Set("Content-Type", reportMediaType)
		writer.Write([]byte(payload))
	}))
	defer remote.Close()

	member := membership{Server: remote.URL, redemption: redemption{Upload: upload}}
	report, err := member.report(test.Context())
	if err != nil {
		test.Fatalf("report() failed: %v", err)
	}
	if gotMetrics != "1" || gotEstimateMeta != "1" || gotEarlyReset != "1" {
		test.Fatalf("missing capability headers: metrics=%q estimateMeta=%q earlyReset=%q", gotMetrics, gotEstimateMeta, gotEarlyReset)
	}
	if len(report.Pools) != 1 {
		test.Fatalf("expected 1 pool, got %d", len(report.Pools))
	}
	pool := report.Pools[0]
	if pool.CycleStart != cycleStart || pool.EarlyResetCount != 1 || pool.EarlyResetAt != earlyResetAt || len(pool.EarlyResets) != 1 || pool.EarlyResets[0] != earlyResetAt {
		test.Fatalf("pool early-reset metadata lost: %+v", pool)
	}
	if len(pool.CycleObservations) != 2 || len(pool.CycleUsageTimeline) != 2 {
		test.Fatalf("pool cycle arrays lost: obs=%d tl=%d", len(pool.CycleObservations), len(pool.CycleUsageTimeline))
	}
	if len(report.Members) != 2 || len(report.Members[0].Usage) != 1 || len(report.Members[1].Usage) != 1 {
		test.Fatalf("unexpected members shape: %+v", report.Members)
	}
	u0 := report.Members[0].Usage[0]
	if u0.PreReset == nil || u0.PreReset.Input != 250 || u0.PreReset.Output != 150 || u0.PreResetTokens != 600000 || !u0.PreResetEstimatedTokens || len(u0.CycleTimeline) != 2 {
		test.Fatalf("active member preReset fields lost: %+v", u0)
	}
	u1 := report.Members[1].Usage[0]
	if u1.PreReset == nil || u1.PreReset.Input != 120 || u1.PreReset.Output != 80 || u1.PreResetTokens != 250000 || !u1.PreResetEstimatedTokens || len(u1.CycleTimeline) != 1 {
		test.Fatalf("pre-reset-only member fields lost: %+v", u1)
	}

	// Re-encode (as forwarded to panel.html) and verify all early-reset keys survive round-trip.
	encoded := mustJSON(test, report)
	for _, key := range []string{
		`"cycleStart"`, `"earlyResetCount"`, `"earlyResetAt"`, `"earlyResets"`,
		`"cycleObservations"`, `"cycleUsageTimeline"`,
		`"preReset"`, `"preResetTokens"`, `"preResetEstimatedTokens"`, `"cycleTimeline"`,
	} {
		if !bytes.Contains(encoded, []byte(key)) {
			test.Fatalf("re-encoded report lost key %s: %s", key, encoded)
		}
	}
}

func mustJSON(test *testing.T, value any) []byte {
	test.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		test.Fatal(err)
	}
	return data
}

func TestPolicyCapabilityHeadersAndManualTargetDecode(test *testing.T) {
	upload := strings.Repeat("a", 64)
	var gotManualUpgrade, gotManualTarget, gotContentType string
	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/policy" {
			test.Errorf("unexpected route %q", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		gotManualUpgrade = request.Header.Get(hdrManualUpgrade)
		gotManualTarget = request.Header.Get(hdrManualTarget)
		gotContentType = request.Header.Get("Content-Type")
		// Mirror internal/family/policy.go:L714-L732 header gating.
		resp := map[string]any{
			"intervalSeconds": 300,
			"uploadAllowed":   true,
		}
		if gotManualTarget == "1" {
			resp["manualTarget"] = true
		}
		if gotManualUpgrade == "1" {
			resp["autoUpgrade"] = false
			resp["targetVersion"] = "1.2.9"
		}
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(resp)
	}))
	defer remote.Close()

	member := membership{Server: remote.URL, redemption: redemption{Upload: upload}}
	plan, err := member.policy(test.Context(), clientKind, "1.2.6", "sent")
	if err != nil {
		test.Fatalf("policy() failed: %v", err)
	}
	if gotContentType != "application/json" || gotManualUpgrade != "1" || gotManualTarget != "1" {
		test.Fatalf("unexpected headers: contentType=%q manualUpgrade=%q manualTarget=%q", gotContentType, gotManualUpgrade, gotManualTarget)
	}
	if plan.AutoUpgrade == nil || *plan.AutoUpgrade != false || plan.autoUpgradeAllowed() {
		test.Fatalf("expected autoUpgrade=false, got %+v", plan)
	}
	if !plan.ManualTarget || plan.TargetVersion != "1.2.9" {
		test.Fatalf("expected manualTarget=true targetVersion=1.2.9, got %+v", plan)
	}
}

func TestLocalAutoUpgradePreferences(test *testing.T) {
	dirs := testPaths(test)
	// Missing file -> default ON.
	if !dirs.localAutoUpgradeEnabled() {
		test.Fatal("missing preferences.json must default to enabled")
	}
	// Explicit OFF -> false.
	if err := dirs.setLocalAutoUpgrade(false); err != nil {
		test.Fatalf("setLocalAutoUpgrade(false) failed: %v", err)
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("explicit false must disable local auto-upgrade")
	}
	// Explicit ON -> true.
	if err := dirs.setLocalAutoUpgrade(true); err != nil {
		test.Fatalf("setLocalAutoUpgrade(true) failed: %v", err)
	}
	if !dirs.localAutoUpgradeEnabled() {
		test.Fatal("explicit true must enable local auto-upgrade")
	}
	// Corrupted JSON -> fail-safe OFF.
	prefsPath := filepath.Join(dirs.data, localPrefsFile)
	if err := os.WriteFile(prefsPath, []byte(`{"autoUpgrade":`), 0600); err != nil {
		test.Fatal(err)
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("corrupted preferences.json must fail-safe to false")
	}
	// Unknown future fields -> forward-compatible decode preserves autoUpgrade value.
	if err := os.WriteFile(prefsPath, []byte(`{"autoUpgrade":true,"extra":1,"futureObj":{"k":"v"}}`), 0600); err != nil {
		test.Fatal(err)
	}
	if !dirs.localAutoUpgradeEnabled() {
		test.Fatal("preferences.json with unknown field must preserve autoUpgrade=true")
	}
	if err := os.WriteFile(prefsPath, []byte(`{"autoUpgrade":false,"extra":1}`), 0600); err != nil {
		test.Fatal(err)
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("preferences.json with unknown field must preserve autoUpgrade=false")
	}
	// Trailing JSON value -> fail-safe OFF.
	if err := os.WriteFile(prefsPath, []byte(`{"autoUpgrade":true}{"extra":1}`), 0600); err != nil {
		test.Fatal(err)
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("preferences.json with trailing JSON value must fail-safe to false")
	}
	// Non-regular target (directory) -> setLocalAutoUpgrade fails & read fails safe OFF.
	if err := os.Remove(prefsPath); err != nil {
		test.Fatal(err)
	}
	if err := os.Mkdir(prefsPath, 0700); err != nil {
		test.Fatal(err)
	}
	if err := dirs.setLocalAutoUpgrade(true); err == nil {
		test.Fatal("setLocalAutoUpgrade must reject non-regular target")
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("non-regular preferences.json must fail-safe to false")
	}
}

func TestShouldAutoInstallQuadrantsAndDetectAvailable(test *testing.T) {
	cases := []struct {
		serverAuto   bool
		manualTarget bool
		localAuto    bool
		want         bool
	}{
		{true, false, true, true},
		{true, false, false, false},
		{false, false, true, false},
		{false, false, false, false},
		{false, true, true, true},
		{false, true, false, false},
		{true, true, true, true},
		{true, true, false, false},
	}
	for _, tc := range cases {
		if got := shouldAutoInstall(tc.serverAuto, tc.manualTarget, tc.localAuto); got != tc.want {
			test.Fatalf("shouldAutoInstall(%v, %v, %v) = %v, want %v", tc.serverAuto, tc.manualTarget, tc.localAuto, got, tc.want)
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		test.Fatal(err)
	}
	pubEnc := hex.EncodeToString(pub)
	rel, err := familyupdate.Describe(clientKind, "1.2.8", bytes.NewReader([]byte("binary-payload")), priv)
	if err != nil {
		test.Fatal(err)
	}
	if got := detectAvailableUpdate(clientPolicy{Update: &rel}, "1.2.6", pubEnc); got != "1.2.8" {
		test.Fatalf("detectAvailableUpdate signed release = %q, want 1.2.8", got)
	}
	if got := detectAvailableUpdate(clientPolicy{TargetVersion: "1.2.9"}, "1.2.6", ""); got != "1.2.9" {
		test.Fatalf("detectAvailableUpdate targetVersion = %q, want 1.2.9", got)
	}
	if got := detectAvailableUpdate(clientPolicy{TargetVersion: "1.2.6"}, "1.2.6", pubEnc); got != "" {
		test.Fatalf("detectAvailableUpdate same version = %q, want empty", got)
	}
}

func TestControllerSetAutoUpgradeAndUpgradeActions(test *testing.T) {
	dirs := testPaths(test)
	fixture(test, filepath.Join(dirs.folder, "host.mjs"), "")
	fixture(test, filepath.Join(dirs.config, "plugins.json"), map[string]any{"plugins": []any{map[string]any{"spec": dirs.folder}}})

	// Test set-auto-upgrade via controller.run() channel.
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	commands := make(chan action)
	worker := &controller{dirs: dirs}
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.run(ctx, commands)
	}()

	sendAction := func(a action) status {
		a.reply = make(chan status, 1)
		commands <- a
		return <-a.reply
	}

	// Default status has autoUpgrade=true.
	st := sendAction(action{Op: "status"})
	if st.AutoUpgrade == nil || !*st.AutoUpgrade {
		test.Fatalf("initial autoUpgrade = %v, want true", st.AutoUpgrade)
	}

	// Missing autoUpgrade field returns invite state without crashing.
	st = sendAction(action{Op: "set-auto-upgrade"})
	if st.State != "invite" {
		test.Fatalf("set-auto-upgrade without value: state=%q, want invite", st.State)
	}

	// Turn OFF local auto-upgrade.
	st = sendAction(action{Op: "set-auto-upgrade", AutoUpgrade: boolPtr(false)})
	if st.AutoUpgrade == nil || *st.AutoUpgrade {
		test.Fatalf("expected autoUpgrade=false after toggle, got %+v", st)
	}
	if dirs.localAutoUpgradeEnabled() {
		test.Fatal("preferences.json was not persisted as false")
	}

	// Upgrade when not joined returns upgradeResult="off".
	st = sendAction(action{Op: "upgrade"})
	if st.UpgradeResult != "off" {
		test.Fatalf("upgrade while off: upgradeResult=%q, want off", st.UpgradeResult)
	}

	// Turn back ON.
	st = sendAction(action{Op: "set-auto-upgrade", AutoUpgrade: boolPtr(true)})
	if st.AutoUpgrade == nil || !*st.AutoUpgrade {
		test.Fatalf("expected autoUpgrade=true after re-enable, got %+v", st)
	}

	cancel()
	<-done
}

func TestReportPresenceHeaderAndStrictDecode(test *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC).UnixMilli()
	twoMinAgo := now - 2*60*1000
	upload := strings.Repeat("b", 64)
	var gotPresence string
	payload := fmt.Sprintf(`{
		"group":"Presence-Group",
		"now":%d,
		"uploadAllowed":true,
		"pools":[{"name":"Gemini","read":%d,"reset":%d}],
		"members":[
			{"name":"成员甲","you":true,"online":true,"lastSeen":%d,"clientState":"online","usage":[]},
			{"name":"成员乙","online":true,"lastSeen":%d,"clientState":"evidence","usage":[]},
			{"name":"成员丙","online":false,"clientState":"offline","usage":[]}
		]
	}`, now, now, now+7*24*3600*1000, twoMinAgo, twoMinAgo)

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotPresence = request.Header.Get("X-Magpie-Family-Presence")
		writer.Header().Set("Content-Type", reportMediaType)
		writer.Write([]byte(payload))
	}))
	defer remote.Close()

	member := membership{Server: remote.URL, redemption: redemption{Upload: upload}}
	report, err := member.report(test.Context())
	if err != nil {
		test.Fatalf("report() failed: %v", err)
	}
	if gotPresence != "1" {
		test.Fatalf("X-Magpie-Family-Presence = %q, want 1", gotPresence)
	}
	var strictGot familyReport
	if !strict([]byte(payload), &strictGot) {
		test.Fatalf("strict() failed to decode presence memberRow payload")
	}
	if len(report.Members) != 3 {
		test.Fatalf("members len = %d, want 3", len(report.Members))
	}
	if report.Members[1].Online == nil || !*report.Members[1].Online || report.Members[1].LastSeen != twoMinAgo || report.Members[1].ClientState != "evidence" {
		test.Fatalf("member 1 presence lost: %+v", report.Members[1])
	}
	if report.Members[2].Online == nil || *report.Members[2].Online || report.Members[2].ClientState != "offline" {
		test.Fatalf("member 2 offline presence lost: %+v", report.Members[2])
	}
	encoded := mustJSON(test, report)
	for _, key := range []string{`"online"`, `"lastSeen"`, `"clientState"`} {
		if !bytes.Contains(encoded, []byte(key)) {
			test.Fatalf("re-encoded report lost key %s: %s", key, encoded)
		}
	}
}

func writeSealedRaw(test *testing.T, dirs paths, name string, plain []byte) []byte {
	test.Helper()
	sealed, err := protect(plain, true)
	if err != nil {
		test.Fatalf("protect(%s) failed: %v", name, err)
	}
	path := filepath.Join(dirs.data, name)
	if err := os.WriteFile(path, sealed, 0600); err != nil {
		test.Fatalf("write %s failed: %v", name, err)
	}
	return sealed
}

func TestLocalStorageForwardCompatibleDecode(test *testing.T) {
	dirs := testPaths(test)
	now := time.Now().Truncate(time.Second)
	grant := testPermit(now)
	upload := strings.Repeat("e", 64)
	member := membership{
		Server:     "https://example.invalid",
		Scope:      scope{CLI: true, Desktop: true},
		redemption: redemption{Permit: grant, Upload: upload},
	}

	// membership.dat with future unknown fields must decode cleanly.
	memberRaw := map[string]any{
		"permit":                grant,
		"upload":                upload,
		"Server":                member.Server,
		"Scope":                 member.Scope,
		"futureMembershipField": true,
		"futureNested":          map[string]any{"v": 2},
	}
	writeSealedRaw(test, dirs, authorizationFile, mustJSON(test, memberRaw))

	var loadedMember membership
	if err := dirs.load(authorizationFile, &loadedMember); err != nil {
		test.Fatalf("dirs.load(membership.dat) rejected unknown fields: %v", err)
	}
	if loadedMember != member {
		test.Fatalf("loaded membership mismatch: got %+v, want %+v", loadedMember, member)
	}

	// readings.dat with PR #75 fields (AvailableUpdate, ManualTarget, ServerAutoUpgrade)
	// and future unknown fields must decode cleanly and preserve all history on restore().
	binding := digest(upload)
	manualReading := reading{Pool: "Gemini", Read: now.UnixMilli(), Reset: now.Add(time.Hour).UnixMilli(), Used: 42.5}
	desktopEvidence := evidence{"resp-1": {From: now.Add(-time.Minute).UnixNano(), At: now.UnixNano(), Until: now.Add(time.Minute).UnixNano()}}
	historyRaw := map[string]any{
		"Binding":            binding,
		"Manual":             []reading{manualReading},
		"Desktop":            desktopEvidence,
		"Sent":               now.Add(-time.Minute).UnixMilli(),
		"Interval":           180,
		"Update":             "1.2.6",
		"AvailableUpdate":    "1.2.9",
		"ManualTarget":       true,
		"ServerAutoUpgrade":  false,
		"State":              "sent",
		"FutureHistoryField": "v2-extra",
		"FutureArray":        []int{1, 2, 3},
	}
	writeSealedRaw(test, dirs, historyFile, mustJSON(test, historyRaw))

	worker := controller{dirs: dirs}
	worker.restore()
	if worker.status.State != "waiting" {
		test.Fatalf("restore() state = %q, want waiting", worker.status.State)
	}
	if worker.historyReadOnly {
		test.Fatal("restore() unexpectedly marked valid forward-compatible history read-only")
	}
	if worker.history.Binding != binding || len(worker.history.Manual) != 1 ||
		worker.history.Manual[0].Pool != manualReading.Pool ||
		worker.history.Manual[0].Read != manualReading.Read ||
		worker.history.Manual[0].Reset != manualReading.Reset ||
		worker.history.Manual[0].Used != manualReading.Used {
		test.Fatalf("restore() lost Manual readings: %+v", worker.history)
	}
	if worker.history.Desktop["resp-1"] != desktopEvidence["resp-1"] {
		test.Fatalf("restore() lost Desktop evidence: %+v", worker.history.Desktop)
	}
	if worker.history.AvailableUpdate != "1.2.9" || !worker.history.ManualTarget ||
		worker.history.ServerAutoUpgrade == nil || *worker.history.ServerAutoUpgrade != false {
		test.Fatalf("restore() lost PR #75 history fields: %+v", worker.history)
	}
	if worker.status.AvailableUpdate != "1.2.9" || !worker.status.ManualTarget ||
		worker.status.ServerAutoUpgrade == nil || *worker.status.ServerAutoUpgrade != false {
		test.Fatalf("restore() status did not reflect PR #75 fields: %+v", worker.status)
	}

	// Malformed JSON, wrong field type, and trailing JSON value must still return invalidStorage.
	for name, badPlain := range map[string][]byte{
		"malformed":  []byte(`{"Binding":`),
		"wrong-type": []byte(`{"Binding":12345}`),
		"trailing":   append(mustJSON(test, historyRaw), []byte(`{"extra":1}`)...),
	} {
		writeSealedRaw(test, dirs, historyFile, badPlain)
		var out localHistory
		if err := dirs.load(historyFile, &out); !errors.Is(err, invalidStorage) {
			test.Fatalf("dirs.load(%s) = %v, want invalidStorage", name, err)
		}
	}
}

func TestRestoreProtectsCorruptedHistoryFromPersist(test *testing.T) {
	dirs := testPaths(test)
	grant := testPermit(time.Now())
	upload := strings.Repeat("c", 64)
	member := membership{
		Server:     "https://example.invalid",
		Scope:      scope{CLI: true, Desktop: true},
		redemption: redemption{Permit: grant, Upload: upload},
	}
	if err := dirs.save(authorizationFile, member); err != nil {
		test.Fatal(err)
	}

	historyPath := filepath.Join(dirs.data, historyFile)

	// 1. Unparseable readings.dat (sealed malformed JSON): restore() + persist() must NOT overwrite it.
	sealedBad := writeSealedRaw(test, dirs, historyFile, []byte(`{"Binding":"broken"`))
	worker := controller{dirs: dirs}
	worker.restore()
	if !worker.historyReadOnly {
		test.Fatal("restore() must mark corrupted readings.dat as read-only")
	}
	worker.persist()
	afterPersist, err := os.ReadFile(historyPath)
	if err != nil {
		test.Fatalf("readings.dat disappeared after persist(): %v", err)
	}
	if !bytes.Equal(afterPersist, sealedBad) {
		test.Fatal("persist() overwrote corrupted readings.dat")
	}

	// 2. Tampered ciphertext (simulating DPAPI failure): restore() + persist() must NOT overwrite it.
	tampered := bytes.Clone(sealedBad)
	tampered[len(tampered)-1] ^= 0xff
	if err := os.WriteFile(historyPath, tampered, 0600); err != nil {
		test.Fatal(err)
	}
	worker = controller{dirs: dirs}
	worker.restore()
	if !worker.historyReadOnly {
		test.Fatal("restore() must mark tampered readings.dat as read-only")
	}
	worker.persist()
	afterTamperedPersist, err := os.ReadFile(historyPath)
	if err != nil || !bytes.Equal(afterTamperedPersist, tampered) {
		test.Fatal("persist() overwrote tampered readings.dat")
	}

	// 3. Explicit stop() still cleans up both membership.dat and readings.dat.
	worker.stop("off")
	for _, name := range []string{authorizationFile, historyFile} {
		if _, err := os.Stat(filepath.Join(dirs.data, name)); !errors.Is(err, os.ErrNotExist) {
			test.Fatalf("stop() left %s on disk: %v", name, err)
		}
	}

	// 4. Valid readings.dat from a different enrollment binding: must not leak data,
	//    and persist() may cleanly write the current member's new history.
	if err := dirs.save(authorizationFile, member); err != nil {
		test.Fatal(err)
	}
	otherHistory := localHistory{
		Binding: digest(strings.Repeat("d", 64)),
		Manual:  []reading{{Pool: "Gemini", Used: 99}},
		Desktop: evidence{"other-resp": {From: 1, At: 2, Until: 3}},
		Sent:    99999,
	}
	if err := dirs.save(historyFile, otherHistory); err != nil {
		test.Fatal(err)
	}
	worker = controller{dirs: dirs}
	worker.restore()
	if worker.historyReadOnly {
		test.Fatal("different valid binding must not lock current member out of persisting")
	}
	if len(worker.history.Manual) != 0 || len(worker.history.Desktop) != 0 || worker.history.Sent != 0 {
		test.Fatalf("restore() leaked history from another binding: %+v", worker.history)
	}
	worker.history.Sent = 555
	worker.persist()
	var saved localHistory
	if err := dirs.load(historyFile, &saved); err != nil {
		test.Fatalf("persist() failed after binding switch: %v", err)
	}
	if saved.Binding != digest(upload) || saved.Sent != 555 {
		test.Fatalf("unexpected persisted history after binding switch: %+v", saved)
	}
}

func TestPanelReportStateAndStrictInput(test *testing.T) {
	address := "127.0.0.1:48662"
	key := "secret-key"
	dirs := testPaths(test)
	handler := panel(address, key, dirs, make(chan action, 1))

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://"+address+"/member", strings.NewReader(body))
		req.Header.Set("Origin", "null")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. /member HTTP entry must still reject unknown fields with HTTP 400.
	for _, badBody := range []string{
		`{"op":"status","unknownField":true}`,
		`{"op":"report","extra":1}`,
		`{"op":"report"}{"extra":1}`,
	} {
		rec := post(badBody)
		if rec.Code != http.StatusBadRequest {
			test.Fatalf("POST /member with %s returned %d, want 400", badBody, rec.Code)
		}
	}

	// 2. op: "report" with missing membership.dat -> {"state":"off"}.
	rec := post(`{"op":"report"}`)
	if rec.Code != http.StatusOK {
		test.Fatalf("report (missing) status = %d, want 200", rec.Code)
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["state"] != "off" {
		test.Fatalf("report (missing) body = %s, want state=off", rec.Body.String())
	}

	// 3. op: "report" with corrupted membership.dat (tampered, malformed JSON, trailing JSON, empty Upload) -> {"state":"storage"}.
	authPath := filepath.Join(dirs.data, authorizationFile)
	cases := []struct {
		name  string
		write func()
	}{
		{
			name: "tampered-ciphertext",
			write: func() {
				if err := os.WriteFile(authPath, []byte("not-valid-ciphertext"), 0600); err != nil {
					test.Fatal(err)
				}
			},
		},
		{
			name: "malformed-json",
			write: func() {
				writeSealedRaw(test, dirs, authorizationFile, []byte(`{"upload":`))
			},
		},
		{
			name: "trailing-json",
			write: func() {
				writeSealedRaw(test, dirs, authorizationFile, []byte(`{"upload":"`+strings.Repeat("a", 64)+`"}{"extra":1}`))
			},
		},
		{
			name: "empty-upload",
			write: func() {
				writeSealedRaw(test, dirs, authorizationFile, []byte(`{}`))
			},
		},
	}
	for _, tc := range cases {
		tc.write()
		rec := post(`{"op":"report"}`)
		if rec.Code != http.StatusOK {
			test.Fatalf("report (%s) status = %d, want 200", tc.name, rec.Code)
		}
		resp = nil
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["state"] != "storage" {
			test.Fatalf("report (%s) body = %s, want state=storage", tc.name, rec.Body.String())
		}
	}
}
