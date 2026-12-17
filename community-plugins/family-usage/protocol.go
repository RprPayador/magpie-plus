package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const week = int64(7 * 24 * time.Hour / time.Millisecond)

var (
	denied          = errors.New("denied")
	offline         = errors.New("offline")
	identityMissing = errors.New("identity")
	invalidInvite   = errors.New("invite")
	invalidStorage  = errors.New("storage")
	noQuota         = errors.New("quota")
	noEvidence      = errors.New("evidence")
	refreshFailed   = errors.New("refresh")
	hostName        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]*[a-zA-Z0-9]$`)
)

type permit struct {
	Salt       string `json:"salt"`
	Code       string `json:"code"`
	From       int64  `json:"from"`
	Until      int64  `json:"until"`
	FullLedger bool   `json:"fullLedger"`
}

type redemption struct {
	Permit permit `json:"permit"`
	Upload string `json:"upload"`
}

type scope struct {
	CLI     bool `json:"cli"`
	Desktop bool `json:"desktop"`
	Gateway bool `json:"gateway"`
}

type membership struct {
	redemption
	Server string
	Cert   string
	Scope  scope
}

type amount struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	Cache      float64 `json:"cache"`
	Unpriced   int     `json:"unpriced"`
	Incomplete bool    `json:"incomplete"`
	Overlap    bool    `json:"overlap,omitempty"`
}

func (bill amount) total() float64 { return bill.Input + bill.Output + bill.Cache }

type closed struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	amount
}

type window struct {
	Pool      string   `json:"pool"`
	Codes     []string `json:"codes"`
	Read      int64    `json:"read"`
	Reset     int64    `json:"reset"`
	Used      float64  `json:"used"`
	Recovered bool     `json:"recovered,omitempty"`
	Last      int64    `json:"last"`
	AtRead    float64  `json:"atRead"`
	Previous  []closed `json:"previous,omitempty"`
	amount
}

type snapshot struct {
	Basis   string   `json:"basis"`
	At      int64    `json:"at"`
	Windows []window `json:"windows"`
}

func digest(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func isHex(value string, size int) bool {
	_, err := hex.DecodeString(value)
	return len(value) == size && err == nil
}

func normalize(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func proof(key, email string) string {
	email = normalize(email)
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || strings.ContainsAny(email, " \r\n") {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("family-agy\x00" + email))
	return hex.EncodeToString(mac.Sum(nil))
}

func (grant permit) matches(email string, now int64) bool {
	tag := proof(grant.Salt, email)
	return len(tag) == 64 && isHex(grant.Salt, 64) && hmac.Equal([]byte(grant.Code), []byte(tag[:16])) &&
		grant.From > 0 && grant.From <= now && now < grant.Until && grant.Until-grant.From <= 30*week/7
}

func strict(data []byte, target any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && decoder.Decode(new(any)) == io.EOF
}

func (member membership) transport() (*http.Transport, error) {
	base, err := url.Parse(member.Server)
	if err != nil || !hostName.MatchString(base.Hostname()) || base.User != nil ||
		base.Scheme+"://"+base.Host != member.Server || strings.HasSuffix(base.Host, ":") ||
		(base.Scheme != "https" && !(base.Scheme == "http" && base.Hostname() == "127.0.0.1" && base.Port() != "")) {
		return nil, invalidInvite
	}
	if base.Port() != "" {
		if port, err := strconv.Atoi(base.Port()); err != nil || port < 1 || port > 65535 {
			return nil, invalidInvite
		}
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if member.Cert != "" {
		raw, err := base64.RawURLEncoding.DecodeString(member.Cert)
		if err != nil || len(member.Cert) > 1400 || base.Scheme != "https" {
			return nil, invalidInvite
		}
		leaf, err := x509.ParseCertificate(raw)
		if err != nil || leaf.IsCA || leaf.VerifyHostname(base.Hostname()) != nil ||
			time.Now().Before(leaf.NotBefore) || time.Now().After(leaf.NotAfter) {
			return nil, invalidInvite
		}
		config.RootCAs = x509.NewCertPool()
		config.RootCAs.AddCert(leaf)
		config.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || !leaf.Equal(state.PeerCertificates[0]) {
				return invalidInvite
			}
			return nil
		}
	}
	return &http.Transport{TLSClientConfig: config, DisableKeepAlives: true}, nil
}

func (member membership) post(ctx context.Context, path, token string, report *snapshot, result any) error {
	transport, err := member.transport()
	if err != nil || !isHex(token, 64) {
		return invalidInvite
	}
	client := http.Client{Transport: transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var data []byte
	if report != nil {
		data, err = json.Marshal(report)
		if err != nil || len(data) > 256<<10 {
			return noEvidence
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, member.Server+path, bytes.NewReader(data))
	if err != nil {
		return invalidInvite
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if report != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return offline
	}
	defer response.Body.Close()
	if response.StatusCode == 401 || response.StatusCode == 403 {
		return denied
	}
	if result == nil && response.StatusCode == 204 {
		return nil
	}
	if result != nil && response.StatusCode == 200 {
		body, err := io.ReadAll(io.LimitReader(response.Body, 4097))
		if err == nil && len(body) <= 4096 && strict(body, result) {
			return nil
		}
	}
	return offline
}

func parseInvite(text string, selected scope) (membership, string, error) {
	address, payload, found := strings.Cut(strings.TrimSpace(text), "#")
	invite, cert, pinned := strings.Cut(payload, ".")
	member := membership{Server: strings.TrimSuffix(address, "/"), Cert: cert, Scope: selected}
	if !found || pinned && cert == "" || !isHex(invite, 80) || selected == (scope{}) {
		return membership{}, "", invalidInvite
	}
	if _, err := member.transport(); err != nil {
		return membership{}, "", err
	}
	return member, invite, nil
}

func (member *membership) redeem(ctx context.Context, invite, login string) error {
	secret, code := invite[:64], invite[64:]
	tag := proof(digest(secret), login)
	if len(tag) != 64 || !hmac.Equal([]byte(code), []byte(tag[:16])) {
		return identityMissing
	}
	var result redemption
	if err := member.post(ctx, "/v1/redeem", proof(secret, login), nil, &result); err != nil {
		return err
	}
	if !isHex(result.Upload, 64) || result.Permit.Salt != digest(secret) || result.Permit.Code != code || !result.Permit.matches(login, time.Now().UnixMilli()) {
		return denied
	}
	member.redemption = result
	return nil
}

func (member membership) check(ctx context.Context) error {
	var current permit
	if err := member.post(ctx, "/v1/check", member.Upload, nil, &current); err != nil {
		return err
	}
	if current != member.Permit {
		return denied
	}
	return nil
}
