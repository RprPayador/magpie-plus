package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/filelock"
)

var (
	cliProxyDir         = "/var/lib/cliproxyapi"
	cliProxyDisabledDir = "/var/lib/cliproxyapi-disabled"
)

type proxyAuth struct {
	path, user string
	disabled   bool
}

func antigravityProxyAuths(dir string) ([]proxyAuth, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []proxyAuth
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), "antigravity-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		var auth struct {
			Email    string
			Disabled bool
			Type     string
		}
		if readJSON(path, &auth) && auth.Email != "" && (auth.Type == "" || auth.Type == "antigravity") {
			out = append(out, proxyAuth{path, strings.TrimSpace(auth.Email), auth.Disabled})
		}
	}
	return out, nil
}

// ToggleAntigravityProxyAccount parks or restores a CLIProxyAPI auth file.
// An account must already exist, and an existing destination is preserved.
func ToggleAntigravityProxyAccount(user string, enabled bool) (bool, error) {
	user = strings.TrimSpace(user)
	if !strings.Contains(user, "@") || strings.ContainsAny(user, "/\\\r\n\x00") {
		return false, errors.New("invalid Antigravity account email")
	}
	if fi, err := os.Stat(cliProxyDir); err != nil || !fi.IsDir() {
		return false, errors.New("CLIProxyAPI account directory is unavailable")
	}
	unlock, held := filelock.Lock(filepath.Join(cliProxyDir, ".magpie-toggle.lock"), time.Second)
	defer unlock()
	if !held {
		return false, errors.New("cannot lock CLIProxyAPI account directory")
	}
	var active, parked *proxyAuth
	for _, dir := range []string{cliProxyDir, cliProxyDisabledDir} {
		auths, err := antigravityProxyAuths(dir)
		if err != nil {
			return false, err
		}
		for _, a := range auths {
			if !strings.EqualFold(a.user, user) {
				continue
			}
			if active != nil || parked != nil {
				return false, fmt.Errorf("multiple CLIProxyAPI auth files for %s", user)
			}
			if dir == cliProxyDir {
				active = &a
			} else {
				parked = &a
			}
		}
	}
	if active == nil && parked == nil {
		return false, fmt.Errorf("CLIProxyAPI auth file not found for %s", user)
	}
	switch {
	case enabled && active != nil:
		if err := enableProxyFile(*active); err != nil {
			return false, err
		}
	case enabled:
		dest := filepath.Join(cliProxyDir, filepath.Base(parked.path))
		if err := freeProxyPath(dest); err != nil {
			return false, err
		}
		if err := enableProxyFile(*parked); err != nil {
			return false, err
		}
		if err := os.Rename(parked.path, dest); err != nil {
			return false, err
		}
	case active != nil:
		if err := os.MkdirAll(cliProxyDisabledDir, 0o700); err != nil {
			return false, err
		}
		dest := filepath.Join(cliProxyDisabledDir, filepath.Base(active.path))
		if err := freeProxyPath(dest); err != nil {
			return false, err
		}
		if err := os.Rename(active.path, dest); err != nil {
			return false, err
		}
	}
	toldUsage()
	return enabled, nil
}

func freeProxyPath(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func enableProxyFile(auth proxyAuth) error {
	if !auth.disabled {
		return nil
	}
	b, err := os.ReadFile(auth.path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	fields["disabled"] = json.RawMessage("false")
	b, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	return edit.WriteAtomic(auth.path, b)
}

// peerProxyCards adds local control metadata to the accounts served through
// CLIProxyAPI. Existing allowance readings take precedence over a bare card.
func peerProxyCards(cards []SubscriptionQuota) []SubscriptionQuota {
	p, err := Find("antigravity-proxy")
	if err != nil || p.Off {
		return cards
	}
	auths, err := antigravityProxyAuths(cliProxyDir)
	if err != nil || len(auths) == 0 {
		return cards
	}
	var proxy []SubscriptionQuota
	for _, a := range auths {
		if a.disabled {
			continue
		}
		on := true
		proxy = append(proxy, SubscriptionQuota{Provider: "antigravity", Name: "Antigravity", Icon: "antigravity-color", User: a.user, Kind: "subscription", ProxyEnabled: &on, Windows: []QuotaWindow{}})
	}
	return oneCardPerAccount(append(append([]SubscriptionQuota(nil), cards...), proxy...))
}
