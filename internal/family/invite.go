package family

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

const (
	defaultInviteTTL    = 15 * time.Minute
	minInviteTTL        = 5 * time.Minute
	maxInviteTTL        = 72 * time.Hour
	minInviteTTLMinutes = int(minInviteTTL / time.Minute)
	maxInviteTTLMinutes = int(maxInviteTTL / time.Minute)
	defaultDeviceID     = "default"
	maxDevicesPerUser   = 5
	inviteModeAddDevice = "add_device"
	inviteModeReplace   = "replace"
)

var errValidation = errors.New("validation error")

func resolveInviteMode(mode string, replaceExisting bool) (string, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "":
		if replaceExisting {
			return inviteModeReplace, nil
		}
		return "", nil
	case inviteModeAddDevice:
		if replaceExisting {
			return "", fmt.Errorf("%w: mode %q conflicts with replaceExisting=true", errValidation, mode)
		}
		return inviteModeAddDevice, nil
	case inviteModeReplace:
		return inviteModeReplace, nil
	default:
		return "", fmt.Errorf("%w: mode must be %q or %q", errValidation, inviteModeAddDevice, inviteModeReplace)
	}
}

func normalizeDeviceLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return "", nil
	}
	if len([]rune(label)) > 40 || len(label) > 120 || strings.ContainsRune(label, '@') || !validName(label) {
		return "", fmt.Errorf("%w: invalid deviceLabel (must be printable, <=40 chars, and not contain '@')", errValidation)
	}
	return label, nil
}

func displayDeviceLabel(deviceID, label string) string {
	if label = strings.TrimSpace(label); label != "" {
		return label
	}
	if deviceID == "" || deviceID == defaultDeviceID {
		return "默认设备"
	}
	return deviceID
}

func resolveInviteMaxUses(maxUses int) (int, error) {
	if maxUses < 0 || maxUses > maxDevicesPerUser {
		return 0, fmt.Errorf("%w: maxUses must be between 1 and %d", errValidation, maxDevicesPerUser)
	}
	if maxUses == 0 {
		return 1, nil
	}
	return maxUses, nil
}

func resolveInviteTTL(ttlStr string, ttlMinutes int) (time.Duration, bool, error) {
	ttlStr = strings.TrimSpace(ttlStr)
	if ttlMinutes < 0 {
		return 0, false, fmt.Errorf("%w: ttlMinutes must be between %d and %d", errValidation, minInviteTTLMinutes, maxInviteTTLMinutes)
	}
	if ttlStr == "" && ttlMinutes == 0 {
		return defaultInviteTTL, false, nil
	}
	var fromStr time.Duration
	if ttlStr != "" {
		parsed, err := time.ParseDuration(ttlStr)
		if err != nil {
			return 0, false, fmt.Errorf("%w: invalid ttl duration (use Go duration like 15m, 12h, 72h)", errValidation)
		}
		if parsed < minInviteTTL || parsed > maxInviteTTL {
			return 0, false, fmt.Errorf("%w: ttl must be between 5m and 72h", errValidation)
		}
		fromStr = parsed
	}
	var fromMin time.Duration
	if ttlMinutes > 0 {
		if ttlMinutes < minInviteTTLMinutes || ttlMinutes > maxInviteTTLMinutes {
			return 0, false, fmt.Errorf("%w: ttlMinutes must be between %d and %d", errValidation, minInviteTTLMinutes, maxInviteTTLMinutes)
		}
		fromMin = time.Duration(ttlMinutes) * time.Minute
	}
	if fromStr > 0 && fromMin > 0 && fromStr != fromMin {
		return 0, false, fmt.Errorf("%w: ttl (%s) conflicts with ttlMinutes (%d)", errValidation, ttlStr, ttlMinutes)
	}
	if fromStr > 0 {
		return fromStr, true, nil
	}
	return fromMin, true, nil
}

type Permit struct {
	Salt        string `json:"salt"`
	Code        string `json:"code"`
	From        int64  `json:"from"`
	Until       int64  `json:"until"`
	FullLedger  bool   `json:"fullLedger"`
	HistoryFrom int64  `json:"historyFrom,omitempty"`
}

type deviceAccess struct {
	DeviceID                 string   `json:"deviceId"`
	Label                    string   `json:"label,omitempty"`
	Exchange                 string   `json:"exchange,omitempty"`
	Expires                  int64    `json:"expires,omitempty"`
	MaxUses                  int      `json:"maxUses,omitempty"`
	Uses                     int      `json:"uses,omitempty"`
	Upload                   string   `json:"upload,omitempty"`
	Permit                   Permit   `json:"permit"`
	History                  bool     `json:"history,omitempty"`
	ExplicitHistoryFrom      int64    `json:"explicitHistoryFrom,omitempty"`
	AllowNativeRemote        bool     `json:"allowNativeRemote,omitempty"`
	IssuedAt                 int64    `json:"issuedAt,omitempty"`
	RedeemedAt               int64    `json:"redeemedAt,omitempty"`
	Revoked                  bool     `json:"revoked,omitempty"`
	Client                   string   `json:"client,omitempty"`
	Platform                 string   `json:"platform,omitempty"`
	Version                  string   `json:"version,omitempty"`
	State                    string   `json:"state,omitempty"`
	LastSeen                 int64    `json:"lastSeen,omitempty"`
	PlusVersion              string   `json:"plusVersion,omitempty"`
	PlusState                string   `json:"plusState,omitempty"`
	PlusSeen                 int64    `json:"plusSeen,omitempty"`
	IntegrityStatus          string   `json:"integrityStatus,omitempty"`
	IntegrityReason          string   `json:"integrityReason,omitempty"`
	IntegrityHash            string   `json:"integrityHash,omitempty"`
	IntegrityObservedVersion string   `json:"integrityObservedVersion,omitempty"`
	IntegrityMaxVersion      string   `json:"integrityMaxVersion,omitempty"`
	IntegrityAttestVersion   string   `json:"integrityAttestVersion,omitempty"`
	IntegrityCheckedAt       int64    `json:"integrityCheckedAt,omitempty"`
	IntegrityRejectedAt      int64    `json:"integrityRejectedAt,omitempty"`
	IntegrityRejectCount     int      `json:"integrityRejectCount,omitempty"`
	Audit                    []string `json:"audit,omitempty"`
}

func (slot deviceAccess) isActive(now time.Time) bool {
	return !slot.Revoked && slot.Upload != "" && slot.Permit.active(now)
}

func (slot deviceAccess) effectivePlatform() string {
	return effectiveUpdatePlatform(slot.Platform)
}

func (slot deviceAccess) effectiveMaxUses() int {
	if slot.MaxUses > 1 {
		return slot.MaxUses
	}
	return 1
}

func (slot deviceAccess) remainingUses() int {
	if slot.Revoked || slot.Upload != "" || slot.Exchange == "" {
		return 0
	}
	rem := slot.effectiveMaxUses() - slot.Uses
	if rem < 0 {
		return 0
	}
	return rem
}

func (slot deviceAccess) isPending(now time.Time) bool {
	return !slot.Revoked && slot.Upload == "" && slot.Exchange != "" && now.UnixMilli() < slot.Expires && slot.Permit.active(now) && slot.remainingUses() > 0
}

func (slot deviceAccess) state(now time.Time) string {
	switch {
	case slot.Revoked:
		return "revoked"
	case slot.isActive(now):
		return "active"
	case slot.isPending(now):
		return "pending"
	case slot.Upload == "" && slot.Uses > 0:
		return "none"
	case slot.Permit.From != 0:
		return "expired"
	default:
		return "none"
	}
}

func (slot deviceAccess) clientInfo(now time.Time, interval int) (client, version, state string, lastSeen int64, online bool) {
	nowMS := now.UnixMilli()
	if slot.Client != "" {
		st := slot.State
		on := slot.LastSeen > 0 && nowMS-slot.LastSeen <= int64(2*interval)*1000 && slot.State != "offline"
		if !on {
			st = "offline"
		}
		return slot.Client, slot.Version, st, slot.LastSeen, on
	}
	if slot.PlusVersion != "" {
		st := slot.PlusState
		on := slot.PlusSeen > 0 && nowMS-slot.PlusSeen <= int64(2*interval)*1000 && slot.PlusState != "offline"
		if !on {
			st = "offline"
		}
		return "magpie-plus", slot.PlusVersion, st, slot.PlusSeen, on
	}
	return "", "", "", 0, false
}

type authorization struct {
	Exchange          string `json:"exchange,omitempty"`
	Expires           int64  `json:"expires,omitempty"`
	Upload            string `json:"upload,omitempty"`
	Permit            Permit `json:"permit"`
	History           bool   `json:"history,omitempty"`
	AllowNativeRemote bool   `json:"allowNativeRemote,omitempty"`
	Client            string `json:"client,omitempty"`
	Version           string `json:"version,omitempty"`
	State             string `json:"state,omitempty"`
	LastSeen          int64  `json:"lastSeen,omitempty"`
	// Built-in Magpie Plus uploader telemetry, kept apart from the member
	// plugin's so it cannot overwrite what the plugin reports.
	PlusVersion string         `json:"plusVersion,omitempty"`
	PlusState   string         `json:"plusState,omitempty"`
	PlusSeen    int64          `json:"plusSeen,omitempty"`
	Devices     []deviceAccess `json:"devices,omitempty"`
}

func (record authorization) slots() []deviceAccess {
	if len(record.Devices) > 0 {
		out := make([]deviceAccess, len(record.Devices))
		copy(out, record.Devices)
		for i := range out {
			if out[i].DeviceID == "" {
				out[i].DeviceID = defaultDeviceID
			}
		}
		return out
	}
	if record.Upload == "" && record.Exchange == "" && record.Permit.From == 0 && record.Expires == 0 && record.Client == "" && record.PlusVersion == "" {
		return nil
	}
	return []deviceAccess{{
		DeviceID:          defaultDeviceID,
		Exchange:          record.Exchange,
		Expires:           record.Expires,
		Upload:            record.Upload,
		Permit:            record.Permit,
		History:           record.History,
		AllowNativeRemote: record.AllowNativeRemote,
		IssuedAt:          record.Permit.From,
		Client:            record.Client,
		Version:           record.Version,
		State:             record.State,
		LastSeen:          record.LastSeen,
		PlusVersion:       record.PlusVersion,
		PlusState:         record.PlusState,
		PlusSeen:          record.PlusSeen,
	}}
}

func (record *authorization) setDevices(slots []deviceAccess) {
	*record = authorization{Devices: slices.Clone(slots)}
}

func (record authorization) activeCount(now time.Time) int {
	n := 0
	for _, slot := range record.slots() {
		if slot.isActive(now) {
			n++
		}
	}
	return n
}

func (record authorization) pendingCount(now time.Time) int {
	n := 0
	for _, slot := range record.slots() {
		if slot.isPending(now) {
			n++
		}
	}
	return n
}

func (record authorization) liveSlots(now time.Time) []deviceAccess {
	var out []deviceAccess
	for _, slot := range record.slots() {
		if slot.isActive(now) || slot.isPending(now) {
			out = append(out, slot)
		}
	}
	return out
}

func (record authorization) summaryState(now time.Time) (string, int64) {
	var maxUntil int64
	hasActive, hasPending, hasExpired := false, false, false
	for _, slot := range record.slots() {
		if slot.Revoked {
			continue
		}
		switch {
		case slot.isActive(now):
			hasActive = true
			if slot.Permit.Until > maxUntil {
				maxUntil = slot.Permit.Until
			}
		case slot.isPending(now):
			hasPending = true
		case slot.Upload == "" && slot.Uses > 0:
			// Partially-used reusable invite whose TTL elapsed; redeemed devices carry state.
		case slot.Permit.From != 0:
			hasExpired = true
		}
	}
	switch {
	case hasActive:
		return "active", maxUntil
	case hasPending:
		return "pending", 0
	case hasExpired:
		return "expired", 0
	default:
		return "", 0
	}
}

func (record authorization) primaryClientSlot(now time.Time, interval int) *deviceAccess {
	var best *deviceAccess
	bestScore := -1
	var bestSeen int64
	for _, slot := range record.slots() {
		if slot.Revoked {
			continue
		}
		client, _, _, lastSeen, online := slot.clientInfo(now, interval)
		if client == "" {
			continue
		}
		score := 0
		if slot.isActive(now) {
			score += 4
		}
		if online {
			score += 2
		}
		if slot.Client != "" {
			score += 1
		}
		if best == nil || score > bestScore || (score == bestScore && lastSeen > bestSeen) {
			copied := slot
			best = &copied
			bestScore = score
			bestSeen = lastSeen
		}
	}
	return best
}

func newDeviceID(existing []deviceAccess) string {
	used := make(map[string]bool, len(existing))
	for _, slot := range existing {
		used[slot.DeviceID] = true
	}
	for range 16 {
		candidate := "dev_" + randomKey()[:8]
		if !used[candidate] {
			return candidate
		}
	}
	return "dev_" + randomKey()[:12]
}

func nextDefaultDeviceLabel(existing []deviceAccess) string {
	used := make(map[string]bool, len(existing))
	for _, slot := range existing {
		if slot.Label != "" {
			used[slot.Label] = true
		}
	}
	for i := len(existing) + 1; i <= len(existing)+maxDevicesPerUser+4; i++ {
		candidate := "设备 " + strconv.Itoa(i)
		if !used[candidate] {
			return candidate
		}
	}
	return "设备 " + strconv.Itoa(len(existing)+1)
}

func nextReusableDeviceLabel(baseLabel string, existing []deviceAccess, skipIdx int) string {
	used := make(map[string]bool, len(existing))
	for i, slot := range existing {
		if i == skipIdx || slot.Revoked {
			continue
		}
		if lbl := strings.TrimSpace(slot.Label); lbl != "" {
			used[lbl] = true
		}
	}
	base := strings.TrimSpace(baseLabel)
	if base == "" {
		for i := 1; i <= len(existing)+maxDevicesPerUser+8; i++ {
			cand := "设备 " + strconv.Itoa(i)
			if !used[cand] {
				return cand
			}
		}
		return "设备 " + strconv.Itoa(len(existing)+1)
	}
	if rest, ok := strings.CutPrefix(base, "设备 "); ok {
		if startN, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && startN >= 1 {
			for i := startN; i <= startN+len(existing)+maxDevicesPerUser+8; i++ {
				cand := "设备 " + strconv.Itoa(i)
				if !used[cand] {
					return cand
				}
			}
		}
	}
	if !used[base] {
		return base
	}
	baseRunes := []rune(base)
	for i := 2; i <= len(existing)+maxDevicesPerUser+8; i++ {
		suffix := " " + strconv.Itoa(i)
		prefix := base
		if len(baseRunes)+len([]rune(suffix)) > 40 {
			prefix = strings.TrimSpace(string(baseRunes[:40-len([]rune(suffix))]))
		}
		cand := prefix + suffix
		if !used[cand] {
			return cand
		}
	}
	return base
}

type issueResult struct {
	Code              string
	DeviceID          string
	Label             string
	Mode              string
	ExpiresAt         time.Time
	ActiveCount       int
	PendingCount      int
	MaxUses           int
	HistoryFrom       int64
	AllowNativeRemote bool
}

type redemption struct {
	Upload string `json:"upload"`
	Permit Permit `json:"permit"`
}

func (permit Permit) binding() string {
	data, _ := json.Marshal(permit)
	return digest(string(data))
}

// Binding returns the SHA-256 digest of this permit for local slot pinning.
func (permit Permit) Binding() string {
	return permit.binding()
}

// LoginBinding returns the anonymous SHA-256 hex key for a normalized login email.
func LoginBinding(login string) string {
	norm := strings.ToLower(strings.TrimSpace(login))
	if norm == "" {
		return ""
	}
	return digest(norm)
}

// MatchesIdentity reports whether this permit belongs to login regardless of
// whether the permit time window is still active.
func (permit Permit) MatchesIdentity(login string) bool {
	if !validHex(permit.Salt, 64) || !validHex(permit.Code, 16) {
		return false
	}
	tag := identityTag(permit.Salt, login)
	return len(tag) == 64 && hmac.Equal([]byte(tag[:16]), []byte(permit.Code))
}

func randomKey() string {
	var key [32]byte
	rand.Read(key[:])
	return hex.EncodeToString(key[:])
}

func personID(group, member string) string { return digest(group + "\x00" + member) }

func identityTag(key, login string) string {
	login = strings.ToLower(strings.TrimSpace(login))
	address, err := mail.ParseAddress(login)
	if err != nil || address.Address != login || strings.ContainsAny(login, " \r\n") {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("family-agy\x00" + login))
	return hex.EncodeToString(mac.Sum(nil))
}

func (permit Permit) active(now time.Time) bool {
	return validHex(permit.Salt, 64) && validHex(permit.Code, 16) && permit.From > 0 && permit.From <= now.UnixMilli() &&
		now.UnixMilli() < permit.Until && (permit.HistoryFrom == 0 || permit.HistoryFrom >= permit.From-weekMS && permit.HistoryFrom < permit.From)
}

func (permit Permit) UsageFrom() int64 {
	if permit.HistoryFrom > 0 {
		return permit.HistoryFrom
	}
	return permit.From
}

func (permit Permit) Matches(login string, now time.Time) bool {
	tag := identityTag(permit.Salt, login)
	return permit.active(now) && len(tag) == 64 && hmac.Equal([]byte(tag[:16]), []byte(permit.Code))
}

func (permit Permit) accepts(snap Snapshot) bool {
	if snap.At < permit.From || snap.At >= permit.Until {
		return false
	}
	for _, window := range snap.Windows {
		if len(window.Codes) != 1 || window.Codes[0] != permit.Code || window.Read < permit.From ||
			window.Last != 0 && window.Last < permit.UsageFrom() || window.Reset-weekMS < permit.UsageFrom() && !window.Incomplete {
			return false
		}
		for _, past := range window.Previous {
			if past.Start < permit.UsageFrom() {
				return false
			}
		}
	}
	return true
}

func (srv *Server) lockAccess() (map[string]authorization, func(), error) {
	path := filepath.Join(srv.dir, "access.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return nil, nil, errUnavailable
	}
	records := map[string]authorization{}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return records, unlock, nil
	}
	if err != nil || decodeForwardCompat(raw, &records) != nil || records == nil {
		unlock()
		return nil, nil, errUnavailable
	}
	return records, unlock, nil
}

func (srv *Server) storeAccess(records map[string]authorization) error {
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return steady.WriteFile(filepath.Join(srv.dir, "access.json"), data, 0600)
}

func (srv *Server) Invite(group, member, login string, fullLedger bool) (string, error) {
	return srv.issue(personID(group, member), login, fullLedger, false)
}

func (srv *Server) issue(id, login string, fullLedger, history bool) (string, error) {
	code, _, err := srv.issueWithTTL(id, login, fullLedger, history, defaultInviteTTL)
	return code, err
}

func (srv *Server) issueWithTTL(id, login string, fullLedger, history bool, ttl time.Duration) (string, time.Time, error) {
	res, err := srv.issueDevice(id, login, fullLedger, history, ttl, "", "")
	if err != nil {
		return "", time.Time{}, err
	}
	return res.Code, res.ExpiresAt, nil
}

func (srv *Server) prepareIssueSlots(records map[string]authorization, id, login string, now time.Time, requestedMode, label string) (kept []deviceAccess, effectiveMode, effectiveLabel string, activeCount int, err error) {
	for other, record := range records {
		if other == id || srv.people[other].group == nil {
			continue
		}
		for _, slot := range record.liveSlots(now) {
			if slot.Permit.Matches(login, now) {
				return nil, "", "", 0, ErrDenied
			}
		}
	}
	current := records[id]
	live := current.liveSlots(now)
	hasActive := false
	for _, slot := range live {
		if slot.isActive(now) {
			hasActive = true
			activeCount++
		}
	}
	effectiveMode = requestedMode
	if effectiveMode == "" {
		if hasActive {
			effectiveMode = inviteModeAddDevice
		} else {
			effectiveMode = inviteModeReplace
		}
	}
	if effectiveMode == inviteModeReplace {
		kept = nil
		activeCount = 0
	} else {
		kept = live
		if len(kept) >= maxDevicesPerUser {
			return nil, "", "", activeCount, fmt.Errorf("%w: member already has %d active/pending devices (maximum %d); revoke a device or use mode=replace", errValidation, len(kept), maxDevicesPerUser)
		}
	}
	effectiveLabel = label
	if effectiveLabel == "" {
		effectiveLabel = nextDefaultDeviceLabel(kept)
	}
	return kept, effectiveMode, effectiveLabel, activeCount, nil
}

func resolveExplicitHistoryFrom(access grant, explicitHistoryFrom int64, now time.Time) (int64, error) {
	if explicitHistoryFrom == 0 {
		return 0, nil
	}
	if explicitHistoryFrom < 0 {
		return 0, fmt.Errorf("%w: historyFrom must be >= 0 (Unix ms)", errValidation)
	}
	nowMS := now.UnixMilli()
	if explicitHistoryFrom < nowMS-weekMS || explicitHistoryFrom >= nowMS {
		return 0, fmt.Errorf("%w: historyFrom must be within the past 7 days and earlier than now (Unix ms)", errValidation)
	}
	if access.viewOnly {
		return 0, nil
	}
	if access.group != nil {
		for _, m := range access.group.Members {
			if m.Name == access.writer {
				if effSince := memberEffectiveUsageSince(access.group, m); effSince > explicitHistoryFrom {
					explicitHistoryFrom = effSince
				}
				break
			}
		}
	}
	if explicitHistoryFrom >= nowMS {
		return 0, nil
	}
	return explicitHistoryFrom, nil
}

func (srv *Server) previewIssueDevice(id, login string, ttl time.Duration, mode, label string) (issueResult, error) {
	return srv.previewIssueDeviceWithOptions(id, login, ttl, mode, label, 0, false, 1)
}

func (srv *Server) previewIssueDeviceWithHistory(id, login string, ttl time.Duration, mode, label string, explicitHistoryFrom int64, allowNativeRemote bool) (issueResult, error) {
	return srv.previewIssueDeviceWithOptions(id, login, ttl, mode, label, explicitHistoryFrom, allowNativeRemote, 1)
}

func (srv *Server) previewIssueDeviceWithOptions(id, login string, ttl time.Duration, mode, label string, explicitHistoryFrom int64, allowNativeRemote bool, maxUses int) (issueResult, error) {
	if ttl == 0 {
		ttl = defaultInviteTTL
	}
	if ttl < minInviteTTL || ttl > maxInviteTTL {
		return issueResult{}, fmt.Errorf("%w: invite ttl must be between 5m and 72h", errValidation)
	}
	resolvedMaxUses, err := resolveInviteMaxUses(maxUses)
	if err != nil {
		return issueResult{}, err
	}
	normLabel, err := normalizeDeviceLabel(label)
	if err != nil {
		return issueResult{}, err
	}
	access := srv.people[id]
	if access.group == nil || identityTag("validate", login) == "" {
		return issueResult{}, ErrDenied
	}
	records, unlock, err := srv.lockAccess()
	if err != nil {
		return issueResult{}, err
	}
	defer unlock()
	now := srv.Now()
	resolvedHistoryFrom, err := resolveExplicitHistoryFrom(access, explicitHistoryFrom, now)
	if err != nil {
		return issueResult{}, err
	}
	kept, effectiveMode, effectiveLabel, activeCount, err := srv.prepareIssueSlots(records, id, login, now, mode, normLabel)
	if err != nil {
		return issueResult{}, err
	}
	pendingCount := 1
	for _, slot := range kept {
		if slot.isPending(now) {
			pendingCount++
		}
	}
	return issueResult{
		Label:             effectiveLabel,
		Mode:              effectiveMode,
		ExpiresAt:         now.Add(ttl),
		ActiveCount:       activeCount,
		PendingCount:      pendingCount,
		MaxUses:           resolvedMaxUses,
		HistoryFrom:       resolvedHistoryFrom,
		AllowNativeRemote: allowNativeRemote,
	}, nil
}

func (srv *Server) issueDevice(id, login string, fullLedger, history bool, ttl time.Duration, mode, label string) (issueResult, error) {
	return srv.issueDeviceWithOptions(id, login, fullLedger, history, 0, ttl, mode, label, false, 1)
}

func (srv *Server) issueDeviceWithHistory(id, login string, fullLedger, history bool, explicitHistoryFrom int64, ttl time.Duration, mode, label string, allowNativeRemote bool) (issueResult, error) {
	return srv.issueDeviceWithOptions(id, login, fullLedger, history, explicitHistoryFrom, ttl, mode, label, allowNativeRemote, 1)
}

func (srv *Server) issueDeviceWithOptions(id, login string, fullLedger, history bool, explicitHistoryFrom int64, ttl time.Duration, mode, label string, allowNativeRemote bool, maxUses int) (issueResult, error) {
	if ttl == 0 {
		ttl = defaultInviteTTL
	}
	if ttl < minInviteTTL || ttl > maxInviteTTL {
		return issueResult{}, fmt.Errorf("%w: invite ttl must be between 5m and 72h", errValidation)
	}
	resolvedMaxUses, err := resolveInviteMaxUses(maxUses)
	if err != nil {
		return issueResult{}, err
	}
	normLabel, err := normalizeDeviceLabel(label)
	if err != nil {
		return issueResult{}, err
	}
	secret := randomKey()
	proof := identityTag(secret, login)
	access := srv.people[id]
	if access.group == nil || proof == "" {
		return issueResult{}, ErrDenied
	}
	records, unlock, err := srv.lockAccess()
	if err != nil {
		return issueResult{}, err
	}
	unlocked := false
	releaseAccess := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer releaseAccess()
	now := srv.Now()
	resolvedHistoryFrom, err := resolveExplicitHistoryFrom(access, explicitHistoryFrom, now)
	if err != nil {
		return issueResult{}, err
	}
	if resolvedHistoryFrom > 0 {
		history = true
	}
	kept, effectiveMode, effectiveLabel, activeCount, err := srv.prepareIssueSlots(records, id, login, now, mode, normLabel)
	if err != nil {
		return issueResult{}, err
	}
	var removedIDs []string
	if effectiveMode == inviteModeReplace {
		for _, slot := range records[id].slots() {
			if !slot.Revoked {
				removedIDs = append(removedIDs, slot.DeviceID)
			}
		}
	}
	salt := digest(secret)
	code := identityTag(salt, login)[:16]
	expiresAt := now.Add(ttl)
	devID := newDeviceID(kept)
	storedMaxUses := 0
	if resolvedMaxUses > 1 {
		storedMaxUses = resolvedMaxUses
	}
	newSlot := deviceAccess{
		DeviceID:            devID,
		Label:               effectiveLabel,
		Exchange:            digest(proof),
		Expires:             expiresAt.UnixMilli(),
		MaxUses:             storedMaxUses,
		History:             history,
		ExplicitHistoryFrom: resolvedHistoryFrom,
		AllowNativeRemote:   allowNativeRemote,
		IssuedAt:            now.UnixMilli(),
		Permit:              Permit{Salt: salt, Code: code, From: now.UnixMilli(), Until: now.Add(30 * 24 * time.Hour).UnixMilli(), FullLedger: fullLedger},
	}
	nextSlots := append(kept, newSlot)
	var updated authorization
	updated.setDevices(nextSlots)
	records[id] = updated
	if err := srv.storeAccess(records); err != nil {
		return issueResult{}, err
	}
	pendingCount := 0
	for _, slot := range nextSlots {
		if slot.isPending(now) {
			pendingCount++
		}
	}
	// Release access.json.lock strictly before acquiring ledgerMu inside markDevicesRevoked.
	releaseAccess()
	if len(removedIDs) > 0 && access.group != nil && access.writer != "" {
		if markErr := srv.markDevicesRevoked(access.group.Name, access.writer, removedIDs, now.UnixMilli()); markErr != nil {
			log.Printf("family-usage: mark replaced devices revoked for %s/%s failed: %v", access.group.Name, access.writer, markErr)
		}
	}
	return issueResult{
		Code:              secret + code,
		DeviceID:          devID,
		Label:             effectiveLabel,
		Mode:              effectiveMode,
		ExpiresAt:         expiresAt,
		ActiveCount:       activeCount,
		PendingCount:      pendingCount,
		MaxUses:           resolvedMaxUses,
		HistoryFrom:       resolvedHistoryFrom,
		AllowNativeRemote: allowNativeRemote,
	}, nil
}

func (srv *Server) Revoke(group, member string) error {
	return srv.revoke(personID(group, member))
}

func (srv *Server) revoke(id string) error {
	_, err := srv.revokeDevice(id, "")
	return err
}

func (srv *Server) revokeDevice(id, deviceID string) (int, error) {
	records, unlock, err := srv.lockAccess()
	if err != nil {
		return 0, err
	}
	unlocked := false
	releaseAccess := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer releaseAccess()
	record, ok := records[id]
	if !ok {
		return 0, ErrDenied
	}
	access := srv.people[id]
	revokedAtMS := srv.Now().UnixMilli()
	deviceID = strings.TrimSpace(deviceID)
	var removedIDs []string
	var remaining int
	if deviceID == "" {
		for _, slot := range record.slots() {
			if !slot.Revoked {
				removedIDs = append(removedIDs, slot.DeviceID)
			}
		}
		delete(records, id)
		if err := srv.storeAccess(records); err != nil {
			return 0, err
		}
		remaining = 0
	} else {
		slots := record.slots()
		kept := make([]deviceAccess, 0, len(slots))
		removed := false
		for _, slot := range slots {
			if slot.DeviceID == deviceID && !slot.Revoked {
				removed = true
				removedIDs = append(removedIDs, slot.DeviceID)
				continue
			}
			kept = append(kept, slot)
		}
		if !removed {
			return 0, ErrDenied
		}
		if len(kept) == 0 {
			delete(records, id)
		} else {
			record.setDevices(kept)
			records[id] = record
		}
		if err := srv.storeAccess(records); err != nil {
			return 0, err
		}
		remaining = len(kept)
	}
	// Release access.json.lock strictly before acquiring ledgerMu inside markDevicesRevoked.
	releaseAccess()
	if len(removedIDs) > 0 && access.group != nil && access.writer != "" {
		if markErr := srv.markDevicesRevoked(access.group.Name, access.writer, removedIDs, revokedAtMS); markErr != nil {
			log.Printf("family-usage: mark revoked devices for %s/%s failed: %v", access.group.Name, access.writer, markErr)
		}
	}
	return remaining, nil
}

func (srv *Server) redeem(rw http.ResponseWriter, records map[string]authorization, proof string, now time.Time, history bool) {
	hash := digest(proof)
	for id, record := range records {
		access := srv.people[id]
		if access.group == nil {
			continue
		}
		slots := record.slots()
		for i := range slots {
			slot := &slots[i]
			if slot.Revoked || slot.Upload != "" || slot.Exchange != hash || now.UnixMilli() >= slot.Expires || !slot.Permit.active(now) || slot.remainingUses() <= 0 {
				continue
			}
			activeCount := record.activeCount(now)
			if activeCount >= maxDevicesPerUser {
				rw.WriteHeader(http.StatusUnauthorized)
				return
			}
			var person memberSpec
			if history && !access.viewOnly {
				for _, m := range access.group.Members {
					if m.Name == access.writer {
						person = m
						break
					}
				}
			}
			key := randomKey()
			if slot.effectiveMaxUses() == 1 {
				slot.Upload, slot.Exchange, slot.Expires = digest(key), "", 0
				slot.RedeemedAt = now.UnixMilli()
				if history && !access.viewOnly {
					if slot.ExplicitHistoryFrom > 0 {
						target := max(slot.ExplicitHistoryFrom, slot.Permit.From-weekMS, memberEffectiveUsageSince(access.group, person))
						if target < slot.Permit.From {
							slot.Permit.HistoryFrom = target
						}
					} else if slot.History {
						slot.Permit.HistoryFrom = permitHistoryFromMS(access.group, person, slots, i)
					}
				}
				slot.History = false
				slot.ExplicitHistoryFrom = 0
				record.setDevices(slots)
				records[id] = record
				if srv.storeAccess(records) != nil {
					rw.WriteHeader(http.StatusInternalServerError)
					return
				}
				writeChallengeHeaders(rw, srv.issueChallenge(id, slot.DeviceID, now, true), true)
				rw.Header().Set("Content-Type", "application/json")
				json.NewEncoder(rw).Encode(redemption{key, slot.Permit})
				return
			}

			// Reusable multi-device invite: mint a brand-new independent active device slot
			// and keep the invite template alive until uses >= maxUses or active devices hit cap.
			mintedPermit := slot.Permit
			mintedPermit.HistoryFrom = 0
			minted := deviceAccess{
				DeviceID:          newDeviceID(slots),
				Label:             nextReusableDeviceLabel(slot.Label, slots, i),
				Upload:            digest(key),
				Permit:            mintedPermit,
				AllowNativeRemote: slot.AllowNativeRemote,
				IssuedAt:          slot.IssuedAt,
				RedeemedAt:        now.UnixMilli(),
			}
			slots = append(slots, minted)
			mintedIdx := len(slots) - 1
			tpl := &slots[i]
			if history && !access.viewOnly {
				if tpl.ExplicitHistoryFrom > 0 {
					target := max(tpl.ExplicitHistoryFrom, slots[mintedIdx].Permit.From-weekMS, memberEffectiveUsageSince(access.group, person))
					if target < slots[mintedIdx].Permit.From {
						slots[mintedIdx].Permit.HistoryFrom = target
					}
				} else if tpl.History {
					slots[mintedIdx].Permit.HistoryFrom = permitHistoryFromMS(access.group, person, slots, mintedIdx)
				}
			}
			mintedOut := slots[mintedIdx]
			tpl.Uses++
			if tpl.Uses >= tpl.effectiveMaxUses() || activeCount+1 >= maxDevicesPerUser {
				slots = slices.Delete(slots, i, i+1)
			}
			record.setDevices(slots)
			records[id] = record
			if srv.storeAccess(records) != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
			writeChallengeHeaders(rw, srv.issueChallenge(id, mintedOut.DeviceID, now, true), true)
			rw.Header().Set("Content-Type", "application/json")
			json.NewEncoder(rw).Encode(redemption{key, mintedOut.Permit})
			return
		}
	}
	rw.WriteHeader(http.StatusUnauthorized)
}
