package family

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Dynamic challenge-response attestation request headers (attest-v1).
	hdrAttestVersion    = "X-Magpie-Attest-Version"
	hdrAttestTimestamp  = "X-Magpie-Attest-Timestamp"
	hdrAttestNonce      = "X-Magpie-Attest-Nonce"
	hdrAttestBodySHA256 = "X-Magpie-Attest-Body-SHA256"
	hdrAttestSig        = "X-Magpie-Attest-Sig"

	// Dynamic challenge-response server response headers (attest-v1).
	hdrChallenge        = "X-Magpie-Challenge"
	hdrChallengeExpires = "X-Magpie-Challenge-Expires"
	hdrChallengeSalt    = "X-Magpie-Challenge-Salt"

	attestProtocolVersion      = "v1"
	integrityChallengeExpired  = "challenge-expired"
	integrityChallengeRequired = "challenge-required"

	defaultChallengeTTL    = 5 * time.Minute
	maxChallengeTTL        = 5 * time.Minute
	defaultAttestClockSkew = 120 * time.Second
	maxAttestClockSkew     = 300 * time.Second
	defaultMaxChallenges   = 4096
	defaultMaxSessionSalts = 8192
)

type challengeEntry struct {
	accessID    string
	deviceID    string
	sessionSalt string
	expiresAt   time.Time
	used        bool
}

type sessionSaltEntry struct {
	slotKey string
	salt    string
}

type issuedChallenge struct {
	nonce       string
	expiresAt   time.Time
	sessionSalt string
	saltCreated bool
}

type challengeConsumeResult int

const (
	challengeConsumeOK challengeConsumeResult = iota
	challengeConsumeNotFound
	challengeConsumeUsed
	challengeConsumeExpired
	challengeConsumeWrongOwner
)

// challengeStore manages short-lived, single-use attestation nonces and
// per-device session salts in memory. It holds its own mutex and never
// performs file I/O or acquires Server/access locks while locked.
type challengeStore struct {
	mu         sync.Mutex
	entries    map[string]*challengeEntry
	salts      map[string]*list.Element
	saltLRU    *list.List
	ttl        time.Duration
	maxEntries int
	maxSalts   int
}

func newChallengeStore() *challengeStore {
	return &challengeStore{
		entries:    make(map[string]*challengeEntry),
		salts:      make(map[string]*list.Element),
		saltLRU:    list.New(),
		ttl:        defaultChallengeTTL,
		maxEntries: defaultMaxChallenges,
		maxSalts:   defaultMaxSessionSalts,
	}
}

func randomChallengeHex() string {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}

func normalizeChallengeDeviceID(deviceID string) string {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return defaultDeviceID
	}
	return deviceID
}

func challengeSlotKey(accessID, deviceID string) string {
	return accessID + "\x00" + normalizeChallengeDeviceID(deviceID)
}

func (cs *challengeStore) effectiveTTL() time.Duration {
	if cs == nil || cs.ttl <= 0 || cs.ttl > maxChallengeTTL {
		return defaultChallengeTTL
	}
	return cs.ttl
}

func (cs *challengeStore) sweepLocked(now time.Time) {
	if cs.maxEntries <= 0 {
		cs.maxEntries = defaultMaxChallenges
	}
	if len(cs.entries) < cs.maxEntries {
		return
	}
	// First drop all expired entries.
	for nonce, entry := range cs.entries {
		if !now.Before(entry.expiresAt) {
			delete(cs.entries, nonce)
		}
	}
	if len(cs.entries) < cs.maxEntries {
		return
	}
	// Next drop already-consumed entries if still at capacity.
	for nonce, entry := range cs.entries {
		if entry.used {
			delete(cs.entries, nonce)
			if len(cs.entries) < cs.maxEntries {
				return
			}
		}
	}
	// Finally evict oldest entries until below capacity.
	for len(cs.entries) >= cs.maxEntries {
		var oldestNonce string
		var oldestExp time.Time
		first := true
		for nonce, entry := range cs.entries {
			if first || entry.expiresAt.Before(oldestExp) {
				oldestNonce = nonce
				oldestExp = entry.expiresAt
				first = false
			}
		}
		if first {
			break
		}
		delete(cs.entries, oldestNonce)
	}
}

// issue generates and stores a new single-use challenge bound to
// (accessID, deviceID). When ensureSalt is true, it also ensures a per-device
// session salt is bound for key derivation.
func (cs *challengeStore) issue(accessID, deviceID string, now time.Time, ensureSalt bool) issuedChallenge {
	if cs == nil || strings.TrimSpace(accessID) == "" {
		return issuedChallenge{}
	}
	deviceID = normalizeChallengeDeviceID(deviceID)
	nonce := randomChallengeHex()
	var candidateSalt string
	if ensureSalt {
		candidateSalt = randomChallengeHex()
	}
	ttl := cs.effectiveTTL()
	expiresAt := now.UTC().Add(ttl)
	slotKey := challengeSlotKey(accessID, deviceID)

	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.entries == nil {
		cs.entries = make(map[string]*challengeEntry)
	}
	if cs.salts == nil {
		cs.salts = make(map[string]*list.Element)
	}
	if cs.saltLRU == nil {
		cs.saltLRU = list.New()
	}
	cs.sweepLocked(now)
	var salt string
	saltCreated := false
	if elem, ok := cs.salts[slotKey]; ok {
		cs.saltLRU.MoveToFront(elem)
		salt = elem.Value.(*sessionSaltEntry).salt
	} else if ensureSalt {
		if cs.maxSalts <= 0 {
			cs.maxSalts = defaultMaxSessionSalts
		}
		for len(cs.salts) >= cs.maxSalts {
			oldest := cs.saltLRU.Back()
			if oldest == nil {
				break
			}
			cs.saltLRU.Remove(oldest)
			delete(cs.salts, oldest.Value.(*sessionSaltEntry).slotKey)
		}
		salt = candidateSalt
		elem := cs.saltLRU.PushFront(&sessionSaltEntry{
			slotKey: slotKey,
			salt:    salt,
		})
		cs.salts[slotKey] = elem
		saltCreated = true
	}
	cs.entries[nonce] = &challengeEntry{
		accessID:    accessID,
		deviceID:    deviceID,
		sessionSalt: salt,
		expiresAt:   expiresAt,
		used:        false,
	}
	return issuedChallenge{
		nonce:       nonce,
		expiresAt:   expiresAt,
		sessionSalt: salt,
		saltCreated: saltCreated,
	}
}

// consume atomically validates and marks a nonce as used for (accessID, deviceID).
// A valid nonce can succeed at most once; subsequent attempts observe
// challengeConsumeUsed. Cross-slot attempts do not invalidate the owner's nonce.
func (cs *challengeStore) consume(nonce, accessID, deviceID string, now time.Time) (challengeConsumeResult, string) {
	if cs == nil {
		return challengeConsumeNotFound, ""
	}
	nonce = strings.TrimSpace(nonce)
	if nonce == "" {
		return challengeConsumeNotFound, ""
	}
	deviceID = normalizeChallengeDeviceID(deviceID)

	cs.mu.Lock()
	defer cs.mu.Unlock()
	entry, ok := cs.entries[nonce]
	if !ok {
		return challengeConsumeNotFound, ""
	}
	if entry.accessID != accessID || entry.deviceID != deviceID {
		return challengeConsumeWrongOwner, ""
	}
	if entry.used {
		return challengeConsumeUsed, ""
	}
	if !now.Before(entry.expiresAt) {
		entry.used = true
		return challengeConsumeExpired, ""
	}
	entry.used = true
	if cs.salts != nil && cs.saltLRU != nil {
		if elem, ok := cs.salts[challengeSlotKey(accessID, deviceID)]; ok {
			cs.saltLRU.MoveToFront(elem)
		}
	}
	return challengeConsumeOK, entry.sessionSalt
}

func (srv *Server) effectiveAttestClockSkew() time.Duration {
	if srv == nil || srv.attestClockSkew <= 0 {
		return defaultAttestClockSkew
	}
	if srv.attestClockSkew > maxAttestClockSkew {
		return maxAttestClockSkew
	}
	return srv.attestClockSkew
}

func (srv *Server) issueChallenge(accessID, deviceID string, now time.Time, ensureSalt bool) issuedChallenge {
	if srv == nil || srv.challenges == nil || strings.TrimSpace(accessID) == "" {
		return issuedChallenge{}
	}
	return srv.challenges.issue(accessID, deviceID, now, ensureSalt)
}

func writeChallengeHeaders(rw http.ResponseWriter, issued issuedChallenge, includeSalt bool) {
	if rw == nil || issued.nonce == "" {
		return
	}
	rw.Header().Set(hdrChallenge, issued.nonce)
	if !issued.expiresAt.IsZero() {
		rw.Header().Set(hdrChallengeExpires, strconv.FormatInt(issued.expiresAt.Unix(), 10))
	}
	if includeSalt && issued.sessionSalt != "" {
		rw.Header().Set(hdrChallengeSalt, issued.sessionSalt)
	}
}

func isAttestV1Request(req *http.Request) bool {
	return req != nil && strings.TrimSpace(req.Header.Get(hdrAttestVersion)) == attestProtocolVersion
}

func hasAnyAttestHeader(req *http.Request) bool {
	if req == nil {
		return false
	}
	return strings.TrimSpace(req.Header.Get(hdrAttestVersion)) != "" ||
		strings.TrimSpace(req.Header.Get(hdrAttestTimestamp)) != "" ||
		strings.TrimSpace(req.Header.Get(hdrAttestNonce)) != "" ||
		strings.TrimSpace(req.Header.Get(hdrAttestBodySHA256)) != "" ||
		strings.TrimSpace(req.Header.Get(hdrAttestSig)) != ""
}

// bodySHA256Hex computes the lowercase hex SHA-256 digest of raw HTTP body bytes.
func bodySHA256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// deriveDeviceAttestKey derives the 32-byte per-device HMAC-SHA256 signing key
// matching agy-family-usage's attest-v1 protocol specification.
func deriveDeviceAttestKey(uploadToken string, grant Permit, binaryHash, manifestHash, sessionSalt string) []byte {
	trimmedToken := strings.TrimSpace(uploadToken)
	keyMaterial := []byte(trimmedToken)
	if raw, err := hex.DecodeString(trimmedToken); err == nil && len(raw) > 0 {
		keyMaterial = raw
	}
	mac := hmac.New(sha256.New, keyMaterial)
	mac.Write([]byte("agy-family-usage/device-session-key/v1\n"))
	mac.Write([]byte(strings.TrimSpace(grant.Salt) + "\n"))
	mac.Write([]byte(strings.TrimSpace(grant.Code) + "\n"))
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(binaryHash)) + "\n"))
	mac.Write([]byte(strings.TrimSpace(manifestHash) + "\n"))
	mac.Write([]byte(strings.TrimSpace(sessionSalt) + "\n"))
	return mac.Sum(nil)
}

// attestCanonicalString builds the newline-delimited canonical signing string
// matching agy-family-usage's attest-v1 protocol specification.
func attestCanonicalString(method, path string, timestampSec int64, nonce, binaryHash, manifestHash, bodyHash string) string {
	return fmt.Sprintf("agy-family-usage/attest/v1\n%s\n%s\n%s\n%d\n%s\n%s\n%s\n%s\n",
		attestProtocolVersion,
		strings.ToUpper(strings.TrimSpace(method)),
		path,
		timestampSec,
		strings.TrimSpace(nonce),
		strings.ToLower(strings.TrimSpace(binaryHash)),
		strings.TrimSpace(manifestHash),
		strings.ToLower(strings.TrimSpace(bodyHash)),
	)
}

func computeAttestHMAC(deviceKey []byte, canonical string) []byte {
	mac := hmac.New(sha256.New, deviceKey)
	mac.Write([]byte(canonical))
	return mac.Sum(nil)
}

type attestVerifyInput struct {
	accessID    string
	deviceID    string
	uploadToken string
	rawBody     []byte
	now         time.Time
}

func (srv *Server) verifyAttestV1(req *http.Request, slot deviceAccess, base integrityVerdict, input attestVerifyInput, binaryHash, manifestHash string) integrityVerdict {
	now := input.now
	if now.IsZero() {
		if srv != nil && srv.Now != nil {
			now = srv.Now()
		} else {
			now = time.Now()
		}
	}

	// 1. Verify raw request body SHA-256 digest before nonce checks so body
	// tampering is always hard-rejected with 403 Forbidden.
	actualBodyHash := bodySHA256Hex(input.rawBody)
	hdrBodyHash := strings.ToLower(strings.TrimSpace(req.Header.Get(hdrAttestBodySHA256)))
	if !validHex(hdrBodyHash, 64) || !hmac.Equal([]byte(hdrBodyHash), []byte(actualBodyHash)) {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "attest-v1 请求体 SHA-256 摘要不匹配",
			ObservedHash:    base.ObservedHash,
			ObservedVersion: base.ObservedVersion,
			ShouldRecord:    true,
		}
	}

	// 2. Validate signature header format.
	hdrSigHex := strings.ToLower(strings.TrimSpace(req.Header.Get(hdrAttestSig)))
	hdrSigBytes, err := hex.DecodeString(hdrSigHex)
	if err != nil || len(hdrSigBytes) != sha256.Size {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "attest-v1 签名格式非法或缺失",
			ObservedHash:    base.ObservedHash,
			ObservedVersion: base.ObservedVersion,
			ShouldRecord:    true,
		}
	}

	// 3. Validate timestamp syntax.
	rawTS := strings.TrimSpace(req.Header.Get(hdrAttestTimestamp))
	tsSec, err := strconv.ParseInt(rawTS, 10, 64)
	if rawTS == "" || err != nil || tsSec <= 0 {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "attest-v1 时间戳格式非法或缺失",
			ObservedHash:    base.ObservedHash,
			ObservedVersion: base.ObservedVersion,
			ShouldRecord:    true,
		}
	}

	// 4. Validate and atomically consume the one-time server challenge nonce.
	hdrNonce := strings.TrimSpace(req.Header.Get(hdrAttestNonce))
	if hdrNonce == "" {
		return integrityVerdict{
			Allowed:         false,
			Reason:          "缺少一次性挑战 Nonce，请使用新挑战重试",
			ChallengeStatus: integrityChallengeRequired,
			NextChallenge:   srv.issueChallenge(input.accessID, input.deviceID, now, true),
		}
	}

	consumeRes, sessionSalt := srv.challenges.consume(hdrNonce, input.accessID, input.deviceID, now)
	switch consumeRes {
	case challengeConsumeOK:
		// Consumed atomically; proceed to clock skew & HMAC verification.
	case challengeConsumeWrongOwner:
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "attest-v1 挑战 Nonce 与当前设备槽位不匹配",
			ObservedHash:    base.ObservedHash,
			ObservedVersion: base.ObservedVersion,
			ShouldRecord:    true,
		}
	default:
		// Not found, already used (replay), or expired -> 409 challenge-expired + fresh challenge.
		return integrityVerdict{
			Allowed:         false,
			Reason:          "一次性挑战 Nonce 已过期或已消费，请使用新挑战重试",
			ChallengeStatus: integrityChallengeExpired,
			NextChallenge:   srv.issueChallenge(input.accessID, input.deviceID, now, true),
		}
	}

	// 5. Enforce clock skew window (default 120s, max 300s).
	skewSec := int64(srv.effectiveAttestClockSkew() / time.Second)
	diff := now.Unix() - tsSec
	if diff < 0 {
		diff = -diff
	}
	if diff > skewSec {
		return integrityVerdict{
			Allowed:         false,
			Reason:          "attest-v1 请求时间戳超出允许时钟偏移窗口",
			ChallengeStatus: integrityChallengeExpired,
			NextChallenge:   srv.issueChallenge(input.accessID, input.deviceID, now, true),
		}
	}

	// 6. Verify HMAC-SHA256 signature in constant time.
	deviceKey := deriveDeviceAttestKey(input.uploadToken, slot.Permit, binaryHash, manifestHash, sessionSalt)
	canonical := attestCanonicalString(req.Method, req.URL.Path, tsSec, hdrNonce, binaryHash, manifestHash, actualBodyHash)
	expectedSig := computeAttestHMAC(deviceKey, canonical)
	if !hmac.Equal(hdrSigBytes, expectedSig) {
		return integrityVerdict{
			Allowed:         false,
			Status:          integrityStatusTampered,
			Reason:          "attest-v1 HMAC-SHA256 签名校验失败",
			ObservedHash:    base.ObservedHash,
			ObservedVersion: base.ObservedVersion,
			ShouldRecord:    true,
		}
	}

	return base
}
