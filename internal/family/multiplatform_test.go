package family

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeSignedPlatformReleaseFixture(t *testing.T, dir, version, platform string, payload []byte, priv ed25519.PrivateKey) updateRelease {
	t.Helper()
	agyDir := filepath.Join(dir, "updates", "agy")
	if err := os.MkdirAll(agyDir, 0700); err != nil {
		t.Fatal(err)
	}
	binFile := updateBinaryFile(version, platform)
	if err := os.WriteFile(filepath.Join(agyDir, binFile), payload, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	msg := releaseSignMessageFor(platform, "agy", version, int64(len(payload)), sumHex)
	sigHex := hex.EncodeToString(ed25519.Sign(priv, msg))
	rel := updateRelease{
		Client:    "agy",
		Version:   version,
		SHA256:    sumHex,
		Size:      int64(len(payload)),
		Signature: sigHex,
	}
	descName := version + ".json"
	if platform != defaultUpdatePlatform {
		rel.Platform = platform
		descName = version + "-" + platform + ".json"
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, descName), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return rel
}

func TestMultiPlatformUpdateRoutingAndIntegrity(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	manager.SetReleasePublicKey(hex.EncodeToString(pub))

	// Legacy Windows 0.4.16 descriptor without "platform" field must remain
	// byte-for-byte compatible with the original signing domain.
	win0416Body := []byte("win-0.4.16-binary")
	relWin0416 := writeSignedPlatformReleaseFixture(t, dir, "0.4.16", "windows-amd64", win0416Body, priv)
	if relWin0416.Platform != "" {
		t.Fatalf("windows-amd64 release should omit platform, got %q", relWin0416.Platform)
	}
	rawWin0416Desc, err := os.ReadFile(filepath.Join(dir, "updates", "agy", "0.4.16.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawWin0416Desc, []byte(`"platform"`)) {
		t.Fatalf("windows-amd64 descriptor unexpectedly contains platform field: %s", rawWin0416Desc)
	}

	// Verify exact byte-for-byte signing message for windows-amd64.
	expectedWinMsg := fmt.Appendf(nil, "magpie-family-plugin/windows-amd64/v1\nagy\n0.4.16\n%d\n%s\n", len(win0416Body), relWin0416.SHA256)
	if !bytes.Equal(releaseSignMessage("agy", "0.4.16", relWin0416.Size, relWin0416.SHA256), expectedWinMsg) {
		t.Fatal("windows-amd64 releaseSignMessage drifted from original format")
	}
	if !bytes.Equal(releaseSignMessageFor("windows-amd64", "agy", "0.4.16", relWin0416.Size, relWin0416.SHA256), expectedWinMsg) {
		t.Fatal("windows-amd64 releaseSignMessageFor drifted from original format")
	}

	// Coexisting 0.4.17 releases across all three platforms.
	win0417Body := []byte("win-0.4.17-pe-binary")
	arm0417Body := []byte("mac-0.4.17-arm64-macho")
	amd0417Body := []byte("mac-0.4.17-amd64-macho")
	relWin0417 := writeSignedPlatformReleaseFixture(t, dir, "0.4.17", "windows-amd64", win0417Body, priv)
	relArm0417 := writeSignedPlatformReleaseFixture(t, dir, "0.4.17", "darwin-arm64", arm0417Body, priv)
	relAmd0417 := writeSignedPlatformReleaseFixture(t, dir, "0.4.17", "darwin-amd64", amd0417Body, priv)

	// Also seed Mac 0.4.16 releases so Mac clients can verify on 0.4.16 and get upgraded to 0.4.17.
	arm0416Body := []byte("mac-0.4.16-arm64-macho")
	amd0416Body := []byte("mac-0.4.16-amd64-macho")
	relArm0416 := writeSignedPlatformReleaseFixture(t, dir, "0.4.16", "darwin-arm64", arm0416Body, priv)
	relAmd0416 := writeSignedPlatformReleaseFixture(t, dir, "0.4.16", "darwin-amd64", amd0416Body, priv)

	// Poisoned/mismatched descriptors must be ignored by readPolicy().
	agyDir := filepath.Join(dir, "updates", "agy")
	badMacBody := []byte("bad-mac-missing-platform")
	_ = os.WriteFile(filepath.Join(agyDir, "0.4.19-darwin-arm64"), badMacBody, 0600)
	badMacNoPlat, _ := json.Marshal(updateRelease{
		Client: "agy", Version: "0.4.19", Size: int64(len(badMacBody)), SHA256: digest(string(badMacBody)), Signature: strings.Repeat("a", 128),
	})
	_ = os.WriteFile(filepath.Join(agyDir, "0.4.19-darwin-arm64.json"), badMacNoPlat, 0600)

	badMacWrongPlat, _ := json.Marshal(updateRelease{
		Client: "agy", Version: "0.4.19", Platform: "darwin-amd64", Size: int64(len(badMacBody)), SHA256: digest(string(badMacBody)), Signature: strings.Repeat("a", 128),
	})
	_ = os.WriteFile(filepath.Join(agyDir, "0.4.19-darwin-arm64.json"), badMacWrongPlat, 0600)

	badWinWrongPlat, _ := json.Marshal(updateRelease{
		Client: "agy", Version: "0.4.19", Platform: "darwin-arm64", Size: int64(len(badMacBody)), SHA256: digest(string(badMacBody)), Signature: strings.Repeat("a", 128),
	})
	_ = os.WriteFile(filepath.Join(agyDir, "0.4.19.exe"), badMacBody, 0600)
	_ = os.WriteFile(filepath.Join(agyDir, "0.4.19.json"), badWinWrongPlat, 0600)

	// Windows-only 0.4.18 release must NOT be offered to Mac clients.
	writeSignedPlatformReleaseFixture(t, dir, "0.4.18", "windows-amd64", []byte("win-0.4.18-only"), priv)

	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-MP","revision":0}`)
	policy, err := (&Server{dir: dir}).readPolicy()
	if err != nil {
		t.Fatalf("readPolicy failed: %v", err)
	}
	if policy.releaseFor("agy", "darwin-arm64", "0.4.19") != nil || policy.releaseFor("agy", "windows-amd64", "0.4.19") != nil {
		t.Fatal("mismatched platform descriptors should have been ignored")
	}
	if got := policy.releaseFor("agy", "windows-amd64", "0.4.17"); got == nil || got.SHA256 != relWin0417.SHA256 {
		t.Fatalf("windows-amd64 0.4.17 mismatch: %+v", got)
	}
	if got := policy.releaseFor("agy", "darwin-arm64", "0.4.17"); got == nil || got.SHA256 != relArm0417.SHA256 {
		t.Fatalf("darwin-arm64 0.4.17 mismatch: %+v", got)
	}
	if got := policy.releaseFor("agy", "darwin-amd64", "0.4.17"); got == nil || got.SHA256 != relAmd0417.SHA256 {
		t.Fatalf("darwin-amd64 0.4.17 mismatch: %+v", got)
	}
	st := policy.status()
	if !slices.Equal(st.Releases["agy"], []string{"0.4.18", "0.4.17", "0.4.16"}) {
		t.Fatalf("policy.status() releases should be deduplicated and sorted desc, got %v", st.Releases["agy"])
	}

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	rev := 1
	enroll := func(email string) (string, Permit) {
		t.Helper()
		res := adminCall(fmt.Sprintf(`{"action":"add","email":%q,"source":"direct","intent":"renew","revision":%d,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`, email, rev))
		rev = res.Revision
		manager.service.Now = func() time.Time { return now }
		res = adminCall(fmt.Sprintf(`{"action":"invite","email":%q,"revision":%d}`, email, rev))
		rev = res.Revision
		proof := identityTag(res.Invite[:64], email)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+proof)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("redeem %s failed: %d", email, rec.Code)
		}
		var out redemption
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Upload, out.Permit
	}

	tokWin, _ := enroll("win@example.invalid")
	tokArm, permitArm := enroll("arm@example.invalid")
	tokAmd, _ := enroll("amd@example.invalid")

	// Pin selected=0.4.17 so all three platforms upgrade from 0.4.16 -> 0.4.17.
	res := adminCall(fmt.Sprintf(`{"action":"policy","revision":%d,"selections":{"agy":"0.4.17"}}`, rev))
	rev = res.Revision

	doPolicy := func(token, platform string, rel updateRelease, sendPlatformHeader bool) *httptest.ResponseRecorder {
		t.Helper()
		okTrue := true
		body, _ := json.Marshal(clientHello{Client: "agy", Version: rel.Version, State: "waiting", BinaryHash: rel.SHA256, ManifestOK: &okTrue})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrClientVersion, rel.Version)
		if sendPlatformHeader {
			req.Header.Set(hdrClientPlatform, platform)
		}
		req.Header.Set(hdrClientHash, rel.SHA256)
		// Sign via release:<size> to verify platform-scoped release domain too.
		req.Header.Set(hdrClientManifestHash, fmt.Sprintf("release:%d", rel.Size))
		req.Header.Set(hdrClientManifestSig, rel.Signature)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	doUpdate := func(token, platform string, sendPlatformHeader bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		if sendPlatformHeader {
			req.Header.Set(hdrClientPlatform, platform)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	cases := []struct {
		name               string
		token              string
		platform           string
		sendHeaderOnPolicy bool
		sendHeaderOnUpdate bool
		installed          updateRelease
		expectedOffer      updateRelease
		expectedBody       []byte
		expectedDisp       string
	}{
		{"windows_legacy_no_header", tokWin, "windows-amd64", false, false, relWin0416, relWin0417, win0417Body, "family-plugin.exe"},
		{"darwin_arm64_with_header", tokArm, "darwin-arm64", true, true, relArm0416, relArm0417, arm0417Body, "family-plugin-darwin-arm64"},
		{"darwin_amd64_fallback_slot_platform", tokAmd, "darwin-amd64", true, false, relAmd0416, relAmd0417, amd0417Body, "family-plugin-darwin-amd64"},
	}

	for _, tc := range cases {
		rec := doPolicy(tc.token, tc.platform, tc.installed, tc.sendHeaderOnPolicy)
		if rec.Code != 200 {
			t.Fatalf("%s /v1/policy got %d (integrity=%q)", tc.name, rec.Code, rec.Header().Get(hdrIntegrityResult))
		}
		var pol clientPolicy
		if err := decode(rec.Body.Bytes(), &pol); err != nil {
			t.Fatalf("%s clientPolicy strict decode failed: %v (%s)", tc.name, err, rec.Body.String())
		}
		if pol.Update == nil || pol.Update.Version != tc.expectedOffer.Version || pol.Update.SHA256 != tc.expectedOffer.SHA256 {
			t.Fatalf("%s offered wrong update: %+v, want %+v", tc.name, pol.Update, tc.expectedOffer)
		}
		if tc.platform == "windows-amd64" && pol.Update.Platform != "" {
			t.Fatalf("%s windows offer should omit platform, got %q", tc.name, pol.Update.Platform)
		}
		if tc.platform != "windows-amd64" && pol.Update.Platform != tc.platform {
			t.Fatalf("%s mac offer platform = %q, want %q", tc.name, pol.Update.Platform, tc.platform)
		}

		upd := doUpdate(tc.token, tc.platform, tc.sendHeaderOnUpdate)
		if upd.Code != 200 {
			t.Fatalf("%s /v1/update got %d", tc.name, upd.Code)
		}
		if upd.Header().Get("X-Magpie-Update-Version") != "0.4.17" {
			t.Fatalf("%s missing X-Magpie-Update-Version", tc.name)
		}
		if upd.Body.String() != string(tc.expectedBody) {
			t.Fatalf("%s /v1/update returned wrong binary body %q, want %q", tc.name, upd.Body.String(), tc.expectedBody)
		}
	}

	// Cross-check manifest-domain verification on darwin-arm64 /v1/usage.
	mh := digest("darwin-arm64-manifest-0.4.17")
	msig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.17", relArm0417.SHA256, mh)))
	snapRaw, _ := json.Marshal(makeIntegrityTestSnapshot(now, permitArm))
	usageReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/usage", bytes.NewReader(snapRaw))
	usageReq.RemoteAddr = "127.0.0.1:50001"
	usageReq.Header.Set("Authorization", "Bearer "+tokArm)
	usageReq.Header.Set("Content-Type", "application/json")
	usageReq.Header.Set(hdrClientVersion, "0.4.17")
	usageReq.Header.Set(hdrClientPlatform, "darwin-arm64")
	usageReq.Header.Set(hdrClientHash, relArm0417.SHA256)
	usageReq.Header.Set(hdrClientManifestHash, mh)
	usageReq.Header.Set(hdrClientManifestSig, msig)
	usageRec := httptest.NewRecorder()
	manager.ServeHTTP(usageRec, usageReq)
	if usageRec.Code != http.StatusNoContent {
		t.Fatalf("darwin-arm64 manifest-verified /v1/usage got %d (integrity=%q)", usageRec.Code, usageRec.Header().Get(hdrIntegrityResult))
	}

	// Cross-platform mismatch must be hard rejected with 403 and must NOT flip slot platform.
	if rec := doPolicy(tokWin, "darwin-arm64", relWin0416, true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("windows binary with darwin-arm64 header got %d/%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := doPolicy(tokWin, "windows-amd64", relArm0416, true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("darwin-arm64 binary with windows-amd64 header got %d/%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	if rec := doPolicy(tokArm, "darwin-amd64", relArm0416, true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
		t.Fatalf("darwin-arm64 binary with darwin-amd64 header got %d/%q, want 403/rejected", rec.Code, rec.Header().Get(hdrIntegrityResult))
	}
	// Verify tokWin slot platform remained default ("").
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	var winSlot deviceAccess
	for _, r := range records {
		for _, s := range r.slots() {
			if s.Upload == digest(tokWin) {
				winSlot = s
			}
		}
	}
	unlock()
	if winSlot.Platform != "" {
		t.Fatalf("rejected spoof request mutated win slot platform to %q", winSlot.Platform)
	}

	// Invalid platform headers must be rejected cleanly.
	for _, badPlat := range []string{"linux-amd64", "DARWIN-ARM64", "../windows-amd64"} {
		if rec := doPolicy(tokArm, badPlat, relArm0416, true); rec.Code != http.StatusForbidden || rec.Header().Get(hdrIntegrityResult) != "rejected" {
			t.Fatalf("invalid platform %q on /v1/policy got %d/%q, want 403/rejected", badPlat, rec.Code, rec.Header().Get(hdrIntegrityResult))
		}
		if upd := doUpdate(tokArm, badPlat, true); upd.Code != http.StatusBadRequest {
			t.Fatalf("invalid platform %q on /v1/update got %d, want 400", badPlat, upd.Code)
		}
	}

	// When selected=0.4.18 (Windows-only), Mac 0.4.17 receives Update == nil (never a .exe).
	adminCall(fmt.Sprintf(`{"action":"policy","revision":%d,"selections":{"agy":"0.4.18"}}`, rev))
	macCheck := doPolicy(tokArm, "darwin-arm64", relArm0417, true)
	if macCheck.Code != 200 {
		t.Fatalf("darwin-arm64 0.4.17 policy under windows-only 0.4.18 got %d", macCheck.Code)
	}
	var macPol clientPolicy
	if err := decode(macCheck.Body.Bytes(), &macPol); err != nil {
		t.Fatal(err)
	}
	if macPol.Update != nil {
		t.Fatalf("darwin-arm64 client was erroneously offered %+v for windows-only 0.4.18", macPol.Update)
	}
}
