package family

import (
	"archive/zip"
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
	"strings"
	"testing"
	"time"
)

func TestManifestSignMessageV2Format(t *testing.T) {
	binHash := strings.Repeat("AB", 32)
	manifestHash := strings.Repeat("CD", 32)
	got := manifestSignMessageV2("agy", "0.4.23", "darwin-arm64", binHash, manifestHash)
	want := fmt.Appendf(nil, "agy-family-usage/manifest/v2\nagy\n0.4.23\ndarwin-arm64\n%s\n%s\n",
		strings.ToLower(binHash), strings.ToLower(manifestHash))
	if !bytes.Equal(got, want) {
		t.Fatalf("manifestSignMessageV2 mismatch:\ngot:  %q\nwant: %q", string(got), string(want))
	}

	// Empty platform normalizes to defaultUpdatePlatform (windows-amd64).
	gotWin := manifestSignMessageV2("agy", "0.4.23", "", binHash, manifestHash)
	wantWin := fmt.Appendf(nil, "agy-family-usage/manifest/v2\nagy\n0.4.23\nwindows-amd64\n%s\n%s\n",
		strings.ToLower(binHash), strings.ToLower(manifestHash))
	if !bytes.Equal(gotWin, wantWin) {
		t.Fatalf("manifestSignMessageV2 default platform mismatch:\ngot:  %q\nwant: %q", string(gotWin), string(wantWin))
	}
}

func TestVerifyManifestOrReleaseSignatureManifestV2AndV1Cutoff(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	binSum := sha256.Sum256([]byte("official-binary-payload"))
	binHash := hex.EncodeToString(binSum[:])
	mhSum := sha256.Sum256([]byte("canonical-manifest-table"))
	mh := hex.EncodeToString(mhSum[:])

	signV1 := func(ver string) string {
		return hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", ver, binHash, mh)))
	}
	signV2 := func(ver, platform string) string {
		return hex.EncodeToString(ed25519.Sign(priv, manifestSignMessageV2("agy", ver, platform, binHash, mh)))
	}

	t.Run("v0.4.23_v2_passes_across_platforms", func(t *testing.T) {
		cases := []struct {
			name         string
			relPlatform  string
			signPlatform string
		}{
			{"windows_omitted_platform", "", "windows-amd64"},
			{"windows_explicit_platform", "windows-amd64", "windows-amd64"},
			{"darwin_arm64", "darwin-arm64", "darwin-arm64"},
			{"darwin_amd64", "darwin-amd64", "darwin-amd64"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rel := updateRelease{
					Client:   "agy",
					Version:  "0.4.23",
					Platform: tc.relPlatform,
					SHA256:   binHash,
				}
				if !verifyManifestOrReleaseSignature(pub, rel, mh, signV2("0.4.23", tc.signPlatform)) {
					t.Fatalf("expected v0.4.23 manifest/v2 signature to verify for %s", tc.name)
				}
			})
		}
	})

	t.Run("v0.4.23_cross_platform_v2_rejected", func(t *testing.T) {
		relArm := updateRelease{
			Client:   "agy",
			Version:  "0.4.23",
			Platform: "darwin-arm64",
			SHA256:   binHash,
		}
		if verifyManifestOrReleaseSignature(pub, relArm, mh, signV2("0.4.23", "darwin-amd64")) {
			t.Fatal("expected darwin-amd64 v2 signature to be rejected for darwin-arm64 release")
		}
		if verifyManifestOrReleaseSignature(pub, relArm, mh, signV2("0.4.23", "windows-amd64")) {
			t.Fatal("expected windows-amd64 v2 signature to be rejected for darwin-arm64 release")
		}

		relWin := updateRelease{
			Client:  "agy",
			Version: "0.4.23",
			SHA256:  binHash,
		}
		if verifyManifestOrReleaseSignature(pub, relWin, mh, signV2("0.4.23", "darwin-arm64")) {
			t.Fatal("expected darwin-arm64 v2 signature to be rejected for windows-amd64 release")
		}
	})

	t.Run("v0.4.23_and_above_v1_downgrade_rejected", func(t *testing.T) {
		for _, ver := range []string{"0.4.23", "0.4.24", "0.5.0"} {
			for _, plat := range []string{"", "windows-amd64", "darwin-arm64", "darwin-amd64"} {
				rel := updateRelease{
					Client:   "agy",
					Version:  ver,
					Platform: plat,
					SHA256:   binHash,
				}
				if verifyManifestOrReleaseSignature(pub, rel, mh, signV1(ver)) {
					t.Fatalf("expected manifest/v1 signature to be rejected for v%s platform=%q", ver, plat)
				}
			}
		}
	})

	t.Run("v0.4.22_v1_fallback_passes_and_v2_passes", func(t *testing.T) {
		for _, plat := range []string{"", "windows-amd64", "darwin-arm64", "darwin-amd64"} {
			rel := updateRelease{
				Client:   "agy",
				Version:  "0.4.22",
				Platform: plat,
				SHA256:   binHash,
			}
			if !verifyManifestOrReleaseSignature(pub, rel, mh, signV1("0.4.22")) {
				t.Fatalf("expected v0.4.22 manifest/v1 fallback to pass for platform=%q", plat)
			}
			if !verifyManifestOrReleaseSignature(pub, rel, mh, signV2("0.4.22", rel.effectivePlatform())) {
				t.Fatalf("expected v0.4.22 manifest/v2 to pass for platform=%q", plat)
			}
		}
	})

	t.Run("invalid_version_never_falls_back_to_v1", func(t *testing.T) {
		for _, badVer := range []string{"", "dev", "0.4"} {
			rel := updateRelease{
				Client:  "agy",
				Version: badVer,
				SHA256:  binHash,
			}
			if verifyManifestOrReleaseSignature(pub, rel, mh, signV1(badVer)) {
				t.Fatalf("expected invalid version %q not to fall back to manifest/v1", badVer)
			}
		}
	})

	t.Run("staged_release_descriptor_path_unchanged", func(t *testing.T) {
		for _, tc := range []struct {
			ver  string
			plat string
		}{
			{"0.4.22", "windows-amd64"},
			{"0.4.23", "windows-amd64"},
			{"0.4.23", "darwin-arm64"},
		} {
			rel := updateRelease{
				Client:   "agy",
				Version:  tc.ver,
				Platform: tc.plat,
				SHA256:   binHash,
				Size:     4096,
			}
			relMsg := releaseSignMessageFor(rel.effectivePlatform(), rel.Client, rel.Version, rel.Size, rel.SHA256)
			relSig := hex.EncodeToString(ed25519.Sign(priv, relMsg))
			if !verifyManifestOrReleaseSignature(pub, rel, "release:4096", relSig) {
				t.Fatalf("expected staged release:<size> signature to pass for v%s %s", tc.ver, tc.plat)
			}
			if verifyManifestOrReleaseSignature(pub, rel, "release:4097", relSig) {
				t.Fatalf("expected mismatched staged release:<size> to fail for v%s %s", tc.ver, tc.plat)
			}
		}
	})
}

func setupManifestV2IntegrationFixture(t *testing.T) (*Managed, ed25519.PrivateKey, time.Time, string, Permit) {
	t.Helper()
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

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	adminCall := func(body string) AdminResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/admin", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+manager.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", adminMediaType)
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin call failed: %d %s", rec.Code, rec.Body.String())
		}
		var out AdminResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	adminCall(`{"action":"create","name":"Family-V2","revision":0}`)
	adminCall(`{"action":"add","email":"member@example.invalid","source":"direct","intent":"renew","revision":1,"term":{"start":"2026-12-01","end":"2027-01-01","fen":1000,"product":"Ultra"}}`)
	manager.service.Now = func() time.Time { return now }

	inv := adminCall(`{"action":"invite","email":"member@example.invalid","revision":2}`)
	proof := identityTag(inv.Invite[:64], "member@example.invalid")
	redeemReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/redeem", nil)
	redeemReq.RemoteAddr = "127.0.0.1:50001"
	redeemReq.Header.Set("Authorization", "Bearer "+proof)
	redeemRec := httptest.NewRecorder()
	manager.ServeHTTP(redeemRec, redeemReq)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem failed: %d", redeemRec.Code)
	}
	var redeemed redemption
	if err := json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil {
		t.Fatal(err)
	}
	return manager, priv, now, redeemed.Upload, redeemed.Permit
}

func readSingleDeviceSlot(t *testing.T, manager *Managed) deviceAccess {
	t.Helper()
	records, unlock, err := manager.service.lockAccess()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, rec := range records {
		if slots := rec.slots(); len(slots) > 0 {
			return slots[0]
		}
	}
	t.Fatal("expected at least one device slot")
	return deviceAccess{}
}

func TestManifestV2CoreEndpointsIntegration(t *testing.T) {
	doClientRequest := func(manager *Managed, uploadToken, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496"+path, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+uploadToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set(edgeProxyHeader, edgeMemberProxy)
		req.Header.Set("X-Real-IP", "198.51.100.77")
		req.Header.Set("X-Forwarded-For", "198.51.100.77")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	t.Run("v0.4.23_manifest_v2_passes_policy_check_usage_and_stays_verified", func(t *testing.T) {
		for _, platform := range []string{"windows-amd64", "darwin-arm64"} {
			t.Run(platform, func(t *testing.T) {
				manager, priv, now, uploadToken, permit := setupManifestV2IntegrationFixture(t)
				rel := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", platform, []byte("official-0.4.23-"+platform), priv)
				mhSum := sha256.Sum256([]byte("manifest-0.4.23-" + platform))
				mh := hex.EncodeToString(mhSum[:])
				sigV2 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessageV2("agy", "0.4.23", platform, rel.SHA256, mh)))

				hdrs := map[string]string{
					hdrClientVersion:      "0.4.23",
					hdrClientPlatform:     platform,
					hdrClientHash:         rel.SHA256,
					hdrClientManifestHash: mh,
					hdrClientManifestSig:  sigV2,
				}
				okTrue := true
				hello := clientHello{
					Client:     "agy",
					Version:    "0.4.23",
					State:      "sent",
					BinaryHash: rel.SHA256,
					ManifestOK: &okTrue,
				}

				if rec := doClientRequest(manager, uploadToken, "/v1/policy", hello, hdrs); rec.Code != http.StatusOK {
					t.Fatalf("/v1/policy got %d (integrity=%q, body=%s), want 200", rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Body.String())
				}
				if rec := doClientRequest(manager, uploadToken, "/v1/check", nil, hdrs); rec.Code != http.StatusOK {
					t.Fatalf("/v1/check got %d (integrity=%q, body=%s), want 200", rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Body.String())
				}
				if rec := doClientRequest(manager, uploadToken, "/v1/usage", makeIntegrityTestSnapshot(now, permit), hdrs); rec.Code != http.StatusNoContent {
					t.Fatalf("/v1/usage got %d (integrity=%q, body=%s), want 204", rec.Code, rec.Header().Get(hdrIntegrityResult), rec.Body.String())
				}

				slot := readSingleDeviceSlot(t, manager)
				if slot.IntegrityStatus != integrityStatusVerified {
					t.Fatalf("slot IntegrityStatus = %q, want %q (reason=%q)", slot.IntegrityStatus, integrityStatusVerified, slot.IntegrityReason)
				}
				if slot.IntegrityRejectCount != 0 {
					t.Fatalf("slot IntegrityRejectCount = %d, want 0", slot.IntegrityRejectCount)
				}
			})
		}
	})

	t.Run("v0.4.23_manifest_v1_downgrade_returns_403_and_records_tampered", func(t *testing.T) {
		manager, priv, now, uploadToken, permit := setupManifestV2IntegrationFixture(t)
		rel := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", "darwin-arm64", []byte("official-0.4.23-arm64"), priv)
		mhSum := sha256.Sum256([]byte("manifest-0.4.23-downgrade"))
		mh := hex.EncodeToString(mhSum[:])
		sigV1 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.23", rel.SHA256, mh)))

		hdrs := map[string]string{
			hdrClientVersion:      "0.4.23",
			hdrClientPlatform:     "darwin-arm64",
			hdrClientHash:         rel.SHA256,
			hdrClientManifestHash: mh,
			hdrClientManifestSig:  sigV1,
		}
		okTrue := true
		hello := clientHello{
			Client:     "agy",
			Version:    "0.4.23",
			State:      "sent",
			BinaryHash: rel.SHA256,
			ManifestOK: &okTrue,
		}

		if rec := doClientRequest(manager, uploadToken, "/v1/policy", hello, hdrs); rec.Code != http.StatusForbidden {
			t.Fatalf("downgraded /v1/policy got %d, want 403", rec.Code)
		}
		if rec := doClientRequest(manager, uploadToken, "/v1/check", nil, hdrs); rec.Code != http.StatusForbidden {
			t.Fatalf("downgraded /v1/check got %d, want 403", rec.Code)
		}
		if rec := doClientRequest(manager, uploadToken, "/v1/usage", makeIntegrityTestSnapshot(now, permit), hdrs); rec.Code != http.StatusForbidden {
			t.Fatalf("downgraded /v1/usage got %d, want 403", rec.Code)
		}

		slot := readSingleDeviceSlot(t, manager)
		if slot.IntegrityStatus != integrityStatusTampered {
			t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusTampered)
		}
		if slot.IntegrityRejectCount == 0 {
			t.Fatal("expected IntegrityRejectCount > 0 after downgraded v1 requests")
		}
	})

	t.Run("v0.4.23_cross_platform_v2_mismatch_returns_403_and_records_tampered", func(t *testing.T) {
		manager, priv, _, uploadToken, _ := setupManifestV2IntegrationFixture(t)
		rel := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", "darwin-arm64", []byte("official-0.4.23-arm64"), priv)
		mhSum := sha256.Sum256([]byte("manifest-0.4.23-cross-plat"))
		mh := hex.EncodeToString(mhSum[:])
		// Signature bound to darwin-amd64 replayed against darwin-arm64 release.
		wrongPlatSig := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessageV2("agy", "0.4.23", "darwin-amd64", rel.SHA256, mh)))

		hdrs := map[string]string{
			hdrClientVersion:      "0.4.23",
			hdrClientPlatform:     "darwin-arm64",
			hdrClientHash:         rel.SHA256,
			hdrClientManifestHash: mh,
			hdrClientManifestSig:  wrongPlatSig,
		}
		if rec := doClientRequest(manager, uploadToken, "/v1/check", nil, hdrs); rec.Code != http.StatusForbidden {
			t.Fatalf("cross-platform /v1/check got %d, want 403", rec.Code)
		}
		slot := readSingleDeviceSlot(t, manager)
		if slot.IntegrityStatus != integrityStatusTampered {
			t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusTampered)
		}
	})

	t.Run("v0.4.22_historical_manifest_v1_passes_policy_check_usage", func(t *testing.T) {
		manager, priv, now, uploadToken, permit := setupManifestV2IntegrationFixture(t)
		rel := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.22", "windows-amd64", []byte("official-0.4.22-win"), priv)
		mhSum := sha256.Sum256([]byte("manifest-0.4.22-win"))
		mh := hex.EncodeToString(mhSum[:])
		sigV1 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.22", rel.SHA256, mh)))

		hdrs := map[string]string{
			hdrClientVersion:      "0.4.22",
			hdrClientPlatform:     "windows-amd64",
			hdrClientHash:         rel.SHA256,
			hdrClientManifestHash: mh,
			hdrClientManifestSig:  sigV1,
		}
		okTrue := true
		hello := clientHello{
			Client:     "agy",
			Version:    "0.4.22",
			State:      "sent",
			BinaryHash: rel.SHA256,
			ManifestOK: &okTrue,
		}

		if rec := doClientRequest(manager, uploadToken, "/v1/policy", hello, hdrs); rec.Code != http.StatusOK {
			t.Fatalf("v0.4.22 /v1/policy got %d, want 200", rec.Code)
		}
		if rec := doClientRequest(manager, uploadToken, "/v1/check", nil, hdrs); rec.Code != http.StatusOK {
			t.Fatalf("v0.4.22 /v1/check got %d, want 200", rec.Code)
		}
		if rec := doClientRequest(manager, uploadToken, "/v1/usage", makeIntegrityTestSnapshot(now, permit), hdrs); rec.Code != http.StatusNoContent {
			t.Fatalf("v0.4.22 /v1/usage got %d, want 204", rec.Code)
		}

		slot := readSingleDeviceSlot(t, manager)
		if slot.IntegrityStatus != integrityStatusVerified {
			t.Fatalf("slot IntegrityStatus = %q, want %q", slot.IntegrityStatus, integrityStatusVerified)
		}
		if slot.IntegrityRejectCount != 0 {
			t.Fatalf("slot IntegrityRejectCount = %d, want 0", slot.IntegrityRejectCount)
		}
	})
}

func writeSignedBundleZipFixture(t *testing.T, dir, version, platform, schema string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	manifestJSON, err := json.Marshal(map[string]any{
		"schema":   schema,
		"client":   "agy",
		"version":  version,
		"platform": effectiveUpdatePlatform(platform),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(manifestJSON); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	bundlePath := filepath.Join(dir, "updates", "agy", updateBundleFile(version, platform))
	if err := os.WriteFile(bundlePath, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestManifestV2BridgeSteppingUpgradeAndAntiDeadlock(t *testing.T) {
	doPolicy := func(manager *Managed, token, version, platform string, rel updateRelease, sig string, mh string) *httptest.ResponseRecorder {
		t.Helper()
		okTrue := true
		body, _ := json.Marshal(clientHello{
			Client:     "agy",
			Version:    version,
			State:      "sent",
			BinaryHash: rel.SHA256,
			ManifestOK: &okTrue,
		})
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3496/v1/policy", bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(hdrClientVersion, version)
		req.Header.Set(hdrClientPlatform, platform)
		req.Header.Set(hdrClientHash, rel.SHA256)
		req.Header.Set(hdrClientManifestHash, mh)
		req.Header.Set(hdrClientManifestSig, sig)
		req.Header.Set(hdrManualUpgrade, "1")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	doUpdate := func(manager *Managed, token, platform string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:3496/v1/update", nil)
		req.RemoteAddr = "127.0.0.1:50001"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(hdrClientPlatform, platform)
		req.Header.Set("Accept", "application/zip, application/octet-stream")
		rec := httptest.NewRecorder()
		manager.ServeHTTP(rec, req)
		return rec
	}

	t.Run("two_step_bridge_0.4.21_to_0.4.22_v1_to_0.4.23_v2_all_platforms", func(t *testing.T) {
		for _, platform := range []string{"windows-amd64", "darwin-arm64", "darwin-amd64"} {
			t.Run(platform, func(t *testing.T) {
				manager, priv, _, uploadToken, _ := setupManifestV2IntegrationFixture(t)
				rel0421 := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.21", platform, []byte("official-0.4.21-"+platform), priv)
				rel0422 := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.22", platform, []byte("official-0.4.22-"+platform), priv)
				_ = writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", platform, []byte("official-0.4.23-"+platform), priv)

				zip0422 := writeSignedBundleZipFixture(t, manager.dir, "0.4.22", platform, "agy-family-usage/manifest/v1")
				zip0423 := writeSignedBundleZipFixture(t, manager.dir, "0.4.23", platform, manifestSchemaV2)

				// Step 1: 0.4.21 client reports in -> server converges target to 0.4.22 and serves v1 zip.
				mh21Sum := sha256.Sum256([]byte("manifest-0.4.21-" + platform))
				mh21 := hex.EncodeToString(mh21Sum[:])
				sig21 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.21", rel0421.SHA256, mh21)))

				polRec1 := doPolicy(manager, uploadToken, "0.4.21", platform, rel0421, sig21, mh21)
				if polRec1.Code != http.StatusOK {
					t.Fatalf("0.4.21 /v1/policy got %d: %s", polRec1.Code, polRec1.Body.String())
				}
				var pol1 clientPolicy
				if err := json.Unmarshal(polRec1.Body.Bytes(), &pol1); err != nil {
					t.Fatal(err)
				}
				if pol1.Update == nil || pol1.Update.Version != "0.4.22" {
					t.Fatalf("0.4.21 /v1/policy Update = %+v, want 0.4.22 bridge", pol1.Update)
				}
				if pol1.TargetVersion != "0.4.22" {
					t.Fatalf("0.4.21 /v1/policy TargetVersion = %q, want 0.4.22", pol1.TargetVersion)
				}

				updRec1 := doUpdate(manager, uploadToken, platform)
				if updRec1.Code != http.StatusOK {
					t.Fatalf("0.4.21 /v1/update got %d, want 200", updRec1.Code)
				}
				if updRec1.Header().Get("X-Magpie-Update-Version") != "0.4.22" {
					t.Fatalf("0.4.21 /v1/update version header = %q, want 0.4.22", updRec1.Header().Get("X-Magpie-Update-Version"))
				}
				if updRec1.Header().Get("Content-Type") != "application/zip" {
					t.Fatalf("0.4.21 /v1/update Content-Type = %q, want application/zip", updRec1.Header().Get("Content-Type"))
				}
				if !bytes.Equal(updRec1.Body.Bytes(), zip0422) {
					t.Fatalf("0.4.21 /v1/update did not return 0.4.22 v1 zip bundle")
				}

				// Step 2: Same device upgrades to 0.4.22 and reports in -> server offers 0.4.23 and serves v2 zip.
				mh22Sum := sha256.Sum256([]byte("manifest-0.4.22-" + platform))
				mh22 := hex.EncodeToString(mh22Sum[:])
				sig22 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.22", rel0422.SHA256, mh22)))

				polRec2 := doPolicy(manager, uploadToken, "0.4.22", platform, rel0422, sig22, mh22)
				if polRec2.Code != http.StatusOK {
					t.Fatalf("0.4.22 /v1/policy got %d: %s", polRec2.Code, polRec2.Body.String())
				}
				var pol2 clientPolicy
				if err := json.Unmarshal(polRec2.Body.Bytes(), &pol2); err != nil {
					t.Fatal(err)
				}
				if pol2.Update == nil || pol2.Update.Version != "0.4.23" {
					t.Fatalf("0.4.22 /v1/policy Update = %+v, want 0.4.23", pol2.Update)
				}
				if pol2.TargetVersion != "0.4.23" {
					t.Fatalf("0.4.22 /v1/policy TargetVersion = %q, want 0.4.23", pol2.TargetVersion)
				}

				updRec2 := doUpdate(manager, uploadToken, platform)
				if updRec2.Code != http.StatusOK {
					t.Fatalf("0.4.22 /v1/update got %d, want 200", updRec2.Code)
				}
				if updRec2.Header().Get("X-Magpie-Update-Version") != "0.4.23" {
					t.Fatalf("0.4.22 /v1/update version header = %q, want 0.4.23", updRec2.Header().Get("X-Magpie-Update-Version"))
				}
				if updRec2.Header().Get("Content-Type") != "application/zip" {
					t.Fatalf("0.4.22 /v1/update Content-Type = %q, want application/zip", updRec2.Header().Get("Content-Type"))
				}
				if !bytes.Equal(updRec2.Body.Bytes(), zip0423) {
					t.Fatalf("0.4.22 /v1/update did not return 0.4.23 v2 zip bundle")
				}
			})
		}
	})

	t.Run("missing_0.4.22_bridge_blocks_0.4.21_from_receiving_0.4.23_v2_or_raw_fallback", func(t *testing.T) {
		for _, platform := range []string{"windows-amd64", "darwin-arm64"} {
			t.Run(platform, func(t *testing.T) {
				manager, priv, _, uploadToken, _ := setupManifestV2IntegrationFixture(t)
				rel0421 := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.21", platform, []byte("official-0.4.21-"+platform), priv)
				_ = writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", platform, []byte("official-0.4.23-"+platform), priv)
				_ = writeSignedBundleZipFixture(t, manager.dir, "0.4.23", platform, manifestSchemaV2)

				mh21Sum := sha256.Sum256([]byte("manifest-0.4.21-nobridge-" + platform))
				mh21 := hex.EncodeToString(mh21Sum[:])
				sig21 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.21", rel0421.SHA256, mh21)))

				polRec := doPolicy(manager, uploadToken, "0.4.21", platform, rel0421, sig21, mh21)
				if polRec.Code != http.StatusOK {
					t.Fatalf("0.4.21 /v1/policy got %d: %s", polRec.Code, polRec.Body.String())
				}
				var pol clientPolicy
				if err := json.Unmarshal(polRec.Body.Bytes(), &pol); err != nil {
					t.Fatal(err)
				}
				if pol.Update != nil {
					t.Fatalf("expected nil Update for 0.4.21 when 0.4.22 bridge is missing, got %+v", pol.Update)
				}
				if pol.TargetVersion != "" {
					t.Fatalf("expected empty TargetVersion for 0.4.21 when 0.4.22 bridge is missing, got %q", pol.TargetVersion)
				}

				updRec := doUpdate(manager, uploadToken, platform)
				if updRec.Code != http.StatusNotFound {
					t.Fatalf("0.4.21 /v1/update without 0.4.22 bridge got %d (ct=%q), want 404 (no v2 zip and no raw binary fallback)",
						updRec.Code, updRec.Header().Get("Content-Type"))
				}
			})
		}
	})

	t.Run("missigned_0.4.22_manifest_v2_zip_blocked_for_0.4.21_client", func(t *testing.T) {
		manager, priv, _, uploadToken, _ := setupManifestV2IntegrationFixture(t)
		rel0421 := writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.21", "windows-amd64", []byte("official-0.4.21-win"), priv)
		_ = writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.22", "windows-amd64", []byte("official-0.4.22-win"), priv)
		_ = writeSignedPlatformReleaseFixture(t, manager.dir, "0.4.23", "windows-amd64", []byte("official-0.4.23-win"), priv)

		// Accidentally signed 0.4.22.zip with manifest/v2 instead of manifest/v1.
		_ = writeSignedBundleZipFixture(t, manager.dir, "0.4.22", "windows-amd64", manifestSchemaV2)
		_ = writeSignedBundleZipFixture(t, manager.dir, "0.4.23", "windows-amd64", manifestSchemaV2)

		mh21Sum := sha256.Sum256([]byte("manifest-0.4.21-v2bridge"))
		mh21 := hex.EncodeToString(mh21Sum[:])
		sig21 := hex.EncodeToString(ed25519.Sign(priv, manifestSignMessage("agy", "0.4.21", rel0421.SHA256, mh21)))

		polRec := doPolicy(manager, uploadToken, "0.4.21", "windows-amd64", rel0421, sig21, mh21)
		if polRec.Code != http.StatusOK {
			t.Fatalf("0.4.21 /v1/policy got %d", polRec.Code)
		}
		var pol clientPolicy
		if err := json.Unmarshal(polRec.Body.Bytes(), &pol); err != nil {
			t.Fatal(err)
		}
		if pol.Update != nil {
			t.Fatalf("expected nil Update when 0.4.22.zip is mis-signed as manifest/v2, got %+v", pol.Update)
		}

		updRec := doUpdate(manager, uploadToken, "windows-amd64")
		if updRec.Code != http.StatusNotFound {
			t.Fatalf("0.4.21 /v1/update with v2-signed 0.4.22.zip got %d (ct=%q), want 404",
				updRec.Code, updRec.Header().Get("Content-Type"))
		}
	})
}
