package family

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
)

const (
	defaultReleasePublicKeyHex = "3878f705a8b1f3c95e4b1436de7f3092c5d61b46d2a039bf8011835ef786da2e"
	minIntegrityVersion        = "0.4.6"
	// minManifestV2Version aligns with agy-family-usage DefaultManifestV2MinVersion.
	// Releases at or above this version must use platform-bound manifest/v2 signatures
	// and never fall back to legacy 5-field manifest/v1.
	minManifestV2Version = "0.4.23"

	integrityStatusVerified = "verified"
	integrityStatusLegacy   = "legacy"
	integrityStatusTampered = "tampered"

	hdrClientVersion      = "X-Magpie-Client-Version"
	hdrClientPlatform     = "X-Magpie-Client-Platform"
	hdrClientHash         = "X-Magpie-Client-Hash"
	hdrClientManifestHash = "X-Magpie-Client-Manifest-Hash"
	hdrClientManifestSig  = "X-Magpie-Client-Manifest-Sig"
	hdrIntegrityResult    = "X-Magpie-Integrity"
)

type integrityVerdict struct {
	Allowed         bool
	Status          string // "", "verified", "legacy", "tampered"
	Reason          string
	ObservedHash    string
	ObservedVersion string
	AttestVersion   string // "", "v1" — set only when dynamic attestation succeeds
	ShouldRecord    bool
	ChallengeStatus string // "", "challenge-required", "challenge-expired"
	NextChallenge   issuedChallenge
}

func (srv *Server) effectiveReleasePublicKey() (ed25519.PublicKey, bool) {
	hexKey := ""
	if srv != nil && srv.releasePublicKey != nil {
		if stored := srv.releasePublicKey.Load(); stored != nil {
			hexKey = strings.TrimSpace(*stored)
		}
	}
	if hexKey == "" {
		if envKey := strings.TrimSpace(os.Getenv("FAMILY_RELEASE_PUBLIC_KEY")); envKey != "" {
			hexKey = envKey
		} else {
			hexKey = defaultReleasePublicKeyHex
		}
	}
	raw, err := hex.DecodeString(hexKey)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(raw), true
}

func releaseSignMessage(client, version string, size int64, sha256Hex string) []byte {
	return releaseSignMessageFor(defaultUpdatePlatform, client, version, size, sha256Hex)
}

func releaseSignMessageFor(platform, client, version string, size int64, sha256Hex string) []byte {
	return fmt.Appendf(nil, "magpie-family-plugin/%s/v1\n%s\n%s\n%d\n%s\n",
		effectiveUpdatePlatform(platform), client, version, size, strings.ToLower(sha256Hex))
}

func manifestSignMessage(client, version, binarySHA256, manifestHash string) []byte {
	return fmt.Appendf(nil, "agy-family-usage/manifest/v1\n%s\n%s\n%s\n%s\n",
		client, version, strings.ToLower(binarySHA256), strings.ToLower(manifestHash))
}

func manifestSignMessageV2(client, version, platform, binarySHA256, manifestHash string) []byte {
	return fmt.Appendf(nil, "agy-family-usage/manifest/v2\n%s\n%s\n%s\n%s\n%s\n",
		client, version, effectiveUpdatePlatform(platform), strings.ToLower(binarySHA256), strings.ToLower(manifestHash))
}

func verifyReleaseSignature(pub ed25519.PublicKey, rel updateRelease) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(rel.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg := releaseSignMessageFor(rel.effectivePlatform(), rel.Client, rel.Version, rel.Size, rel.SHA256)
	return ed25519.Verify(pub, msg, sig)
}

func isUpgradeTransitionCandidate(allowlist officialAllowlist, policy storedPolicy, platform, hdrVer, hdrHash string) (updateRelease, string, bool) {
	if !validHex(hdrHash, 64) {
		return updateRelease{}, "", false
	}
	rel, okHash := allowlist.byPlatformHash[platform][hdrHash]
	if !okHash {
		return updateRelease{}, "", false
	}
	if hdrVer != "" && rel.Version != hdrVer {
		return updateRelease{}, "", false
	}
	latest := policy.latestFor("agy", platform)
	if latest == "" || compareUpdateVersions(latest, rel.Version) <= 0 {
		return updateRelease{}, "", false
	}
	return rel, latest, true
}

func isTransitionManifestIssues(issues []string) bool {
	if len(issues) == 0 {
		return false
	}
	for _, issue := range issues {
		switch strings.TrimSpace(issue) {
		case "manifest.json", "plugin.json", "hooks.json", "mcp_config.json", "panel.html",
			"prices.json", "agy-usage.exe", "agy-usage", "agy-usage-darwin-arm64", "agy-usage-darwin-amd64",
			"family-plugin.exe", "family-plugin-darwin-arm64", "family-plugin-darwin-amd64":
		default:
			return false
		}
	}
	return true
}

func upgradeTransitionReason(latest string) string {
	return fmt.Sprintf("插件已自动升级至最新版 v%s，请重新打开面板（或重启 Antigravity）完成切换", latest)
}

func verifyNewerOfficialReleaseSignature(pub ed25519.PublicKey, allowlist officialAllowlist, platform string, currentRel updateRelease, manifestHash, manifestSigHex string) (updateRelease, bool) {
	if len(pub) != ed25519.PublicKeySize {
		return updateRelease{}, false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(manifestSigHex))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return updateRelease{}, false
	}
	mh := strings.TrimSpace(manifestHash)
	sizeStr, hasRelPrefix := strings.CutPrefix(mh, "release:")
	var claimedSize int64
	if hasRelPrefix {
		sz, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || sz <= 0 {
			return updateRelease{}, false
		}
		claimedSize = sz
	} else if mh != "" {
		// Only accept empty or "release:<size>" manifest hashes from a staged hot-update race.
		return updateRelease{}, false
	}
	for _, candidate := range allowlist.byPlatformHash[platform] {
		if compareUpdateVersions(candidate.Version, currentRel.Version) <= 0 {
			continue
		}
		if hasRelPrefix && candidate.Size != claimedSize {
			continue
		}
		msg := releaseSignMessageFor(candidate.effectivePlatform(), candidate.Client, candidate.Version, candidate.Size, candidate.SHA256)
		if ed25519.Verify(pub, msg, sig) {
			return candidate, true
		}
	}
	return updateRelease{}, false
}

func verifyManifestOrReleaseSignature(pub ed25519.PublicKey, rel updateRelease, manifestHash, manifestSigHex string) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(manifestSigHex))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	mh := strings.TrimSpace(manifestHash)
	// Staged auto-updated binary verifies via its signed release descriptor
	// ("release:<size>") alongside local plugin-root manifest validation.
	if sizeStr, isRel := strings.CutPrefix(mh, "release:"); isRel {
		sz, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || sz != rel.Size {
			return false
		}
		msg := releaseSignMessageFor(rel.effectivePlatform(), rel.Client, rel.Version, rel.Size, rel.SHA256)
		return ed25519.Verify(pub, msg, sig)
	}
	if !validHex(mh, 64) {
		return false
	}
	msgV2 := manifestSignMessageV2(rel.Client, rel.Version, rel.effectivePlatform(), rel.SHA256, mh)
	if ed25519.Verify(pub, msgV2, sig) {
		return true
	}
	// Only allow fallback to legacy 5-field manifest/v1 for historical releases
	// strictly below minManifestV2Version (0.4.23) to prevent downgrade attacks.
	if !validUpdateVersion(rel.Version) || compareUpdateVersions(rel.Version, minManifestV2Version) >= 0 {
		return false
	}
	msgV1 := manifestSignMessage(rel.Client, rel.Version, rel.SHA256, mh)
	return ed25519.Verify(pub, msgV1, sig)
}

type officialAllowlist struct {
	pub               ed25519.PublicKey
	byVersionPlatform map[string]map[string]updateRelease
	byPlatformHash    map[string]map[string]updateRelease
	byHashAny         map[string]updateRelease
}

func (srv *Server) buildOfficialAllowlist(policy storedPolicy) officialAllowlist {
	pub, hasPub := srv.effectiveReleasePublicKey()
	list := officialAllowlist{
		pub:               pub,
		byVersionPlatform: map[string]map[string]updateRelease{},
		byPlatformHash:    map[string]map[string]updateRelease{},
		byHashAny:         map[string]updateRelease{},
	}
	if !hasPub {
		return list
	}
	for plat, releases := range policy.releasesByPlatform["agy"] {
		for _, rel := range releases {
			if !verifyReleaseSignature(pub, rel) {
				continue
			}
			normHash := strings.ToLower(rel.SHA256)
			rel.SHA256 = normHash
			if list.byVersionPlatform[plat] == nil {
				list.byVersionPlatform[plat] = map[string]updateRelease{}
			}
			if list.byPlatformHash[plat] == nil {
				list.byPlatformHash[plat] = map[string]updateRelease{}
			}
			list.byVersionPlatform[plat][rel.Version] = rel
			list.byPlatformHash[plat][normHash] = rel
			if _, exists := list.byHashAny[normHash]; !exists {
				list.byHashAny[normHash] = rel
			}
		}
	}
	return list
}

func integrityRank(status string) int {
	switch status {
	case integrityStatusTampered:
		return 3
	case integrityStatusLegacy:
		return 2
	case integrityStatusVerified:
		return 1
	default:
		return 0
	}
}

// worstIntegrityStatus aggregates per-device integrity states into a member-level
// summary with strict precedence: tampered > legacy > verified.
func worstIntegrityStatus(slots []deviceAccess) (status, reason, hash, observedVer string, rejectedAt int64, rejectCount int) {
	bestRank := 0
	for _, slot := range slots {
		if slot.Revoked {
			continue
		}
		if slot.IntegrityRejectCount > 0 {
			rejectCount += slot.IntegrityRejectCount
		}
		if slot.IntegrityRejectedAt > rejectedAt {
			rejectedAt = slot.IntegrityRejectedAt
		}
		rank := integrityRank(slot.IntegrityStatus)
		if rank > bestRank {
			bestRank = rank
			status = slot.IntegrityStatus
			reason = slot.IntegrityReason
			hash = slot.IntegrityHash
			observedVer = slot.IntegrityObservedVersion
		}
	}
	return status, reason, hash, observedVer, rejectedAt, rejectCount
}

func slotHighestAgyVersion(slot deviceAccess) string {
	best := ""
	consider := func(v string) {
		v = strings.TrimSpace(v)
		if !validUpdateVersion(v) {
			return
		}
		if best == "" || compareUpdateVersions(v, best) > 0 {
			best = v
		}
	}
	consider(slot.IntegrityMaxVersion)
	if slot.Client == "agy" {
		consider(slot.Version)
	}
	consider(slot.IntegrityObservedVersion)
	return best
}

func slotRequiresAttestV1(slot deviceAccess) bool {
	return strings.TrimSpace(slot.IntegrityAttestVersion) == attestProtocolVersion
}

func isDirectLoopbackNativeExempt(req *http.Request, hello *clientHello) bool {
	if !requireDirectLoopback(req) {
		return false
	}
	if hello != nil {
		return hello.Client == "magpie-plus" || hello.Client == "magpie"
	}
	return strings.TrimSpace(req.Header.Get(hdrClientVersion)) == "" &&
		strings.TrimSpace(req.Header.Get(hdrClientPlatform)) == "" &&
		strings.TrimSpace(req.Header.Get(hdrClientHash)) == "" &&
		strings.TrimSpace(req.Header.Get(hdrClientManifestHash)) == "" &&
		strings.TrimSpace(req.Header.Get(hdrClientManifestSig)) == ""
}

func slotRequiresAgyIntegrity(slot deviceAccess) bool {
	if slot.Client == "agy" || slot.IntegrityStatus == integrityStatusTampered || slotRequiresAttestV1(slot) {
		return true
	}
	if highest := slotHighestAgyVersion(slot); highest != "" && compareUpdateVersions(highest, minIntegrityVersion) >= 0 {
		return true
	}
	return false
}

// evaluateClientIntegrity enforces the owner's exact client integrity policy on
// /v1/policy, /v1/check, and /v1/usage:
//   - direct-loopback magpie-plus built-in uploader & magpie family-usage plugin
//     (with no reverse-proxy headers) are exempt, even on a slot shared with agy;
//   - remote/proxied magpie 1.2.x community plugin & magpie-plus clients on slots
//     already bound to native clients (not bound to agy / not tampered / < 0.4.6),
//     or brand-new slots explicitly authorized via AllowNativeRemote at invite
//     issuance, remain exempt and are never marked tampered;
//   - brand-new unshaken slots without AllowNativeRemote, or slots already bound
//     to agy (or with >= 0.4.6 history / tampered status), spoofing magpie or
//     magpie-plus over non-loopback are HARD REJECTED (403);
//   - official signed >= 0.4.6 builds matching updates/agy/*.json SHA-256 + valid
//     Ed25519 manifest signature are ALLOWED and marked "verified";
//   - official historical legacy versions (< 0.4.6, e.g. 0.4.3/0.4.4/0.4.5) on
//     slots that have never upgraded to >= 0.4.6 are ALLOWED and visibly marked "legacy";
//   - unshaken non-loopback headerless slots (slot.Client == "" && slot.PlusVersion == "")
//     receive a non-tampered transitioning verdict (HTTP 503 + Retry-After) instead
//     of a bare 403 or headerless write bypass;
//   - unofficial / tampered builds (mismatched hash, modified plugin files,
//     unknown version, >= 0.4.6 without valid official hash+sig, non-loopback
//     agy-slot spoofing, or version downgrade from >= 0.4.6 to < 0.4.6) are HARD
//     REJECTED (HTTP 403 + X-Magpie-Integrity: rejected) and recorded as "tampered".
func (srv *Server) evaluateClientIntegrity(req *http.Request, hello *clientHello, slot deviceAccess, policy storedPolicy, attest attestVerifyInput) integrityVerdict {
	hdrVer := strings.TrimSpace(req.Header.Get(hdrClientVersion))
	hdrHash := strings.ToLower(strings.TrimSpace(req.Header.Get(hdrClientHash)))
	hdrManifestHash := strings.TrimSpace(req.Header.Get(hdrClientManifestHash))
	if hello != nil {
		if hdrVer == "" {
			hdrVer = strings.TrimSpace(hello.Version)
		}
		if hdrHash == "" && strings.TrimSpace(hello.BinaryHash) != "" {
			hdrHash = strings.ToLower(strings.TrimSpace(hello.BinaryHash))
		}
	}
	if rawAttestVer := strings.TrimSpace(req.Header.Get(hdrAttestVersion)); rawAttestVer != "" && rawAttestVer != attestProtocolVersion {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          fmt.Sprintf("不支持的 attest 协议版本 %q", rawAttestVer),
			ObservedHash:    hdrHash,
			ObservedVersion: hdrVer,
			ShouldRecord:    true,
		}
	} else if rawAttestVer == "" && hasAnyAttestHeader(req) {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "缺少 X-Magpie-Attest-Version 协议版本头",
			ObservedHash:    hdrHash,
			ObservedVersion: hdrVer,
			ShouldRecord:    true,
		}
	}
	verdict := srv.evaluateStaticClientIntegrity(req, hello, slot, policy)
	if !isAttestV1Request(req) {
		if slotRequiresAttestV1(slot) && !isDirectLoopbackNativeExempt(req, hello) {
			if !verdict.Allowed && verdict.Status == integrityStatusTampered {
				return verdict
			}
			obsHash := verdict.ObservedHash
			if obsHash == "" {
				obsHash = hdrHash
			}
			obsVer := verdict.ObservedVersion
			if obsVer == "" {
				obsVer = hdrVer
			}
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          "该设备槽位已启用 attest-v1 动态证明，禁止剥离 X-Magpie-Attest-* 头降级为静态校验",
				ObservedHash:    obsHash,
				ObservedVersion: obsVer,
				ShouldRecord:    true,
			}
		}
		return verdict
	}
	if !verdict.Allowed {
		return verdict
	}
	return srv.verifyAttestV1(req, slot, verdict, attest, hdrHash, hdrManifestHash)
}

func (srv *Server) evaluateStaticClientIntegrity(req *http.Request, hello *clientHello, slot deviceAccess, policy storedPolicy) integrityVerdict {
	hdrVer := strings.TrimSpace(req.Header.Get(hdrClientVersion))
	hdrPlatformRaw := strings.TrimSpace(req.Header.Get(hdrClientPlatform))
	hdrHash := strings.ToLower(strings.TrimSpace(req.Header.Get(hdrClientHash)))
	hdrManifestHash := strings.TrimSpace(req.Header.Get(hdrClientManifestHash))
	hdrManifestSig := strings.TrimSpace(req.Header.Get(hdrClientManifestSig))

	if hello != nil {
		if hello.Client == "magpie-plus" || hello.Client == "magpie" {
			if requireDirectLoopback(req) {
				return integrityVerdict{Allowed: true}
			}
			// Reject when a slot already bound to agy (or previously tampered / >= 0.4.6)
			// attempts to spoof magpie/magpie-plus over non-loopback to bypass checks.
			if slotRequiresAgyIntegrity(slot) {
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("已绑定 agy 客户端的槽位禁止经非回环请求冒充 %q 绕过完整性校验", hello.Client),
					ObservedHash:    hdrHash,
					ObservedVersion: strings.TrimSpace(hello.Version),
					ShouldRecord:    true,
				}
			}
			// Preserve upgrade compatibility for pre-existing native-bound remote slots.
			if slot.Client == "magpie" || (slot.Client == "" && slot.PlusVersion != "") {
				return integrityVerdict{Allowed: true}
			}
			// Brand-new unshaken slots require explicit AllowNativeRemote authorization
			// granted at invite issuance over loopback; reject unauthorized spoofing so
			// recordHelloDevice never persists Client or PlusVersion.
			if slot.Client == "" && slot.PlusVersion == "" {
				if slot.AllowNativeRemote {
					return integrityVerdict{Allowed: true}
				}
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("未授权远程原生客户端的全新槽位禁止经非回环请求声明 %q 绕过完整性校验", hello.Client),
					ObservedHash:    hdrHash,
					ObservedVersion: strings.TrimSpace(hello.Version),
					ShouldRecord:    true,
				}
			}
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          fmt.Sprintf("槽位已绑定 %q，禁止经非回环请求声明 %q 绕过完整性校验", slot.Client, hello.Client),
				ObservedHash:    hdrHash,
				ObservedVersion: strings.TrimSpace(hello.Version),
				ShouldRecord:    true,
			}
		}
		if hdrVer == "" {
			hdrVer = strings.TrimSpace(hello.Version)
		}
		if hdrHash == "" && strings.TrimSpace(hello.BinaryHash) != "" {
			hdrHash = strings.ToLower(strings.TrimSpace(hello.BinaryHash))
		}
	} else {
		// Non-hello routes (/v1/check, /v1/usage): only direct loopback
		// headerless requests come from the trusted local/admin Magpie Plus
		// uploader (never through the :3497 member reverse proxy, which stamps
		// X-Magpie-Edge, X-Real-IP, and X-Forwarded-For), so they stay allowed
		// even when the same slot also runs agy-usage view-only, without
		// mutating that slot's agy integrity state.
		if hdrVer == "" && hdrPlatformRaw == "" && hdrHash == "" && hdrManifestHash == "" && hdrManifestSig == "" {
			if requireDirectLoopback(req) {
				return integrityVerdict{Allowed: true}
			}
		}
	}

	if hdrPlatformRaw != "" && !validUpdatePlatform(hdrPlatformRaw) {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          fmt.Sprintf("不支持或非法的客户端平台 %q", hdrPlatformRaw),
			ObservedHash:    hdrHash,
			ObservedVersion: hdrVer,
			ShouldRecord:    true,
		}
	}
	effectivePlatform := slot.effectivePlatform()
	if hdrPlatformRaw != "" {
		effectivePlatform = hdrPlatformRaw
	}

	allowlist := srv.buildOfficialAllowlist(policy)

	// Explicitly reported client-side manifest tampering on /v1/policy.
	if hello != nil && hello.ManifestOK != nil && !*hello.ManifestOK {
		// Recovery bridge for the initial Windows 0.4.6 auto-update build (which lacked
		// plugin-updates/ fallback when upgraded from legacy 0.4.5): if a newer
		// official release is available and the ONLY reported issue is missing
		// manifest.json on that exact signed 0.4.6 binary hash, allow /v1/policy
		// to deliver the upgrade (marked legacy until upgraded) while keeping
		// /v1/usage rejected until the client finishes upgrading.
		const initial046Hash = "87f9177a85939d61e1ff9c983c9a26362f07a290bb498fbe9aa5c2a9314215a2"
		if effectivePlatform == defaultUpdatePlatform && hdrVer == "0.4.6" && hdrHash == initial046Hash &&
			len(hello.ManifestIssues) == 1 && hello.ManifestIssues[0] == "manifest.json" &&
			compareUpdateVersions(policy.latestFor("agy", defaultUpdatePlatform), "0.4.6") > 0 {
			return integrityVerdict{
				Allowed:         true,
				Status:          integrityStatusLegacy,
				Reason:          "正在自动升级至新版官方签名客户端",
				ObservedHash:    hdrHash,
				ObservedVersion: hdrVer,
				ShouldRecord:    true,
			}
		}
		// Recovery bridge for official older processes (e.g. 0.4.15–0.4.17) whose
		// plugin-root manifest.json / plugin.json / agy-usage.exe was already replaced
		// by an auto-update to a strictly newer official release. Unknown hashes,
		// non-bundle issues (like "unsigned-build"), or latest-version mismatches
		// stay hard-rejected as tampered.
		if rel, latest, ok := isUpgradeTransitionCandidate(allowlist, policy, effectivePlatform, hdrVer, hdrHash); ok && isTransitionManifestIssues(hello.ManifestIssues) {
			isReadOnly := req.URL.Path == "/v1/check" || req.URL.Path == "/v1/policy"
			return integrityVerdict{
				Allowed:         isReadOnly,
				Status:          integrityStatusLegacy,
				Reason:          upgradeTransitionReason(latest),
				ObservedHash:    hdrHash,
				ObservedVersion: rel.Version,
				ShouldRecord:    true,
			}
		}
		reason := "本地插件文件校验失败（疑似被修改）"
		if len(hello.ManifestIssues) > 0 {
			reason = "插件文件被修改：" + strings.Join(hello.ManifestIssues, ", ")
		}
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          reason,
			ObservedHash:    hdrHash,
			ObservedVersion: hdrVer,
			ShouldRecord:    true,
		}
	}

	hasAnyIntegrityHeader := hdrHash != "" || hdrManifestHash != "" || hdrManifestSig != ""
	effectiveVer := hdrVer
	if effectiveVer == "" && slot.Client == "agy" {
		effectiveVer = strings.TrimSpace(slot.Version)
	}

	// If no integrity headers and no hello version on /v1/check or /v1/usage:
	if hello == nil && !hasAnyIntegrityHeader && hdrVer == "" {
		if slot.IntegrityStatus == integrityStatusTampered {
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          "该设备此前未通过官方完整性校验，请重新安装官方签名版本",
				ObservedHash:    slot.IntegrityHash,
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		if slot.Client == "magpie" || (slot.Client == "" && slot.PlusVersion != "") {
			if highest := slotHighestAgyVersion(slot); highest != "" && compareUpdateVersions(highest, minIntegrityVersion) >= 0 {
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("该设备曾使用 agy v%s，禁止经非回环无头通道绕过完整性校验", highest),
					ObservedVersion: strings.TrimSpace(slot.Version),
					ShouldRecord:    true,
				}
			}
			return integrityVerdict{Allowed: true}
		}
		if slot.Client == "" {
			// Brand-new slot before its first /v1/policy handshake: block headerless
			// access with a non-tampered 503 transitioning response so the client
			// retries after completing /v1/policy without wiping local credentials.
			return integrityVerdict{
				Allowed:      false,
				Status:       "",
				Reason:       "设备尚未完成策略握手，请稍后重试",
				ShouldRecord: false,
			}
		}
		if slot.Client != "agy" {
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          fmt.Sprintf("非本机回环请求不允许使用 %q 槽位无头上报", slot.Client),
				ObservedVersion: strings.TrimSpace(slot.Version),
				ShouldRecord:    true,
			}
		}
		if validUpdateVersion(effectiveVer) && compareUpdateVersions(effectiveVer, minIntegrityVersion) >= 0 {
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          fmt.Sprintf("声称版本 v%s 缺少官方哈希与签名头", effectiveVer),
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		if validUpdateVersion(effectiveVer) {
			if highest := slotHighestAgyVersion(slot); highest != "" && compareUpdateVersions(highest, minIntegrityVersion) >= 0 {
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("该设备曾使用 v%s，禁止降级至旧版 v%s 绕过完整性校验", highest, effectiveVer),
					ObservedVersion: effectiveVer,
					ShouldRecord:    true,
				}
			}
			if len(allowlist.byVersionPlatform[effectivePlatform]) == 0 {
				return integrityVerdict{
					Allowed:      false,
					Status:       "",
					Reason:       "官方发布白名单尚未就绪，请稍后重试",
					ShouldRecord: false,
				}
			}
			if _, known := allowlist.byVersionPlatform[effectivePlatform][effectiveVer]; !known {
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("未知或非官方插件版本 v%s", effectiveVer),
					ObservedVersion: effectiveVer,
					ShouldRecord:    true,
				}
			}
			return integrityVerdict{
				Allowed:         true,
				Status:          integrityStatusLegacy,
				Reason:          "旧版未启用哈希校验，建议升级",
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		return integrityVerdict{
			Allowed:      false,
			Status:       "",
			Reason:       "设备版本信息未就绪，请先完成策略握手",
			ShouldRecord: false,
		}
	}

	// Validate version syntax if provided.
	if effectiveVer != "" && !validUpdateVersion(effectiveVer) {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          fmt.Sprintf("非法版本号格式 %q", effectiveVer),
			ObservedHash:    hdrHash,
			ObservedVersion: effectiveVer,
			ShouldRecord:    true,
		}
	}

	// Check if version requires mandatory hash+manifest verification (>= 0.4.6)
	// OR if caller sent any hash/manifest header.
	requiresStrict := hasAnyIntegrityHeader || (effectiveVer != "" && compareUpdateVersions(effectiveVer, minIntegrityVersion) >= 0)
	if requiresStrict {
		if !validHex(hdrHash, 64) {
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          fmt.Sprintf("v%s 缺少有效的 SHA-256 客户端哈希", effectiveVer),
				ObservedHash:    hdrHash,
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		rel, okHash := allowlist.byPlatformHash[effectivePlatform][hdrHash]
		if !okHash {
			if otherRel, existsOther := allowlist.byHashAny[hdrHash]; existsOther {
				return integrityVerdict{
					Allowed:         false,
					Status:          integrityStatusTampered,
					Reason:          fmt.Sprintf("客户端平台 %s 与签名哈希对应平台 %s 不一致", effectivePlatform, otherRel.effectivePlatform()),
					ObservedHash:    hdrHash,
					ObservedVersion: effectiveVer,
					ShouldRecord:    true,
				}
			}
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          "客户端二进制 SHA-256 不在官方签名白名单内",
				ObservedHash:    hdrHash,
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		if effectiveVer != "" && rel.Version != effectiveVer {
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          fmt.Sprintf("声明版本 v%s 与签名哈希对应版本 v%s 不一致", effectiveVer, rel.Version),
				ObservedHash:    hdrHash,
				ObservedVersion: effectiveVer,
				ShouldRecord:    true,
			}
		}
		if !verifyManifestOrReleaseSignature(allowlist.pub, rel, hdrManifestHash, hdrManifestSig) {
			if newerRel, okNewer := verifyNewerOfficialReleaseSignature(allowlist.pub, allowlist, effectivePlatform, rel, hdrManifestHash, hdrManifestSig); okNewer {
				// Staged hot-update race: an older official process read a newly overwritten
				// plugin-updates/agy.json and sent a valid official Ed25519 release signature
				// for a newer same-platform release. Allow read-only requests without flagging
				// tampered or incrementing IntegrityRejectCount.
				isReadOnly := req.URL.Path == "/v1/check" || req.URL.Path == "/v1/policy"
				return integrityVerdict{
					Allowed:         isReadOnly,
					Status:          integrityStatusLegacy,
					Reason:          fmt.Sprintf("正在过渡至新版本 v%s，重新打开面板即可切换", newerRel.Version),
					ObservedHash:    hdrHash,
					ObservedVersion: rel.Version,
					ShouldRecord:    true,
				}
			}
			if hdrManifestHash == "" && hdrManifestSig == "" {
				if _, latest, ok := isUpgradeTransitionCandidate(allowlist, policy, effectivePlatform, effectiveVer, hdrHash); ok {
					// Older official process (e.g. 0.4.15) whose local manifest.json /
					// plugin-updates descriptor was replaced during auto-upgrade, so it
					// could not attach a manifest signature. Allow read-only checks with
					// a friendly transition notice without flagging tampered.
					isReadOnly := req.URL.Path == "/v1/check" || req.URL.Path == "/v1/policy"
					return integrityVerdict{
						Allowed:         isReadOnly,
						Status:          integrityStatusLegacy,
						Reason:          upgradeTransitionReason(latest),
						ObservedHash:    hdrHash,
						ObservedVersion: rel.Version,
						ShouldRecord:    true,
					}
				}
			}
			return integrityVerdict{
				Allowed:         false,
				Status:          integrityStatusTampered,
				Reason:          "插件 manifest Ed25519 签名校验失败或缺失",
				ObservedHash:    hdrHash,
				ObservedVersion: rel.Version,
				ShouldRecord:    true,
			}
		}
		return integrityVerdict{
			Allowed:         true,
			Status:          integrityStatusVerified,
			Reason:          "",
			ObservedHash:    hdrHash,
			ObservedVersion: rel.Version,
			ShouldRecord:    true,
		}
	}

	// Historical legacy version (< 0.4.6) with no hash headers.
	if highest := slotHighestAgyVersion(slot); highest != "" && compareUpdateVersions(highest, minIntegrityVersion) >= 0 {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          fmt.Sprintf("该设备曾使用 v%s，禁止降级至旧版 v%s 绕过完整性校验", highest, effectiveVer),
			ObservedVersion: effectiveVer,
			ShouldRecord:    true,
		}
	}
	if len(allowlist.byVersionPlatform[effectivePlatform]) == 0 {
		return integrityVerdict{
			Allowed:      false,
			Status:       "",
			Reason:       "官方发布白名单尚未就绪，请稍后重试",
			ShouldRecord: false,
		}
	}
	if _, known := allowlist.byVersionPlatform[effectivePlatform][effectiveVer]; !known {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          fmt.Sprintf("未知或非官方历史版本 v%s", effectiveVer),
			ObservedVersion: effectiveVer,
			ShouldRecord:    true,
		}
	}
	return integrityVerdict{
		Allowed:         true,
		Status:          integrityStatusLegacy,
		Reason:          "旧版未启用哈希校验，建议升级",
		ObservedVersion: effectiveVer,
		ShouldRecord:    true,
	}
}

func applyIntegrityToSlot(slot *deviceAccess, verdict integrityVerdict, nowMS int64) bool {
	if slot == nil || !verdict.ShouldRecord {
		return false
	}
	// Once a slot is marked tampered, never allow legacy or upgrade-transition
	// verdicts to wash away its tampered status, reason, or reject counters.
	// Recovery requires either a fully verified official build (verified + allowed)
	// or an administrator revoking and re-issuing the device slot.
	if slot.IntegrityStatus == integrityStatusTampered &&
		verdict.Status != integrityStatusTampered &&
		!(verdict.Status == integrityStatusVerified && verdict.Allowed) {
		return false
	}
	changed := false
	if slot.IntegrityStatus != verdict.Status {
		slot.IntegrityStatus = verdict.Status
		changed = true
	}
	if slot.IntegrityReason != verdict.Reason {
		slot.IntegrityReason = verdict.Reason
		changed = true
	}
	if verdict.ObservedHash != "" && slot.IntegrityHash != verdict.ObservedHash {
		slot.IntegrityHash = verdict.ObservedHash
		changed = true
	}
	if verdict.ObservedVersion != "" && slot.IntegrityObservedVersion != verdict.ObservedVersion {
		slot.IntegrityObservedVersion = verdict.ObservedVersion
		changed = true
	}
	if verdict.Allowed && validUpdateVersion(verdict.ObservedVersion) {
		if slot.IntegrityMaxVersion == "" || compareUpdateVersions(verdict.ObservedVersion, slot.IntegrityMaxVersion) > 0 {
			slot.IntegrityMaxVersion = verdict.ObservedVersion
			changed = true
		}
	}
	if verdict.Allowed && verdict.AttestVersion == attestProtocolVersion && slot.IntegrityAttestVersion != attestProtocolVersion {
		slot.IntegrityAttestVersion = attestProtocolVersion
		changed = true
	}
	slot.IntegrityCheckedAt = nowMS
	if !verdict.Allowed && verdict.Status == integrityStatusTampered {
		slot.IntegrityRejectedAt = nowMS
		slot.IntegrityRejectCount++
		changed = true
	}
	return changed
}

// writeIntegrityRejection writes the HTTP error response for a disallowed
// client integrity verdict across /v1/policy, /v1/check, and /v1/usage.
//
// Only confirmed tampered builds may return HTTP 403 (always paired with
// X-Magpie-Integrity: rejected). Official older builds in an upgrade
// transition state MUST return HTTP 503 (never 401/403), because agy-usage
// 0.4.15–0.4.19 treats any 401/403 without X-Magpie-Integrity: rejected as
// "denied" and deletes local membership credentials.
func writeIntegrityRejection(rw http.ResponseWriter, verdict integrityVerdict) {
	if verdict.ChallengeStatus != "" {
		writeChallengeHeaders(rw, verdict.NextChallenge, true)
		rw.Header().Set(hdrIntegrityResult, verdict.ChallengeStatus)
		rw.WriteHeader(http.StatusConflict)
		return
	}
	if verdict.Status == integrityStatusTampered {
		rw.Header().Set(hdrIntegrityResult, "rejected")
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	rw.Header().Set(hdrIntegrityResult, "transitioning")
	rw.Header().Set("Retry-After", "5")
	rw.WriteHeader(http.StatusServiceUnavailable)
}
