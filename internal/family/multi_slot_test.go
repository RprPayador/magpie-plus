package family

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestMultiSlotLegacyMigrationAndIsolation(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	manager, err := NewManaged(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var memberRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/v1/check" || req.URL.Path == "/v1/usage" || req.URL.Path == "/v1/policy" {
			memberRequests.Add(1)
		}
		manager.ServeHTTP(rw, req)
	}))
	defer srv.Close()

	// Create self-signed leaf cert for admin's memberURL/memberCert preservation check.
	certKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		DNSNames:     []string{"member.example.invalid"},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &certKey.PublicKey, certKey)
	if err != nil {
		t.Fatal(err)
	}
	pin := base64.RawURLEncoding.EncodeToString(der)
	const memberURL = "https://member.example.invalid"

	const (
		loginA = "alpha-owner@example.invalid"
		loginB = "beta-owner@example.invalid"
		loginC = "unbound-guest@example.invalid"
	)

	// Set up two families on the same managed server.
	ownerCfg := Client{
		base:       srv.URL,
		admin:      manager.key,
		view:       viewerKey(manager.key),
		memberURL:  memberURL,
		memberCert: pin,
	}
	cfgPath := filepath.Join(home, ".magpie-family.json")
	if err := ownerCfg.save(cfgPath); err != nil {
		t.Fatal(err)
	}
	call := func(req AdminRequest) AdminResult {
		t.Helper()
		res, err := Admin(t.Context(), "", "", req)
		if err != nil {
			t.Fatalf("admin %s failed: %v", req.Action, err)
		}
		return res
	}
	famA, famB := "Family-A", "Family-B"
	res := call(AdminRequest{Action: "create", Name: famA})
	res = call(AdminRequest{Action: "create", Revision: res.Revision, Name: famB})
	res = call(AdminRequest{Action: "add", Revision: res.Revision, Email: loginA, Family: &famA, Source: "self", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100}})
	res = call(AdminRequest{Action: "add", Revision: res.Revision, Email: loginB, Family: &famB, Source: "self", Intent: "active", Term: Term{Start: "2026-12-01", End: "2027-01-01", Fen: 100}})

	invA := call(AdminRequest{Action: "invite", Revision: res.Revision, Email: loginA})
	addrA, codeA, _ := stringsCut(invA.Invite, "#")
	if err := Join(t.Context(), addrA, codeA, loginA); err != nil {
		t.Fatalf("join A failed: %v", err)
	}

	// Simulate an existing LEGACY single-slot ~/.magpie-family.json (no "uploads" field,
	// top-level "binding" = permit.binding(), alongside admin/view/memberURL/memberCert).
	loadedA, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	slotA, ok := loadedA.SlotForLogin(loginA)
	if !ok {
		t.Fatal("missing slot A after join")
	}
	legacyJSON, err := json.Marshal(map[string]any{
		"server":     srv.URL,
		"upload":     slotA.Upload,
		"binding":    slotA.PermitHash(),
		"view":       viewerKey(manager.key),
		"permit":     slotA.Permit,
		"admin":      manager.key,
		"webOrigin":  "",
		"webPeer":    "",
		"memberURL":  memberURL,
		"memberCert": pin,
		"cert":       "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, legacyJSON, 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy file loads seamlessly and keeps A active + admin/memberURL intact.
	now = time.Now().Add(time.Second)
	migrated, err := Load()
	if err != nil {
		t.Fatalf("legacy load failed: %v", err)
	}
	if !migrated.CanAdmin() || !migrated.CanView() || !migrated.CanUpload() ||
		migrated.memberURL != memberURL || migrated.memberCert != pin {
		t.Fatalf("legacy load lost admin/member metadata: %+v", migrated)
	}
	if !migrated.LocalPermit(loginA, now) {
		t.Fatal("legacy migrated slot A lost LocalPermit")
	}
	if migrated.LocalPermit(loginB, now) || migrated.LocalPermit(loginC, now) {
		t.Fatal("legacy migrated slot matched unrelated login")
	}

	// 2. Join account B on top of the legacy file WITHOUT calling Check(A) first:
	// must preserve slot A AND admin/view/memberURL/memberCert!
	invB := call(AdminRequest{Action: "invite", Revision: invA.Revision, Email: loginB})
	addrB, codeB, _ := stringsCut(invB.Invite, "#")
	if err := Join(t.Context(), addrB, codeB, loginB); err != nil {
		t.Fatalf("join B failed: %v", err)
	}

	dual, err := Load()
	if err != nil {
		t.Fatalf("dual load failed: %v", err)
	}
	if len(dual.Slots()) != 2 {
		t.Fatalf("expected 2 upload slots after joining B, got %d", len(dual.Slots()))
	}
	if !dual.CanAdmin() || !dual.CanView() || dual.memberURL != memberURL || dual.memberCert != pin {
		t.Fatal("joining B damaged admin/view/memberURL/memberCert")
	}
	if !dual.LocalPermit(loginA, now) || !dual.LocalPermit(loginB, now) {
		t.Fatal("both A and B must have active LocalPermit")
	}
	if dual.LocalPermit(loginC, now) {
		t.Fatal("unbound account C must not have LocalPermit")
	}

	// 3. Unbound account C fails closed with ZERO server requests (never uses A or B token).
	beforeC := memberRequests.Load()
	if _, err := dual.Check(t.Context(), loginC, now); err != ErrDenied {
		t.Fatalf("expected ErrDenied for unbound C Check, got %v", err)
	}
	if _, err := dual.PolicyFor(t.Context(), loginC, "magpie-plus", "0.1.0", "identity"); err != ErrDenied {
		t.Fatalf("expected ErrDenied for unbound C PolicyFor, got %v", err)
	}
	snapC := weekly(now, now.Add(time.Hour), 10, 1)
	snapC.Binding = LoginBinding(loginC)
	if err := dual.UploadIfEnrolled(t.Context(), snapC); err != ErrDenied {
		t.Fatalf("expected ErrDenied for unbound C UploadIfEnrolled, got %v", err)
	}
	if memberRequests.Load() != beforeC {
		t.Fatalf("unbound account C sent %d requests using another slot's token", memberRequests.Load()-beforeC)
	}

	// 4. Both A and B check + upload strictly to their own families, and Check(A) upgrades
	// legacy A's slot key to LoginBinding(loginA) without affecting B.
	permitA, err := dual.Check(t.Context(), loginA, now)
	if err != nil {
		t.Fatalf("Check(A) failed: %v", err)
	}
	permitB, err := dual.Check(t.Context(), loginB, now)
	if err != nil {
		t.Fatalf("Check(B) failed: %v", err)
	}
	snapA := weekly(now, now.Add(time.Hour), 20, 4)
	snapA.Windows[0].Codes = []string{permitA.Code}
	snapA.Windows[0].Incomplete = true
	snapA.Binding = LoginBinding(loginA)
	snapA.PermitBinding = permitA.Binding()
	if err := dual.UploadIfEnrolled(t.Context(), snapA); err != nil {
		t.Fatalf("UploadIfEnrolled(A) failed: %v", err)
	}

	snapB := weekly(now, now.Add(time.Hour), 35, 9)
	snapB.Windows[0].Codes = []string{permitB.Code}
	snapB.Windows[0].Incomplete = true
	snapB.Binding = LoginBinding(loginB)
	snapB.PermitBinding = permitB.Binding()
	if err := dual.UploadIfEnrolled(t.Context(), snapB); err != nil {
		t.Fatalf("UploadIfEnrolled(B) failed: %v", err)
	}

	// Verify admin multi-family reports show A ($4) ONLY in Family-A and B ($9) ONLY in Family-B.
	reports, err := dual.Reports(t.Context())
	if err != nil {
		t.Fatalf("admin Reports failed: %v", err)
	}
	totals := map[string]float64{}
	for _, r := range reports.Reports {
		if len(r.Pools) == 1 {
			totals[r.Group] = r.Pools[0].Total.USD()
		}
	}
	if totals["Family-A"] != 4 || totals["Family-B"] != 9 {
		t.Fatalf("cross-family accounting mismatch: got %+v, want Family-A=4 Family-B=9", totals)
	}

	// Verify zero PII in ~/.magpie-family.json.
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{loginA, loginB, loginC, "alpha-owner", "beta-owner"} {
		if bytes.Contains(rawCfg, []byte(forbidden)) {
			t.Fatalf(".magpie-family.json leaked PII %q", forbidden)
		}
	}

	// 5. StopUpload for slot A removes ONLY slot A while preserving slot B and admin/view!
	if err := StopUpload(LoginBinding(loginA)); err != nil {
		t.Fatalf("StopUpload(A) failed: %v", err)
	}
	afterStopA, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !afterStopA.CanAdmin() || !afterStopA.CanView() || afterStopA.memberURL != memberURL || afterStopA.memberCert != pin {
		t.Fatal("StopUpload(A) damaged admin/view/memberURL/memberCert")
	}
	if len(afterStopA.Slots()) != 1 || afterStopA.LocalPermit(loginA, now) || !afterStopA.LocalPermit(loginB, now) {
		t.Fatalf("StopUpload(A) did not keep only slot B: %+v", afterStopA.Slots())
	}
	if err := dual.UploadIfEnrolled(t.Context(), snapA); err != ErrDenied {
		t.Fatalf("stopped slot A should be denied on UploadIfEnrolled, got %v", err)
	}
	if err := afterStopA.UploadIfEnrolled(t.Context(), snapB); err != nil {
		t.Fatalf("remaining slot B failed after stopping A: %v", err)
	}

	// 6. StopUpload for slot B removes last slot while STILL keeping admin/view intact.
	if err := StopUpload(loginB); err != nil {
		t.Fatalf("StopUpload(B) failed: %v", err)
	}
	afterStopB, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if afterStopB.CanUpload() || !afterStopB.CanAdmin() || !afterStopB.CanView() {
		t.Fatalf("StopUpload(B) should leave admin/view with 0 upload slots: %+v", afterStopB)
	}
}

func TestMultiSlotDifferentServersAndPinnedCerts(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	srv1Logic, err := NewServer([]byte(`[{"name":"F1","members":[{"name":"m1"}]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv1 := httptest.NewServer(srv1Logic)
	defer srv1.Close()

	srv2Logic, err := NewServer([]byte(`[{"name":"F2","members":[{"name":"m2"}]}]`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewUnstartedServer(srv2Logic)
	srv2.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv2.StartTLS()
	defer srv2.Close()
	pin2 := base64.RawURLEncoding.EncodeToString(der)

	const login1 = "one@example.invalid"
	const login2 = "two@example.invalid"

	inv1, err := srv1Logic.Invite("F1", "m1", login1, false)
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := srv2Logic.Invite("F2", "m2", login2, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := Join(t.Context(), srv1.URL, inv1, login1); err != nil {
		t.Fatalf("join server 1 failed: %v", err)
	}
	// Wrong cert on server 2 must fail and leave server 1 intact.
	if err := Join(t.Context(), srv2.URL, inv2+".invalidcert", login2); err == nil {
		t.Fatal("accepted invalid cert on second server")
	}
	// Valid pinned cert on server 2 succeeds alongside server 1.
	if err := Join(t.Context(), srv2.URL, inv2+"."+pin2, login2); err != nil {
		t.Fatalf("join server 2 with pinned cert failed: %v", err)
	}

	client, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(client.Slots()) != 2 {
		t.Fatalf("expected 2 slots across 2 servers, got %d", len(client.Slots()))
	}
	now = time.Now().Add(time.Second)
	p1, err := client.Check(t.Context(), login1, now)
	if err != nil {
		t.Fatalf("check login1 on server 1 failed: %v", err)
	}
	p2, err := client.Check(t.Context(), login2, now)
	if err != nil {
		t.Fatalf("check login2 on server 2 failed: %v", err)
	}

	s1 := weekly(now, now.Add(time.Hour), 15, 2)
	s1.Windows[0].Codes = []string{p1.Code}
	s1.Windows[0].Incomplete = true
	s1.Binding = LoginBinding(login1)
	s1.PermitBinding = p1.Binding()
	if err := client.UploadIfEnrolled(t.Context(), s1); err != nil {
		t.Fatalf("upload 1 failed: %v", err)
	}

	s2 := weekly(now, now.Add(time.Hour), 25, 5)
	s2.Windows[0].Codes = []string{p2.Code}
	s2.Windows[0].Incomplete = true
	s2.Binding = LoginBinding(login2)
	s2.PermitBinding = p2.Binding()
	if err := client.UploadIfEnrolled(t.Context(), s2); err != nil {
		t.Fatalf("upload 2 failed: %v", err)
	}

	rep1, err := srv1Logic.report(srv1Logic.groups["F1"], now)
	if err != nil || len(rep1.Pools) != 1 || rep1.Pools[0].Total.USD() != 2 {
		t.Fatalf("server 1 report mismatch: %+v %v", rep1, err)
	}
	rep2, err := srv2Logic.report(srv2Logic.groups["F2"], now)
	if err != nil || len(rep2.Pools) != 1 || rep2.Pools[0].Total.USD() != 5 {
		t.Fatalf("server 2 report mismatch: %+v %v", rep2, err)
	}
}

func stringsCut(s, sep string) (string, string, bool) {
	idx := bytes.Index([]byte(s), []byte(sep))
	if idx < 0 {
		return s, "", false
	}
	return s[:idx], s[idx+len(sep):], true
}
