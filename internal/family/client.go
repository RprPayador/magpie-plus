package family

import (
	"bytes"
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
	"strings"
	"time"

	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/steady"
)

type Client struct {
	base, upload, view, binding string
	permit                      Permit
	admin                       string
	webOrigin, webPeer          string
	memberURL, memberCert       string
	cert                        string
}

var ErrDenied = errors.New("family access denied")
var errUnavailable = errors.New("family service unavailable")

type MemberPolicy struct {
	IntervalSeconds int
	UploadAllowed   bool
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
		Server     string `json:"server"`
		Upload     string `json:"upload"`
		View       string `json:"view"`
		Binding    string `json:"binding"`
		Permit     Permit `json:"permit"`
		Admin      string `json:"admin"`
		WebOrigin  string `json:"webOrigin"`
		WebPeer    string `json:"webPeer"`
		MemberURL  string `json:"memberURL"`
		MemberCert string `json:"memberCert"`
		Cert       string `json:"cert"`
	}
	if err != nil || decode(data, &config) != nil || config.View == config.Upload ||
		config.View != "" && !validHex(config.View, 64) || config.Upload != "" && !validHex(config.Upload, 64) {
		return Client{}, errors.New("invalid family settings")
	}
	base, err := serverBase(config.Server)
	if err != nil {
		return Client{}, err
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
	return Client{base: base, upload: config.Upload, view: config.View, binding: config.Binding, permit: config.Permit,
		admin: config.Admin, webOrigin: config.WebOrigin, webPeer: config.WebPeer,
		memberURL: config.MemberURL, memberCert: config.MemberCert, cert: config.Cert}, nil
}

func (client Client) LocalPermit(login string, now time.Time) bool {
	return client.CanUpload() && client.permit.binding() == client.binding && client.permit.Matches(login, now)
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
	if client.CanView() {
		client.upload, client.binding, client.permit = "", "", Permit{}
		return client.save(path)
	}
	return os.Remove(path)
}

func (client Client) UploadIfEnrolled(ctx context.Context, snap Snapshot) error {
	home, err := appdir.Home()
	if err != nil {
		return err
	}
	unlock, held := filelock.Lock(filepath.Join(home, ".magpie-family.json.lock"), filelock.Wait)
	if !held {
		return errUnavailable
	}
	defer unlock()
	current, err := Load()
	if err != nil || current.upload != client.upload || current.binding != client.binding || current.base != client.base || !current.CanUpload() {
		return ErrDenied
	}
	return current.Upload(ctx, snap)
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
func (client Client) CanUpload() bool { return client.upload != "" && validHex(client.binding, 64) }
func (client Client) CanAdmin() bool  { return client.admin != "" }

func (client Client) WebAccess() (string, string) {
	return client.webOrigin, client.webPeer
}

func (client Client) exchange(ctx context.Context, path, token string, result any) error {
	response, err := client.request(ctx, http.MethodPost, path, token, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil || response.StatusCode != http.StatusOK || decode(body, result) != nil {
		return errUnavailable
	}
	return nil
}

func (client Client) Check(ctx context.Context, login string, now time.Time) (Permit, error) {
	var permit Permit
	if err := client.exchange(ctx, "/v1/check", client.upload, &permit); err != nil {
		if err == ErrDenied && client.permit != (Permit{}) {
			client.cachePermit(Permit{})
		}
		return Permit{}, err
	}
	if permit.binding() != client.binding || !permit.Matches(login, now) {
		return Permit{}, ErrDenied
	}
	if client.permit != permit {
		client.cachePermit(permit)
	}
	return permit, nil
}

// Policy reports this installation's sync schedule to the family service
// and reads the administrator's current interval and upload policy. The
// built-in Magpie Plus client uses its own kind so it never receives a
// member plugin update or overwrites the plugin's version.
func (client Client) Policy(ctx context.Context, kind, version, state string) (MemberPolicy, error) {
	data, err := json.Marshal(clientHello{Client: kind, Version: version, State: state})
	if err != nil {
		return MemberPolicy{}, err
	}
	res, err := client.request(ctx, http.MethodPost, "/v1/policy", client.upload, data)
	if err != nil {
		return MemberPolicy{}, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil || res.StatusCode != http.StatusOK {
		return MemberPolicy{}, errUnavailable
	}
	var policy clientPolicy
	if decode(body, &policy) != nil || policy.IntervalSeconds < minSyncSeconds || policy.IntervalSeconds > maxSyncSeconds {
		return MemberPolicy{}, errUnavailable
	}
	return MemberPolicy{IntervalSeconds: policy.IntervalSeconds, UploadAllowed: policy.UploadAllowed}, nil
}

func (client Client) cachePermit(permit Permit) {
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
	if current, err := Load(); err == nil && current == client {
		client.permit = permit
		_ = client.save(path)
	}
}

func (client Client) save(path string) error {
	data, err := json.Marshal(map[string]any{"server": client.base, "upload": client.upload, "binding": client.binding, "view": client.view, "permit": client.permit, "admin": client.admin,
		"webOrigin": client.webOrigin, "webPeer": client.webPeer, "memberURL": client.memberURL, "memberCert": client.memberCert, "cert": client.cert})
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
	home, err := appdir.Home()
	if err != nil {
		return errUnavailable
	}
	path := filepath.Join(home, ".magpie-family.json")
	unlock, held := filelock.Lock(path+".lock", filelock.Wait)
	if !held {
		return errUnavailable
	}
	defer unlock()
	client, err := Load()
	if client.CanAdmin() && base == client.memberURL && cert == client.memberCert {
		base, cert = client.base, client.cert
	}
	if err != nil || client.base != "" && (client.base != base || client.cert != cert) {
		return ErrDenied
	}
	client.base, client.cert = base, cert
	var result redemption
	if err := client.exchange(ctx, "/v1/redeem", identityTag(secret, login), &result); err != nil {
		return err
	}
	if !validHex(result.Upload, 64) || result.Upload == client.view || result.Permit.Salt != digest(secret) ||
		result.Permit.Code != invite[64:] || result.Permit.From <= 0 || result.Permit.Until <= result.Permit.From ||
		result.Permit.Until-result.Permit.From > (30*24*time.Hour).Milliseconds() {
		return ErrDenied
	}
	client.upload, client.binding, client.permit = result.Upload, result.Permit.binding(), result.Permit
	if client.save(path) != nil {
		return errUnavailable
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
	if token == "" {
		return nil, ErrDenied
	}
	req, err := http.NewRequestWithContext(ctx, method, client.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, errUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if path == "/v1/admin" {
		req.Header.Set("Accept", adminMediaType)
	} else if path == "/v1/admin/reports" {
		req.Header.Set("Accept", auditMediaType)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	sender := transport
	if client.cert != "" {
		cert, err := trustedMemberCert(client.base, client.cert)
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
	if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized {
		res.Body.Close()
		return nil, ErrDenied
	}
	return res, nil
}

func (client Client) Upload(ctx context.Context, snap Snapshot) error {
	if !snap.valid() {
		return errors.New("invalid family snapshot")
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	res, err := client.request(ctx, http.MethodPost, "/v1/usage", client.upload, data)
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
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if res.StatusCode != http.StatusOK || err != nil || decode(data, &report) != nil || report.Basis != Basis || len(report.Pools) > 32 {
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
		decode(data, &result) != nil || result.Reports == nil || len(result.Reports) > 64 {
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
