package family

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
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
)

var errValidation = errors.New("validation error")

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

type authorization struct {
	Exchange string `json:"exchange,omitempty"`
	Expires  int64  `json:"expires,omitempty"`
	Upload   string `json:"upload,omitempty"`
	Permit   Permit `json:"permit"`
	History  bool   `json:"history,omitempty"`
	Client   string `json:"client,omitempty"`
	Version  string `json:"version,omitempty"`
	State    string `json:"state,omitempty"`
	LastSeen int64  `json:"lastSeen,omitempty"`
	// Built-in Magpie Plus uploader telemetry, kept apart from the member
	// plugin's so it cannot overwrite what the plugin reports.
	PlusVersion string `json:"plusVersion,omitempty"`
	PlusState   string `json:"plusState,omitempty"`
	PlusSeen    int64  `json:"plusSeen,omitempty"`
}

type redemption struct {
	Upload string `json:"upload"`
	Permit Permit `json:"permit"`
}

func (permit Permit) binding() string {
	data, _ := json.Marshal(permit)
	return digest(string(data))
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
	if err != nil || decode(raw, &records) != nil || records == nil {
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
	if ttl == 0 {
		ttl = defaultInviteTTL
	}
	if ttl < minInviteTTL || ttl > maxInviteTTL {
		return "", time.Time{}, fmt.Errorf("%w: invite ttl must be between 5m and 72h", errValidation)
	}
	secret := randomKey()
	proof := identityTag(secret, login)
	if srv.people[id].group == nil || proof == "" {
		return "", time.Time{}, ErrDenied
	}
	records, unlock, err := srv.lockAccess()
	if err != nil {
		return "", time.Time{}, err
	}
	defer unlock()
	now := srv.Now()
	for other, record := range records {
		if other != id && srv.people[other].group != nil && (record.Upload != "" || record.Expires > now.UnixMilli()) && record.Permit.Matches(login, now) {
			return "", time.Time{}, ErrDenied
		}
	}
	salt := digest(secret)
	code := identityTag(salt, login)[:16]
	expiresAt := now.Add(ttl)
	records[id] = authorization{Exchange: digest(proof), Expires: expiresAt.UnixMilli(), History: history,
		Permit: Permit{Salt: salt, Code: code, From: now.UnixMilli(), Until: now.Add(30 * 24 * time.Hour).UnixMilli(), FullLedger: fullLedger}}
	if err := srv.storeAccess(records); err != nil {
		return "", time.Time{}, err
	}
	return secret + code, expiresAt, nil
}

func (srv *Server) Revoke(group, member string) error {
	return srv.revoke(personID(group, member))
}

func (srv *Server) revoke(id string) error {
	records, unlock, err := srv.lockAccess()
	if err != nil {
		return err
	}
	defer unlock()
	if _, ok := records[id]; !ok {
		return ErrDenied
	}
	delete(records, id)
	return srv.storeAccess(records)
}

func (srv *Server) redeem(rw http.ResponseWriter, records map[string]authorization, proof string, now time.Time, history bool) {
	hash := digest(proof)
	for id, record := range records {
		access := srv.people[id]
		if record.Exchange != hash || now.UnixMilli() >= record.Expires || !record.Permit.active(now) || access.group == nil {
			continue
		}
		key := randomKey()
		record.Upload, record.Exchange, record.Expires = digest(key), "", 0
		if history && record.History && !access.viewOnly {
			record.Permit.HistoryFrom = record.Permit.From - weekMS
		}
		record.History = false
		records[id] = record
		if srv.storeAccess(records) != nil {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(redemption{key, record.Permit})
		return
	}
	rw.WriteHeader(http.StatusUnauthorized)
}
