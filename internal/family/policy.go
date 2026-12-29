package family

import (
	"archive/zip"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/yetone/magpie/internal/steady"
)

const (
	defaultSyncSeconds      = 300
	minSyncSeconds          = 60
	maxSyncSeconds          = 3600
	maxUpdateSize           = 64 << 20
	maxBundleManifestBytes  = 32 << 10
	defaultUpdatePlatform   = "windows-amd64"
	manifestV2BridgeVersion = "0.4.22"
	manifestSchemaV2        = "agy-family-usage/manifest/v2"
	maxClientAuditEntries   = 16
	maxClientAuditEntryLen  = 96
	hdrManualUpgrade        = "X-Magpie-Manual-Upgrade"
	hdrManualTarget         = "X-Magpie-Manual-Target"
)

var validUpdatePlatforms = []string{
	"windows-amd64",
	"darwin-arm64",
	"darwin-amd64",
}

func validUpdatePlatform(platform string) bool {
	return slices.Contains(validUpdatePlatforms, platform)
}

func effectiveUpdatePlatform(platform string) string {
	if platform == "" {
		return defaultUpdatePlatform
	}
	return platform
}

func requestUpdatePlatform(req *http.Request) (string, bool) {
	if req == nil {
		return defaultUpdatePlatform, true
	}
	raw := strings.TrimSpace(req.Header.Get(hdrClientPlatform))
	if raw == "" {
		return defaultUpdatePlatform, true
	}
	if !validUpdatePlatform(raw) {
		return "", false
	}
	return raw, true
}

func parseUpdateDescriptorName(name string) (version, platform string, ok bool) {
	stem, isDescriptor := strings.CutSuffix(name, ".json")
	if !isDescriptor {
		return "", "", false
	}
	for _, plat := range validUpdatePlatforms {
		if plat == defaultUpdatePlatform {
			continue
		}
		if ver, found := strings.CutSuffix(stem, "-"+plat); found {
			if !validUpdateVersion(ver) {
				return "", "", false
			}
			return ver, plat, true
		}
	}
	if !validUpdateVersion(stem) {
		return "", "", false
	}
	return stem, defaultUpdatePlatform, true
}

func updateBinaryFile(version, platform string) string {
	if effectiveUpdatePlatform(platform) == defaultUpdatePlatform {
		return version + ".exe"
	}
	return version + "-" + platform
}

func updateBundleFile(version, platform string) string {
	if effectiveUpdatePlatform(platform) == defaultUpdatePlatform {
		return version + ".zip"
	}
	return version + "-" + platform + ".zip"
}

func updateDownloadFilename(platform string) string {
	plat := effectiveUpdatePlatform(platform)
	if plat == defaultUpdatePlatform {
		return "family-plugin.exe"
	}
	return "family-plugin-" + plat
}

func updateBundleFilename(version, platform string) string {
	plat := effectiveUpdatePlatform(platform)
	if plat == defaultUpdatePlatform {
		return "agy-usage-" + version + ".zip"
	}
	return "agy-usage-" + version + "-" + plat + ".zip"
}

type updateRelease struct {
	Client    string `json:"client"`
	Version   string `json:"version"`
	Platform  string `json:"platform,omitempty"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Signature string `json:"signature"`
}

func (release updateRelease) effectivePlatform() string {
	return effectiveUpdatePlatform(release.Platform)
}

type clientHello struct {
	Client         string   `json:"client"`
	Version        string   `json:"version"`
	State          string   `json:"state"`
	BinaryHash     string   `json:"binaryHash,omitempty"`
	ManifestOK     *bool    `json:"manifestOk,omitempty"`
	ManifestIssues []string `json:"manifestIssues,omitempty"`
	Audit          []string `json:"audit,omitempty"`
}

var allowedClientAuditPrefixes = []string{
	"endpoint-override:",
	"hosts-hijack:",
	"custom-ca:",
	"proxy-env:",
	"wininet-proxy:",
	"env-signin:",
}

func isBlockingAuditTag(tag string) bool {
	return strings.HasPrefix(tag, "endpoint-override:") || strings.HasPrefix(tag, "hosts-hijack:")
}

func hasBlockingAuditTag(tags []string) bool {
	for _, tag := range tags {
		if isBlockingAuditTag(tag) {
			return true
		}
	}
	return false
}

func auditTagPriority(tag string) int {
	switch {
	case strings.HasPrefix(tag, "endpoint-override:"):
		return 0
	case strings.HasPrefix(tag, "hosts-hijack:"):
		return 1
	case strings.HasPrefix(tag, "custom-ca:"):
		return 2
	case strings.HasPrefix(tag, "proxy-env:"):
		return 3
	case tag == "wininet-proxy" || strings.HasPrefix(tag, "wininet-proxy:"):
		return 4
	case strings.HasPrefix(tag, "env-signin:"):
		return 5
	default:
		return 6
	}
}

func compareAuditTags(a, b string) int {
	if diff := cmp.Compare(auditTagPriority(a), auditTagPriority(b)); diff != 0 {
		return diff
	}
	return cmp.Compare(a, b)
}

func validClientAuditEntry(entry string) bool {
	if entry == "" || len(entry) > maxClientAuditEntryLen {
		return false
	}
	for _, r := range entry {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return false
		}
	}
	if entry == "wininet-proxy" {
		return true
	}
	for _, prefix := range allowedClientAuditPrefixes {
		if strings.HasPrefix(entry, prefix) && len(entry) > len(prefix) {
			return true
		}
	}
	return false
}

// normalizeClientAudit validates, trims, deduplicates, and deterministically sorts
// secret-free transport risk audit tags reported via /v1/policy.
func normalizeClientAudit(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	if len(raw) > maxClientAuditEntries {
		return nil, false
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if !validClientAuditEntry(trimmed) {
			return nil, false
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.SortFunc(out, compareAuditTags)
	return out, true
}

// aggregateDeviceAudit deduplicates and merges transport risk audit tags across
// active device slots, ordering blocking tags first.
func aggregateDeviceAudit(slots []deviceAccess, now time.Time) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, slot := range slots {
		if !slot.isActive(now) || len(slot.Audit) == 0 {
			continue
		}
		for _, item := range slot.Audit {
			trimmed := strings.TrimSpace(item)
			if !validClientAuditEntry(trimmed) {
				continue
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, compareAuditTags)
	return out
}

func (hello clientHello) valid() bool {
	if hello.Client != "magpie-plus" && !validUpdateClient(hello.Client) || !validUpdateVersion(hello.Version) {
		return false
	}
	if hello.BinaryHash != "" && !validHex(strings.ToLower(strings.TrimSpace(hello.BinaryHash)), 64) {
		return false
	}
	if len(hello.ManifestIssues) > 16 {
		return false
	}
	if _, ok := normalizeClientAudit(hello.Audit); !ok {
		return false
	}
	switch hello.State {
	case "", "waiting", "sent", "offline", "view-only", "quota",
		"quota:no_exe", "quota:timeout", "quota:exec_err", "quota:parse_err", "quota:email_mismatch", "quota:no_reset",
		"evidence", "refresh", "update-failed", "storage", "identity", "integrity",
		"proxy-env-blocked", "rejected":
		return true
	}
	return false
}

type clientPolicy struct {
	IntervalSeconds    int            `json:"intervalSeconds"`
	UploadAllowed      bool           `json:"uploadAllowed"`
	AutoUpgrade        *bool          `json:"autoUpgrade,omitempty"`
	ManualTarget       bool           `json:"manualTarget,omitempty"`
	TargetVersion      string         `json:"targetVersion,omitempty"`
	Update             *updateRelease `json:"update,omitempty"`
	Challenge          string         `json:"challenge,omitempty"`
	ChallengeExpiresAt int64          `json:"challengeExpiresAt,omitempty"`
	ChallengeKeySalt   string         `json:"challengeKeySalt,omitempty"`
}

type ClientStatus struct {
	Client                   string   `json:"client,omitempty"`
	Version                  string   `json:"version,omitempty"`
	State                    string   `json:"state,omitempty"`
	LastSeen                 int64    `json:"lastSeen,omitempty"`
	Available                string   `json:"available,omitempty"`
	TargetVersion            string   `json:"targetVersion,omitempty"`
	ManualTarget             bool     `json:"manualTarget,omitempty"`
	UpgradePending           bool     `json:"upgradePending,omitempty"`
	IntegrityStatus          string   `json:"integrityStatus,omitempty"`
	IntegrityReason          string   `json:"integrityReason,omitempty"`
	IntegrityHash            string   `json:"integrityHash,omitempty"`
	IntegrityObservedVersion string   `json:"integrityObservedVersion,omitempty"`
	IntegrityCheckedAt       int64    `json:"integrityCheckedAt,omitempty"`
	IntegrityRejectedAt      int64    `json:"integrityRejectedAt,omitempty"`
	IntegrityRejectCount     int      `json:"integrityRejectCount,omitempty"`
	Audit                    []string `json:"audit,omitempty"`
}

type PolicyStatus struct {
	IntervalSeconds int                 `json:"intervalSeconds"`
	AutoUpgrade     bool                `json:"autoUpgrade"`
	Releases        map[string][]string `json:"releases"`
	Selected        map[string]string   `json:"selected"`
	Latest          map[string]string   `json:"latest"`
}

type policyTarget struct {
	Client  string `json:"client"`
	Version string `json:"version"`
}

type storedPolicy struct {
	IntervalSeconds    int                     `json:"intervalSeconds"`
	AutoUpgrade        bool                    `json:"autoUpgrade"`
	Selected           map[string]string       `json:"selected"`
	Targets            map[string]policyTarget `json:"targets"`
	releases           map[string][]updateRelease
	releasesByPlatform map[string]map[string][]updateRelease
	bundlePresent      map[string]bool
	bundleIsV2         map[string]bool
}

func validUpdateClient(client string) bool {
	return client == "agy" || client == "magpie"
}

func updateVersionParts(value string) (parts [3]int, valid bool) {
	fields := strings.Split(value, ".")
	if len(fields) != len(parts) {
		return parts, false
	}
	for index, field := range fields {
		if len(field) == 0 || len(field) > 6 {
			return parts, false
		}
		number, err := strconv.Atoi(field)
		if err != nil || number < 0 || strconv.Itoa(number) != field {
			return parts, false
		}
		parts[index] = number
	}
	return parts, true
}

func validUpdateVersion(version string) bool {
	_, valid := updateVersionParts(version)
	return valid
}

func compareUpdateVersions(left, right string) int {
	leftParts, _ := updateVersionParts(left)
	rightParts, _ := updateVersionParts(right)
	return slices.Compare(leftParts[:], rightParts[:])
}

func updateSize(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

func bundleMetaKey(client, platform, version string) string {
	return client + "\x00" + effectiveUpdatePlatform(platform) + "\x00" + version
}

func bundleHasManifestV2(r io.ReaderAt, size int64) bool {
	if r == nil || size <= 0 || size > maxUpdateSize {
		return false
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return false
	}
	for _, f := range zr.File {
		cleaned := path.Clean(strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./"))
		if cleaned != "manifest.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, maxBundleManifestBytes+1))
		_ = rc.Close()
		if readErr != nil || int64(len(raw)) > maxBundleManifestBytes {
			return false
		}
		var meta struct {
			Schema string `json:"schema"`
		}
		if json.Unmarshal(raw, &meta) != nil {
			return false
		}
		schema := strings.TrimSpace(meta.Schema)
		return schema == manifestSchemaV2 || schema == "v2"
	}
	return false
}

func bundleFileHasManifestV2(bundlePath string) bool {
	file, err := os.Open(bundlePath)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxUpdateSize {
		return false
	}
	return bundleHasManifestV2(file, info.Size())
}

func (srv *Server) readPolicy() (storedPolicy, error) {
	policy := storedPolicy{
		IntervalSeconds:    defaultSyncSeconds,
		AutoUpgrade:        true,
		Selected:           map[string]string{},
		Targets:            map[string]policyTarget{},
		releases:           map[string][]updateRelease{},
		releasesByPlatform: map[string]map[string][]updateRelease{},
		bundlePresent:      map[string]bool{},
		bundleIsV2:         map[string]bool{},
	}
	raw, err := os.ReadFile(filepath.Join(srv.dir, "policy.json"))
	if !errors.Is(err, os.ErrNotExist) && (err != nil || decodeForwardCompat(raw, &policy) != nil) {
		return policy, errUnavailable
	}
	if policy.IntervalSeconds < minSyncSeconds || policy.IntervalSeconds > maxSyncSeconds ||
		policy.Selected == nil || policy.Targets == nil {
		return policy, errUnavailable
	}
	for _, client := range []string{"agy", "magpie"} {
		dir := filepath.Join(srv.dir, "updates", client)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return policy, errUnavailable
		}
		byPlat := map[string][]updateRelease{}
		seenPlatVer := map[string]bool{}
		for _, entry := range entries {
			version, platform, isDescriptor := parseUpdateDescriptorName(entry.Name())
			if !isDescriptor {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if size := updateSize(path); size <= 0 || size > 4096 {
				continue
			}
			data, err := os.ReadFile(path)
			var release updateRelease
			if err != nil || decodeForwardCompat(data, &release) != nil || release.Client != client || release.Version != version {
				continue
			}
			if platform == defaultUpdatePlatform {
				if release.Platform != "" && release.Platform != defaultUpdatePlatform {
					continue
				}
			} else if release.Platform != platform {
				continue
			}
			if !validHex(release.SHA256, 64) || !validHex(release.Signature, 128) || release.Size <= 0 ||
				release.Size > maxUpdateSize || updateSize(filepath.Join(dir, updateBinaryFile(version, platform))) != release.Size {
				continue
			}
			key := platform + "\x00" + version
			if seenPlatVer[key] {
				continue
			}
			seenPlatVer[key] = true
			byPlat[platform] = append(byPlat[platform], release)
			bundlePath := filepath.Join(dir, updateBundleFile(version, platform))
			if bSize := updateSize(bundlePath); bSize > 0 && bSize <= maxUpdateSize {
				bKey := bundleMetaKey(client, platform, version)
				policy.bundlePresent[bKey] = true
				if bundleFileHasManifestV2(bundlePath) {
					policy.bundleIsV2[bKey] = true
				}
			}
		}
		for plat := range byPlat {
			slices.SortFunc(byPlat[plat], func(left, right updateRelease) int {
				return compareUpdateVersions(right.Version, left.Version)
			})
		}
		if len(byPlat) > 0 {
			policy.releasesByPlatform[client] = byPlat
			if win := byPlat[defaultUpdatePlatform]; len(win) > 0 {
				policy.releases[client] = append([]updateRelease(nil), win...)
			}
		}
	}
	return policy, nil
}

func (srv *Server) writePolicy(policy storedPolicy) error {
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	return steady.WriteFile(filepath.Join(srv.dir, "policy.json"), data, 0600)
}

func (policy storedPolicy) releaseFor(client, platform, version string) *updateRelease {
	plat := effectiveUpdatePlatform(platform)
	for _, release := range policy.releasesByPlatform[client][plat] {
		if release.Version == version {
			return &release
		}
	}
	return nil
}

func (policy storedPolicy) release(client, version string) *updateRelease {
	if rel := policy.releaseFor(client, defaultUpdatePlatform, version); rel != nil {
		return rel
	}
	for _, plat := range validUpdatePlatforms {
		if plat == defaultUpdatePlatform {
			continue
		}
		if rel := policy.releaseFor(client, plat, version); rel != nil {
			return rel
		}
	}
	return nil
}

func (policy storedPolicy) latestFor(client, platform string) string {
	if releases := policy.releasesByPlatform[client][effectiveUpdatePlatform(platform)]; len(releases) != 0 {
		return releases[0].Version
	}
	return ""
}

func (policy storedPolicy) latest(client string) string {
	if win := policy.latestFor(client, defaultUpdatePlatform); win != "" {
		return win
	}
	best := ""
	for _, plat := range validUpdatePlatforms {
		cand := policy.latestFor(client, plat)
		if cand != "" && (best == "" || compareUpdateVersions(cand, best) > 0) {
			best = cand
		}
	}
	return best
}

func (policy storedPolicy) selected(client string) string {
	if current := policy.Selected[client]; current != "" {
		return current
	}
	return policy.latest(client)
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (policy storedPolicy) autoUpgradeFor(memberOverride *bool) bool {
	if memberOverride != nil {
		return *memberOverride
	}
	return policy.AutoUpgrade
}

func (policy storedPolicy) manualSlot(id string, slot deviceAccess) bool {
	target := policy.Targets[id]
	return target.Client == slot.Client && compareUpdateVersions(target.Version, slot.Version) > 0 &&
		policy.releaseFor(target.Client, slot.effectivePlatform(), target.Version) != nil
}

func (policy storedPolicy) hasBundle(client, platform, version string) bool {
	return policy.bundlePresent[bundleMetaKey(client, platform, version)]
}

func (policy storedPolicy) isBundleV2(client, platform, version string) bool {
	return policy.bundleIsV2[bundleMetaKey(client, platform, version)]
}

func isPreBridgeAgyClient(slot deviceAccess) bool {
	return slot.Client == "agy" && validUpdateVersion(slot.Version) &&
		compareUpdateVersions(slot.Version, manifestV2BridgeVersion) < 0
}

// bridgeTargetFor enforces the 0.4.22 (manifest/v1) stepping-stone bridge for
// legacy (< 0.4.22) agy clients upgrading to >= 0.4.23 (manifest/v2).
func (policy storedPolicy) bridgeTargetFor(slot deviceAccess, target string) (string, bool) {
	if !isPreBridgeAgyClient(slot) || !validUpdateVersion(target) {
		return target, true
	}
	platform := slot.effectivePlatform()
	if compareUpdateVersions(target, minManifestV2Version) < 0 {
		if policy.isBundleV2(slot.Client, platform, target) {
			return "", false
		}
		return target, true
	}
	if policy.releaseFor(slot.Client, platform, manifestV2BridgeVersion) != nil &&
		!policy.isBundleV2(slot.Client, platform, manifestV2BridgeVersion) {
		return manifestV2BridgeVersion, true
	}
	if compareUpdateVersions(slot.Version, minIntegrityVersion) >= 0 ||
		policy.hasBundle(slot.Client, platform, target) {
		return "", false
	}
	return target, true
}

func (policy storedPolicy) targetSlotFor(id string, slot deviceAccess, memberOverride *bool) string {
	var target string
	if policy.manualSlot(id, slot) {
		target = policy.Targets[id].Version
	} else if policy.autoUpgradeFor(memberOverride) {
		target = policy.selected(slot.Client)
	}
	if target == "" {
		return ""
	}
	bridged, ok := policy.bridgeTargetFor(slot, target)
	if !ok {
		return ""
	}
	return bridged
}

func (policy storedPolicy) offerSlotFor(id string, slot deviceAccess, memberOverride *bool) *updateRelease {
	target := policy.targetSlotFor(id, slot, memberOverride)
	if !validUpdateVersion(slot.Version) || compareUpdateVersions(target, slot.Version) <= 0 {
		return nil
	}
	return policy.releaseFor(slot.Client, slot.effectivePlatform(), target)
}

func (policy storedPolicy) availableSlot(slot deviceAccess) string {
	if !validUpdateVersion(slot.Version) {
		return ""
	}
	target, ok := policy.bridgeTargetFor(slot, policy.selected(slot.Client))
	if !ok || compareUpdateVersions(target, slot.Version) <= 0 {
		return ""
	}
	if policy.releaseFor(slot.Client, slot.effectivePlatform(), target) == nil {
		return ""
	}
	return target
}

func (policy storedPolicy) targetSlot(id string, slot deviceAccess) string {
	return policy.targetSlotFor(id, slot, nil)
}

func (policy storedPolicy) offerSlot(id string, slot deviceAccess) *updateRelease {
	return policy.offerSlotFor(id, slot, nil)
}

func (policy storedPolicy) manual(id string, record authorization) bool {
	for _, slot := range record.slots() {
		if policy.manualSlot(id, slot) {
			return true
		}
	}
	return false
}

func (policy storedPolicy) target(id string, record authorization) string {
	for _, slot := range record.slots() {
		if slot.Client != "" {
			return policy.targetSlot(id, slot)
		}
	}
	return ""
}

func (policy storedPolicy) offer(id string, record authorization) *updateRelease {
	for _, slot := range record.slots() {
		if offer := policy.offerSlot(id, slot); offer != nil {
			return offer
		}
	}
	return nil
}

func (policy storedPolicy) status() PolicyStatus {
	result := PolicyStatus{IntervalSeconds: policy.IntervalSeconds, AutoUpgrade: policy.AutoUpgrade,
		Releases: map[string][]string{}, Selected: policy.Selected, Latest: map[string]string{}}
	for client, byPlat := range policy.releasesByPlatform {
		seen := map[string]bool{}
		var versions []string
		for _, releases := range byPlat {
			for _, release := range releases {
				if !seen[release.Version] {
					seen[release.Version] = true
					versions = append(versions, release.Version)
				}
			}
		}
		slices.SortFunc(versions, func(left, right string) int {
			return compareUpdateVersions(right, left)
		})
		if len(versions) > 0 {
			result.Releases[client] = versions
			result.Latest[client] = policy.latest(client)
		}
	}
	return result
}

func (srv *Server) recordHello(rw http.ResponseWriter, input []byte, records map[string]authorization, id string, access grant, now time.Time) {
	srv.recordHelloDevice(rw, nil, input, "", records, id, defaultDeviceID, access, now)
}

func (srv *Server) recordHelloDevice(rw http.ResponseWriter, req *http.Request, input []byte, token string, records map[string]authorization, id, deviceID string, access grant, now time.Time) {
	var hello clientHello
	if decode(input, &hello) != nil || !hello.valid() {
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	record := records[id]
	slots := record.slots()
	targetIdx := -1
	for i := range slots {
		if slots[i].DeviceID == deviceID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 && len(slots) > 0 {
		targetIdx = 0
	}
	if targetIdx < 0 {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	policy, err := srv.readPolicy()
	if err != nil {
		rw.Header().Set("Retry-After", "5")
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	plus := hello.Client == "magpie-plus"
	var verdict integrityVerdict
	if req != nil {
		verdict = srv.evaluateClientIntegrity(req, &hello, slots[targetIdx], policy, attestVerifyInput{
			accessID:    id,
			deviceID:    slots[targetIdx].DeviceID,
			uploadToken: token,
			rawBody:     input,
			now:         now,
		})
		if !verdict.Allowed && verdict.ChallengeStatus != "" {
			writeIntegrityRejection(rw, verdict)
			return
		}
		applyIntegrityToSlot(&slots[targetIdx], verdict, now.UnixMilli())
	} else {
		verdict.Allowed = true
	}
	if verdict.Allowed {
		if plus {
			slots[targetIdx].PlusVersion, slots[targetIdx].PlusState, slots[targetIdx].PlusSeen = hello.Version, hello.State, now.UnixMilli()
		} else {
			normalizedAudit, _ := normalizeClientAudit(hello.Audit)
			slots[targetIdx].Client, slots[targetIdx].Version, slots[targetIdx].State, slots[targetIdx].LastSeen = hello.Client, hello.Version, hello.State, now.UnixMilli()
			slots[targetIdx].Audit = normalizedAudit
			if req != nil {
				if reqPlat, ok := requestUpdatePlatform(req); ok {
					if reqPlat == defaultUpdatePlatform {
						slots[targetIdx].Platform = ""
					} else {
						slots[targetIdx].Platform = reqPlat
					}
				}
			}
		}
	}
	record.setDevices(slots)
	records[id] = record
	if srv.storeAccess(records) != nil {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if !verdict.Allowed {
		writeIntegrityRejection(rw, verdict)
		return
	}
	issued := srv.issueChallenge(id, slots[targetIdx].DeviceID, now, true)
	writeChallengeHeaders(rw, issued, true)
	result := clientPolicy{IntervalSeconds: policy.IntervalSeconds, UploadAllowed: !access.viewOnly}
	if !plus {
		result.Update = policy.offerSlotFor(id, slots[targetIdx], access.autoUpgrade)
		manualTargetCap := req != nil && strings.TrimSpace(req.Header.Get(hdrManualTarget)) == "1"
		if manualTargetCap && result.Update != nil && policy.manualSlot(id, slots[targetIdx]) {
			result.ManualTarget = true
		}
	}
	manualUpgradeReq := req != nil && strings.TrimSpace(req.Header.Get(hdrManualUpgrade)) == "1"
	if isAttestV1Request(req) || manualUpgradeReq {
		effAuto := policy.autoUpgradeFor(access.autoUpgrade)
		result.AutoUpgrade = &effAuto
		if !plus {
			if result.Update != nil {
				result.TargetVersion = result.Update.Version
			} else if avail := policy.availableSlot(slots[targetIdx]); avail != "" {
				result.TargetVersion = avail
			}
		}
	}
	if isAttestV1Request(req) && issued.nonce != "" {
		result.Challenge = issued.nonce
		result.ChallengeExpiresAt = issued.expiresAt.Unix()
		result.ChallengeKeySalt = issued.sessionSalt
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(result)
}

func (srv *Server) openUpdate(rw http.ResponseWriter, req *http.Request) (*os.File, time.Time, string) {
	now := srv.Now()
	clientIP := clientIPFromRequest(req)
	if srv.limiter != nil && srv.limiter.isBlocked("member-auth", clientIP, memberAuthFailLimitPerMin, now) {
		writeRateLimited(rw)
		return nil, time.Time{}, ""
	}
	token, status := requestToken(req)
	if status != 0 {
		if status == http.StatusUnauthorized && srv.limiter != nil {
			srv.limiter.recordFailure("member-auth", clientIP, now)
		}
		rw.WriteHeader(status)
		return nil, time.Time{}, ""
	}
	rawPlatform := strings.TrimSpace(req.Header.Get(hdrClientPlatform))
	if rawPlatform != "" && !validUpdatePlatform(rawPlatform) {
		rw.WriteHeader(http.StatusBadRequest)
		return nil, time.Time{}, ""
	}
	records, unlock, err := srv.lockAccess()
	if err != nil {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return nil, time.Time{}, ""
	}
	defer unlock()
	access, id, _, slot := srv.memberAccess(records, token, srv.Now())
	if access.group == nil {
		if srv.limiter != nil {
			srv.limiter.recordFailure("member-auth", clientIP, srv.Now())
		}
		rw.WriteHeader(http.StatusUnauthorized)
		return nil, time.Time{}, ""
	}
	platform := slot.effectivePlatform()
	if rawPlatform != "" {
		platform = rawPlatform
		slot.Platform = platform
	}
	policy, err := srv.readPolicy()
	if err != nil {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return nil, time.Time{}, ""
	}
	if offer := policy.offerSlotFor(id, slot, access.autoUpgrade); offer != nil {
		preBridge := isPreBridgeAgyClient(slot)
		acceptsZip := strings.Contains(req.Header.Get("Accept"), "application/zip")
		bundlePath := filepath.Join(srv.dir, "updates", offer.Client, updateBundleFile(offer.Version, platform))
		// Never deliver a >= 0.4.23 release (or any manifest/v2 zip) to a < 0.4.22
		// client, and never fall back to raw binary to bypass a blocked v2 zip.
		if preBridge && compareUpdateVersions(offer.Version, minManifestV2Version) >= 0 &&
			(acceptsZip || updateSize(bundlePath) > 0) {
			rw.WriteHeader(http.StatusNotFound)
			return nil, time.Time{}, ""
		}
		if acceptsZip {
			if file, err := os.Open(bundlePath); err == nil {
				info, err := file.Stat()
				if err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxUpdateSize {
					if preBridge && bundleHasManifestV2(file, info.Size()) {
						file.Close()
						rw.WriteHeader(http.StatusNotFound)
						return nil, time.Time{}, ""
					}
					_, _ = file.Seek(0, io.SeekStart)
					rw.Header().Set("X-Magpie-Update-Version", offer.Version)
					rw.Header().Set("Content-Type", "application/zip")
					return file, info.ModTime(), updateBundleFilename(offer.Version, platform)
				}
				file.Close()
			}
		}
		binPath := filepath.Join(srv.dir, "updates", offer.Client, updateBinaryFile(offer.Version, platform))
		if file, err := os.Open(binPath); err == nil {
			info, err := file.Stat()
			if err == nil && info.Mode().IsRegular() && info.Size() == offer.Size {
				rw.Header().Set("X-Magpie-Update-Version", offer.Version)
				return file, info.ModTime(), updateDownloadFilename(platform)
			}
			file.Close()
		}
	}
	rw.WriteHeader(http.StatusNotFound)
	return nil, time.Time{}, ""
}

func sendUpdate(rw http.ResponseWriter, req *http.Request, file *os.File, modified time.Time, filename string) {
	if file == nil {
		return
	}
	defer file.Close()
	if filename == "" {
		filename = updateDownloadFilename(defaultUpdatePlatform)
	}
	if rw.Header().Get("Content-Type") == "" {
		rw.Header().Set("Content-Type", "application/octet-stream")
	}
	_ = http.NewResponseController(rw).SetWriteDeadline(time.Now().Add(time.Minute))
	http.ServeContent(rw, req, filename, modified, file)
}
