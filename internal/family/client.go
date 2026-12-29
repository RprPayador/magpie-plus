package family

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

// UploadSlot stores one account's local family upload credentials.
// Binding is sha256(lower(login)) for multi-slot entries, or the legacy
// permit digest until the account login is next observed.
type UploadSlot struct {
	Binding       string `json:"binding"`
	PermitBinding string `json:"permitBinding,omitempty"`
	Upload        string `json:"upload"`
	Permit        Permit `json:"permit"`
	Server        string `json:"server,omitempty"`
	MemberURL     string `json:"memberURL,omitempty"`
	Cert          string `json:"cert,omitempty"`
}

func (slot UploadSlot) PermitHash() string {
	if slot.PermitBinding != "" {
		return slot.PermitBinding
	}
	return slot.Binding
}

func (slot UploadSlot) EffectiveServer(defaultBase, defaultCert string) (string, string) {
	if slot.Server != "" {
		return slot.Server, slot.Cert
	}
	return defaultBase, defaultCert
}

func (slot UploadSlot) MatchesLogin(login string) bool {
	if strings.TrimSpace(login) == "" {
		return false
	}
	if lb := LoginBinding(login); lb != "" && slot.Binding == lb {
		return true
	}
	return slot.Permit.MatchesIdentity(login)
}

func (slot UploadSlot) LocalPermit(login string, now time.Time) bool {
	return slot.MatchesLogin(login) && slot.Permit.binding() == slot.PermitHash() && slot.Permit.Matches(login, now)
}

func (slot UploadSlot) isUnidentifiedLegacy() bool {
	return slot.Permit == (Permit{}) && slot.Binding == slot.PermitHash()
}

type Client struct {
	base, upload, view, binding string
	permit                      Permit
	admin                       string
	webOrigin, webPeer          string
	memberURL, memberCert       string
	cert                        string
	uploadsRaw                  string
}

var ErrDenied = errors.New("family access denied")
var ErrViewOnly = errors.New("family access view-only")
var errUnavailable = errors.New("family service unavailable")

type MemberPolicy struct {
	IntervalSeconds int
	UploadAllowed   bool
}

func encodeSlots(slots []UploadSlot) string {
	if len(slots) == 0 {
		return ""
	}
	cloned := slices.Clone(slots)
	slices.SortFunc(cloned, func(a, b UploadSlot) int {
		if d := cmp.Compare(a.Binding, b.Binding); d != 0 {
			return d
		}
		return cmp.Compare(a.Upload, b.Upload)
	})
	raw, err := json.Marshal(cloned)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (client Client) Slots() []UploadSlot {
	if client.uploadsRaw != "" {
		var slots []UploadSlot
		if json.Unmarshal([]byte(client.uploadsRaw), &slots) == nil {
			return slots
		}
	}
	if client.upload != "" && validHex(client.binding, 64) {
		return []UploadSlot{{
			Binding:       client.binding,
			PermitBinding: client.binding,
			Upload:        client.upload,
			Permit:        client.permit,
			Server:        client.base,
			MemberURL:     client.memberURL,
			Cert:          client.cert,
		}}
	}
	return nil
}

func (client Client) BaseServer() string { return client.base }

func (client Client) SlotForLogin(login string) (UploadSlot, bool) {
	if strings.TrimSpace(login) == "" {
		return UploadSlot{}, false
	}
	for _, slot := range client.Slots() {
		if slot.MatchesLogin(login) {
			return slot, true
		}
	}
	return UploadSlot{}, false
}

func (client Client) HasUnidentifiedLegacySlot() bool {
	for _, slot := range client.Slots() {
		if slot.isUnidentifiedLegacy() {
			return true
		}
	}
	return false
}

func Load() (Client, error) {
	home, err := appdir.Home()
	if err != nil {
		return Client{}, err
	}
	data, err := os.ReadFile(filepath.Join(home, ".magpie-family.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Client{}, nil
	}
	var config struct {
		Server     string                `json:"server"`
		Upload     string                `json:"upload"`
		View       string                `json:"view"`
		Binding    string                `json:"binding"`
		Permit     Permit                `json:"permit"`
		Admin      string                `json:"admin"`
		WebOrigin  string                `json:"webOrigin"`
		WebPeer    string                `json:"webPeer"`
		MemberURL  string                `json:"memberURL"`
		MemberCert string                `json:"memberCert"`
		Cert       string                `json:"cert"`
		Uploads    map[string]UploadSlot `json:"uploads"`
	}
	if err != nil || decodeForwardCompat(data, &config) != nil ||
		(config.View != "" && !validHex(config.View, 64)) ||
		(config.Upload != "" && !validHex(config.Upload, 64)) ||
		(config.View != "" && config.View == config.Upload) ||
		(config.View == "" && config.Upload == "" && len(config.Uploads) == 0) {
		return Client{}, errors.New("invalid family settings")
	}
	var base string
	if config.Server != "" || config.View != "" || config.Admin != "" || len(config.Uploads) == 0 {
		base, err = serverBase(config.Server)
		if err != nil {
			return Client{}, err
		}
	}
	if config.Admin != "" && (!validHex(config.Admin, 64) || config.View != viewerKey(config.Admin)) {
		return Client{}, ErrDenied
	}
	if config.MemberURL != "" || config.MemberCert != "" {
		address, err := serverBase(config.MemberURL)
		if err != nil || !strings.HasPrefix(address, "https://") || config.Admin == "" {
			return Client{}, ErrDenied
		}
		config.MemberURL = address
		if config.MemberCert != "" {
			if _, err := trustedMemberCert(address, config.MemberCert); err != nil {
				return Client{}, err
			}
		}
	}
	if config.Cert != "" {
		if _, err := trustedMemberCert(base, config.Cert); err != nil {
			return Client{}, err
		}
	}
	var slots []UploadSlot
	if config.Uploads != nil {
		keys := make([]string, 0, len(config.Uploads))
		for k := range config.Uploads {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		seenUploads := make(map[string]bool, len(keys))
		for _, k := range keys {
			slot := config.Uploads[k]
			if !validHex(k, 64) {
				return Client{}, errors.New("invalid family settings")
			}
			if slot.Binding == "" {
				slot.Binding = k
			}
			if slot.Binding != k || !validHex(slot.Upload, 64) || !validHex(slot.PermitHash(), 64) {
				return Client{}, errors.New("invalid family settings")
			}
			if slot.Upload == config.View || (config.Admin != "" && slot.Upload == config.Admin) || seenUploads[slot.Upload] {
				return Client{}, errors.New("invalid family settings")
			}
			seenUploads[slot.Upload] = true
			if slot.Server != "" {
				sBase, err := serverBase(slot.Server)
				if err != nil {
					return Client{}, err
				}
				slot.Server = sBase
			} else if base == "" {
				return Client{}, errors.New("invalid family server")
			}
			effBase, _ := slot.EffectiveServer(base, config.Cert)
			if slot.Cert != "" {
				if _, err := trustedMemberCert(effBase, slot.Cert); err != nil {
					return Client{}, err
				}
			}
			if slot.MemberURL != "" {
				mBase, err := serverBase(slot.MemberURL)
				if err != nil || !strings.HasPrefix(mBase, "https://") {
					return Client{}, ErrDenied
				}
				slot.MemberURL = mBase
			}
			slots = append(slots, slot)
		}
	} else if config.Upload != "" && validHex(config.Binding, 64) {
		slots = []UploadSlot{{
			Binding:       config.Binding,
			PermitBinding: config.Binding,
			Upload:        config.Upload,
			Permit:        config.Permit,
			Server:        base,
			MemberURL:     config.MemberURL,
			Cert:          config.Cert,
		}}
	}
	if len(slots) == 0 {
		config.Upload, config.Binding, config.Permit = "", "", Permit{}
	} else if config.Upload == "" {
		config.Upload = slots[0].Upload
		config.Binding = slots[0].PermitHash()
		config.Permit = slots[0].Permit
	}
	return Client{
		base: base, upload: config.Upload, view: config.View, binding: config.Binding, permit: config.Permit,
		admin: config.Admin, webOrigin: config.WebOrigin, webPeer: config.WebPeer,
		memberURL: config.MemberURL, memberCert: config.MemberCert, cert: config.Cert,
		uploadsRaw: encodeSlots(slots),
	}, nil
}

func (client Client) LocalPermit(login string, now time.Time) bool {
	slot, ok := client.SlotForLogin(login)
	if !ok {
		return false
	}
	return slot.LocalPermit(login, now)
}

func StopUploads() error {
	home, err := appdir.Home()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".magpie-family.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return errUnavailable
	}
	defer unlock()
	client, err := Load()
	if err != nil || !client.CanUpload() {
		return err
	}
	if client.CanView() || client.CanAdmin() {
		client.upload, client.binding, client.permit, client.uploadsRaw = "", "", Permit{}, ""
		return client.save(path)
	}
	return os.Remove(path)
}

// StopUpload removes one upload binding slot (matched by slot binding, permit
// binding, or login email) while leaving all other slots and admin/view access
// intact.
func StopUpload(bindingOrLogin string) error {
	target := strings.TrimSpace(bindingOrLogin)
	if target == "" {
		return ErrDenied
	}
	home, err := appdir.Home()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".magpie-family.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return errUnavailable
	}
	defer unlock()
	client, err := Load()
	if err != nil {
		return err
	}
	slots := client.Slots()
	if len(slots) == 0 {
		return ErrDenied
	}
	kept := make([]UploadSlot, 0, len(slots))
	removed := false
	for _, slot := range slots {
		if slot.Binding == target || slot.PermitHash() == target || slot.MatchesLogin(target) {
			removed = true
			continue
		}
		kept = append(kept, slot)
	}
	if !removed {
		return ErrDenied
	}
	if len(kept) == 0 {
		if client.CanView() || client.CanAdmin() {
			client.upload, client.binding, client.permit, client.uploadsRaw = "", "", Permit{}, ""
			return client.save(path)
		}
		return os.Remove(path)
	}
	client.uploadsRaw = encodeSlots(kept)
	stillMirrored := false
	for _, slot := range kept {
		if slot.Upload == client.upload {
			stillMirrored = true
			break
		}
	}
	if !stillMirrored {
		client.upload = kept[0].Upload
		client.binding = kept[0].PermitHash()
		client.permit = kept[0].Permit
		if !client.CanView() && !client.CanAdmin() && kept[0].Server != "" {
			client.base, client.cert = kept[0].Server, kept[0].Cert
		}
	}
	return client.save(path)
}

func snapshotUniqueCode(snap Snapshot) string {
	var code string
	for _, w := range snap.Windows {
		if len(w.Codes) != 1 || w.Codes[0] == "" {
			return ""
		}
		if code == "" {
			code = w.Codes[0]
		} else if code != w.Codes[0] {
			return ""
		}
	}
	return code
}

func (client Client) matchSlotForSnapshot(snap Snapshot) (UploadSlot, bool) {
	slots := client.Slots()
	if len(slots) == 0 {
		return UploadSlot{}, false
	}
	code := snapshotUniqueCode(snap)
	if snap.Binding != "" || snap.PermitBinding != "" {
		for _, slot := range slots {
			if (snap.Binding != "" && slot.Binding == snap.Binding) ||
				(snap.PermitBinding != "" && slot.PermitHash() == snap.PermitBinding) {
				if code != "" && slot.Permit.Code != "" && slot.Permit.Code != code {
					return UploadSlot{}, false
				}
				return slot, true
			}
		}
		return UploadSlot{}, false
	}
	if code != "" {
		var matched UploadSlot
		hits := 0
		for _, slot := range slots {
			if slot.Permit.Code == code {
				matched = slot
				hits++
			}
		}
		if hits == 1 {
			return matched, true
		}
		if hits > 1 {
			return UploadSlot{}, false
		}
	}
	if len(slots) == 1 {
		return slots[0], true
	}
	return UploadSlot{}, false
}

func familyConfigPath() (string, error) {
	home, err := appdir.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".magpie-family.json"), nil
}

func withLockedConfig(fn func(path string) error) error {
	path, err := familyConfigPath()
	if err != nil {
		return err
	}
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return errUnavailable
	}
	defer unlock()
	return fn(path)
}

func loadLockedConfig() (Client, error) {
	var current Client
	if err := withLockedConfig(func(_ string) error {
		var err error
		current, err = Load()
		return err
	}); err != nil {
		return Client{}, err
	}
	return current, nil
}

func updateLockedConfig(update func(latest *Client) error) (Client, error) {
	var updated Client
	err := withLockedConfig(func(path string) error {
		latest, err := Load()
		if err != nil {
			return err
		}
		if err := update(&latest); err != nil {
			return err
		}
		if err := latest.save(path); err != nil {
			return errUnavailable
		}
		updated = latest
		return nil
	})
	return updated, err
}

func (client Client) UploadIfEnrolled(ctx context.Context, snap Snapshot) error {
	expected, ok := client.matchSlotForSnapshot(snap)
	if !ok {
		return ErrDenied
	}
	var (
		current     Client
		currentSlot UploadSlot
	)
	if err := withLockedConfig(func(_ string) error {
		var err error
		current, err = Load()
		if err != nil || !current.CanUpload() {
			return ErrDenied
		}
		var matched bool
		currentSlot, matched = current.matchSlotForSnapshot(snap)
		if !matched {
			return ErrDenied
		}
		expBase, expCert := expected.EffectiveServer(client.base, client.cert)
		curBase, curCert := currentSlot.EffectiveServer(current.base, current.cert)
		if currentSlot.Upload != expected.Upload || currentSlot.PermitHash() != expected.PermitHash() || curBase != expBase || curCert != expCert {
			return ErrDenied
		}
		return nil
	}); err != nil {
		return err
	}
	return current.uploadSlot(ctx, currentSlot, snap)
}

func serverBase(address string) (string, error) {
	base, err := url.Parse(address)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		base.ForceQuery || base.Path != "" && base.Path != "/" ||
		base.Scheme != "https" && !(base.Scheme == "http" && net.ParseIP(base.Hostname()).IsLoopback()) {
		return "", errors.New("invalid family server")
	}
	return strings.TrimSuffix(base.String(), "/"), nil
}

func (client Client) CanView() bool   { return client.view != "" }
func (client Client) CanUpload() bool { return len(client.Slots()) > 0 }
func (client Client) CanAdmin() bool  { return client.admin != "" }

func (client Client) WebAccess() (string, string) {
	return client.webOrigin, client.webPeer
}

func (client Client) exchange(ctx context.Context, path, token string, result any) error {
	return client.exchangeAt(ctx, client.base, client.cert, path, token, result)
}

func (client Client) exchangeAt(ctx context.Context, base, cert, path, token string, result any) error {
	response, err := client.requestAt(ctx, base, cert, http.MethodPost, path, token, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, (4<<10)+1))
	if err != nil || len(body) > 4<<10 || response.StatusCode != http.StatusOK || decodeForwardCompat(body, result) != nil {
		return errUnavailable
	}
	return nil
}

func (client Client) Check(ctx context.Context, login string, now time.Time) (Permit, error) {
	if strings.TrimSpace(login) == "" {
		return Permit{}, ErrDenied
	}
	if slot, ok := client.SlotForLogin(login); ok {
		return client.checkSlot(ctx, slot, login, now)
	}
	// Legacy configs written without a cached permit have no local identity tag
	// until the first /v1/check succeeds. Probe only such unidentified slots.
	for _, slot := range client.Slots() {
		if !slot.isUnidentifiedLegacy() {
			continue
		}
		permit, err := client.checkSlot(ctx, slot, login, now)
		if err == nil {
			return permit, nil
		}
		if !errors.Is(err, ErrDenied) {
			return Permit{}, err
		}
	}
	return Permit{}, ErrDenied
}

func (client Client) checkSlot(ctx context.Context, slot UploadSlot, login string, now time.Time) (Permit, error) {
	base, cert := slot.EffectiveServer(client.base, client.cert)
	var permit Permit
	if err := client.exchangeAt(ctx, base, cert, "/v1/check", slot.Upload, &permit); err != nil {
		if errors.Is(err, ErrDenied) && slot.Permit != (Permit{}) {
			client.cacheSlotPermit(slot.Binding, slot.Upload, Permit{}, "")
		}
		return Permit{}, err
	}
	if permit.binding() != slot.PermitHash() || !permit.Matches(login, now) {
		return Permit{}, ErrDenied
	}
	wantBinding := LoginBinding(login)
	if slot.Permit != permit || (wantBinding != "" && slot.Binding != wantBinding) {
		client.cacheSlotPermit(slot.Binding, slot.Upload, permit, wantBinding)
	}
	return permit, nil
}

// Policy reports this installation's sync schedule to the family service
// and reads the administrator's current interval and upload policy. The
// built-in Magpie Plus client uses its own kind so it never receives a
// member plugin update or overwrites the plugin's version.
func (client Client) Policy(ctx context.Context, kind, version, state string) (MemberPolicy, error) {
	slots := client.Slots()
	if len(slots) == 0 {
		return MemberPolicy{}, ErrDenied
	}
	slot := slots[0]
	if len(slots) > 1 {
		found := false
		for _, s := range slots {
			if s.Upload == client.upload {
				slot = s
				found = true
				break
			}
		}
		if !found {
			return MemberPolicy{}, ErrDenied
		}
	}
	return client.policySlot(ctx, slot, kind, version, state)
}

// PolicyFor reports sync policy telemetry strictly using the slot bound to login.
func (client Client) PolicyFor(ctx context.Context, login, kind, version, state string) (MemberPolicy, error) {
	slot, ok := client.SlotForLogin(login)
	if !ok {
		return MemberPolicy{}, ErrDenied
	}
	return client.policySlot(ctx, slot, kind, version, state)
}

func (client Client) policySlot(ctx context.Context, slot UploadSlot, kind, version, state string) (MemberPolicy, error) {
	data, err := json.Marshal(clientHello{Client: kind, Version: version, State: state})
	if err != nil {
		return MemberPolicy{}, err
	}
	base, cert := slot.EffectiveServer(client.base, client.cert)
	res, err := client.requestAt(ctx, base, cert, http.MethodPost, "/v1/policy", slot.Upload, data)
	if err != nil {
		return MemberPolicy{}, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, (4<<10)+1))
	if err != nil || len(body) > 4<<10 || res.StatusCode != http.StatusOK {
		return MemberPolicy{}, errUnavailable
	}
	var policy clientPolicy
	if decodeForwardCompat(body, &policy) != nil || policy.IntervalSeconds < minSyncSeconds || policy.IntervalSeconds > maxSyncSeconds {
		return MemberPolicy{}, errUnavailable
	}
	return MemberPolicy{IntervalSeconds: policy.IntervalSeconds, UploadAllowed: policy.UploadAllowed}, nil
}

func (client Client) cacheSlotPermit(oldBinding, upload string, permit Permit, newBinding string) {
	home, err := appdir.Home()
	if err != nil {
		return
	}
	path := filepath.Join(home, ".magpie-family.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return
	}
	defer unlock()
	current, err := Load()
	if err != nil {
		return
	}
	slots := current.Slots()
	idx := -1
	for i, s := range slots {
		if s.Binding == oldBinding && s.Upload == upload {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	slot := slots[idx]
	if slot.PermitBinding == "" {
		slot.PermitBinding = slot.PermitHash()
	}
	slot.Permit = permit
	if newBinding != "" && validHex(newBinding, 64) && slot.Binding != newBinding {
		conflict := false
		for i, s := range slots {
			if i != idx && s.Binding == newBinding {
				conflict = true
				break
			}
		}
		if !conflict {
			slot.Binding = newBinding
		}
	}
	slots[idx] = slot
	current.uploadsRaw = encodeSlots(slots)
	if current.upload == upload {
		current.binding = slot.PermitHash()
		current.permit = permit
	}
	_ = current.save(path)
}

func (client Client) save(path string) error {
	slots := client.Slots()
	payload := map[string]any{
		"server":     client.base,
		"upload":     client.upload,
		"binding":    client.binding,
		"view":       client.view,
		"permit":     client.permit,
		"admin":      client.admin,
		"webOrigin":  client.webOrigin,
		"webPeer":    client.webPeer,
		"memberURL":  client.memberURL,
		"memberCert": client.memberCert,
		"cert":       client.cert,
	}
	if len(slots) > 0 {
		uploads := make(map[string]UploadSlot, len(slots))
		for _, slot := range slots {
			uploads[slot.Binding] = slot
		}
		payload["uploads"] = uploads
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return steady.WriteFile(path, data, 0600)
}

func Join(ctx context.Context, address, invite, login string) error {
	base, err := serverBase(address)
	invite, cert, pinned := strings.Cut(invite, ".")
	if pinned {
		if _, err := trustedMemberCert(base, cert); err != nil {
			return ErrDenied
		}
	}
	if err != nil || !validHex(invite, 80) {
		return ErrDenied
	}
	secret := invite[:64]
	tag := identityTag(digest(secret), login)
	if tag == "" || tag[:16] != invite[64:] {
		return ErrDenied
	}
	accountBinding := LoginBinding(login)
	if !validHex(accountBinding, 64) {
		return ErrDenied
	}
	if _, err := familyConfigPath(); err != nil {
		return errUnavailable
	}
	client, err := loadLockedConfig()
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return errUnavailable
		}
		return ErrDenied
	}
	slotBase, slotCert, slotMemberURL := base, cert, ""
	if client.CanAdmin() && base == client.memberURL && cert == client.memberCert {
		slotBase, slotCert, slotMemberURL = client.base, client.cert, client.memberURL
	}
	var result redemption
	if err := client.exchangeAt(ctx, slotBase, slotCert, "/v1/redeem", identityTag(secret, login), &result); err != nil {
		return err
	}
	if !validHex(result.Upload, 64) ||
		result.Permit.Salt != digest(secret) || result.Permit.Code != invite[64:] ||
		result.Permit.From <= 0 || result.Permit.Until <= result.Permit.From ||
		result.Permit.Until-result.Permit.From > (30*24*time.Hour).Milliseconds() ||
		(result.Permit.HistoryFrom != 0 && (result.Permit.HistoryFrom < result.Permit.From-weekMS || result.Permit.HistoryFrom >= result.Permit.From)) {
		return ErrDenied
	}
	permitHash := result.Permit.binding()
	newSlot := UploadSlot{
		Binding:       accountBinding,
		PermitBinding: permitHash,
		Upload:        result.Upload,
		Permit:        result.Permit,
		Server:        slotBase,
		MemberURL:     slotMemberURL,
		Cert:          slotCert,
	}
	_, err = updateLockedConfig(func(latest *Client) error {
		if result.Upload == latest.view || (latest.admin != "" && result.Upload == latest.admin) {
			return ErrDenied
		}
		existing := latest.Slots()
		next := make([]UploadSlot, 0, len(existing)+1)
		for _, slot := range existing {
			if slot.MatchesLogin(login) || slot.Binding == accountBinding {
				continue
			}
			if slot.Upload == newSlot.Upload {
				return ErrDenied
			}
			next = append(next, slot)
		}
		next = append(next, newSlot)
		if latest.base == "" {
			latest.base, latest.cert = slotBase, slotCert
		}
		latest.upload = newSlot.Upload
		latest.binding = permitHash
		latest.permit = result.Permit
		latest.uploadsRaw = encodeSlots(next)
		return nil
	})
	if err != nil {
		if errors.Is(err, errUnavailable) {
			return errUnavailable
		}
		return ErrDenied
	}
	return nil
}

var transport = &http.Client{
	Timeout: 20 * time.Second,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func isTransientStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func (client Client) getWithRetry(ctx context.Context, path, token string) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		res, err := client.request(ctx, http.MethodGet, path, token, nil)
		if err == nil {
			if attempt == 0 && isTransientStatus(res.StatusCode) {
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
				res.Body.Close()
				lastErr = errUnavailable
			} else {
				return res, nil
			}
		} else {
			if errors.Is(err, ErrDenied) || ctx.Err() != nil {
				return nil, err
			}
			lastErr = err
		}
		if attempt == 0 {
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, errUnavailable
			case <-timer.C:
			}
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errUnavailable
}

func trustedMemberCert(address, encoded string) (*x509.Certificate, error) {
	base, err := url.Parse(address)
	if err != nil || base.Scheme != "https" || len(encoded) > 1400 {
		return nil, ErrDenied
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, ErrDenied
	}
	cert, err := x509.ParseCertificate(raw)
	if err != nil || cert.IsCA || cert.VerifyHostname(base.Hostname()) != nil {
		return nil, ErrDenied
	}
	return cert, nil
}

func (client Client) request(ctx context.Context, method, path, token string, body []byte) (*http.Response, error) {
	return client.requestAt(ctx, client.base, client.cert, method, path, token, body)
}

func (client Client) requestAt(ctx context.Context, base, pinnedCert, method, path, token string, body []byte) (*http.Response, error) {
	if token == "" || base == "" {
		return nil, ErrDenied
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if path == "/v1/admin" {
		req.Header.Set("Accept", adminMediaType)
	} else if path == "/v1/admin/reports" {
		req.Header.Set("Accept", auditMediaType)
	} else if path == "/v1/redeem" {
		req.Header.Set("X-Magpie-Family-History", "allow")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	sender := transport
	if pinnedCert != "" {
		cert, err := trustedMemberCert(base, pinnedCert)
		if err != nil {
			return nil, err
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		dedicated := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
		defer dedicated.CloseIdleConnections()
		sender = &http.Client{Transport: dedicated, Timeout: transport.Timeout, CheckRedirect: transport.CheckRedirect}
	}
	res, err := sender.Do(req)
	if err != nil {
		return nil, errUnavailable
	}
	if res.StatusCode == http.StatusForbidden && strings.EqualFold(strings.TrimSpace(res.Header.Get("X-Magpie-Family-Mode")), "view-only") {
		res.Body.Close()
		return nil, ErrViewOnly
	}
	if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized {
		res.Body.Close()
		return nil, ErrDenied
	}
	return res, nil
}

func (client Client) Upload(ctx context.Context, snap Snapshot) error {
	slot, ok := client.matchSlotForSnapshot(snap)
	if !ok {
		if client.uploadsRaw == "" && client.upload != "" && snap.Binding == "" && snap.PermitBinding == "" {
			slot = UploadSlot{Upload: client.upload, Server: client.base, Cert: client.cert}
		} else {
			return ErrDenied
		}
	}
	return client.uploadSlot(ctx, slot, snap)
}

func (client Client) uploadSlot(ctx context.Context, slot UploadSlot, snap Snapshot) error {
	if !snap.valid() {
		return errors.New("invalid family snapshot")
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	base, cert := slot.EffectiveServer(client.base, client.cert)
	res, err := client.requestAt(ctx, base, cert, http.MethodPost, "/v1/usage", slot.Upload, data)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return errUnavailable
	}
	return nil
}

func (client Client) Report(ctx context.Context) (Report, error) {
	res, err := client.getWithRetry(ctx, "/v1/report", client.view)
	if err != nil {
		return Report{}, err
	}
	defer res.Body.Close()
	var report Report
	data, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+1))
	if res.StatusCode != http.StatusOK || err != nil || len(data) > 16<<20 || decodeForwardCompat(data, &report) != nil || report.Basis != Basis || len(report.Pools) > 32 {
		return Report{}, errUnavailable
	}
	if report.Setup != "" {
		if report.Pools == nil || len(report.Pools) != 0 || !(report.Setup == "group" && report.Group == "" || report.Setup == "members" && validName(report.Group)) {
			return Report{}, errUnavailable
		}
		return report, nil
	}
	if !validName(report.Group) {
		return Report{}, errUnavailable
	}
	for _, pool := range report.Pools {
		if !validPool(pool.Name) || len(pool.Members) > 64 || len(pool.History) > historyLimit {
			return Report{}, errUnavailable
		}
		for _, member := range pool.Members {
			if !validName(member.Name) || !validCodes(member.Codes) || !member.Amount.valid() {
				return Report{}, errUnavailable
			}
		}
	}
	return report, nil
}

func (client Client) Reports(ctx context.Context) (AdminReports, error) {
	var result AdminReports
	res, err := client.getWithRetry(ctx, "/v1/admin/reports", client.admin)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+1))
	if res.StatusCode != http.StatusOK || err != nil || len(data) > 16<<20 ||
		decodeForwardCompat(data, &result) != nil || result.Reports == nil || len(result.Reports) > 64 {
		return AdminReports{}, errUnavailable
	}
	return result, nil
}

// AgentProxy forwards an authenticated administrator request to the managed
// family-usage server's /v1/agent/* structured API. It validates subPath to
// prevent traversal and never echoes local credentials.
func (client Client) AgentProxy(ctx context.Context, method, subPath, rawQuery string, body []byte, extraHeaders http.Header) (int, []byte, http.Header, error) {
	if !client.CanAdmin() || client.base == "" {
		return 0, nil, nil, ErrDenied
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete:
	default:
		return 0, nil, nil, ErrDenied
	}
	if !strings.HasPrefix(subPath, "/") || strings.ContainsAny(subPath, "\\?#\r\n") || strings.Contains(subPath, "..") {
		return 0, nil, nil, ErrDenied
	}
	target := client.base + "/v1/agent" + subPath
	if rawQuery != "" {
		if strings.ContainsAny(rawQuery, "\r\n#") {
			return 0, nil, nil, ErrDenied
		}
		target += "?" + rawQuery
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, nil, errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+client.admin)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, key := range []string{"Idempotency-Key", "X-Expected-Revision", "If-Match"} {
		if val := strings.TrimSpace(extraHeaders.Get(key)); val != "" {
			req.Header.Set(key, val)
		}
	}
	sender := transport
	if client.cert != "" {
		cert, err := trustedMemberCert(client.base, client.cert)
		if err != nil {
			return 0, nil, nil, err
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		dedicated := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
		defer dedicated.CloseIdleConnections()
		sender = &http.Client{Transport: dedicated, Timeout: transport.Timeout, CheckRedirect: transport.CheckRedirect}
	}
	res, err := sender.Do(req)
	if err != nil {
		return 0, nil, nil, errUnavailable
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+1))
	if err != nil || len(data) > 16<<20 {
		return 0, nil, nil, errUnavailable
	}
	headers := http.Header{}
	if ct := res.Header.Get("Content-Type"); ct != "" {
		headers.Set("Content-Type", ct)
	}
	if rep := res.Header.Get("X-Idempotency-Replayed"); rep != "" {
		headers.Set("X-Idempotency-Replayed", rep)
	}
	return res.StatusCode, data, headers, nil
}

func NewSnapshot(now time.Time) Snapshot {
	return Snapshot{Basis: Basis, At: now.UnixMilli(), Windows: []Window{}}
}
