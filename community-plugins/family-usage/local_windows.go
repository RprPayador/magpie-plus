package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type paths struct {
	config, home, roaming, folder, cache, data string
}

func localPath(path string) bool {
	return filepath.IsAbs(path) && len(filepath.VolumeName(path)) == 2
}

func layout(config, folder string) (paths, error) {
	home, err := os.UserHomeDir()
	roaming := os.Getenv("APPDATA")
	if err != nil || !localPath(home) || !localPath(config) || !localPath(folder) || !localPath(roaming) {
		return paths{}, invalidStorage
	}
	cache := filepath.Join(home, ".cache", "magpie")
	if custom := os.Getenv("XDG_CACHE_HOME"); localPath(custom) {
		cache = filepath.Join(custom, "magpie")
	}
	if filepath.Base(config) == "data" {
		cache = filepath.Join(config, "cache")
	}
	return paths{config, home, roaming, folder, cache, filepath.Join(config, "family-member")}, nil
}

func readFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, invalidStorage
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, invalidStorage
	}
	return data, nil
}

func readJSON(path string, limit int64, value any) bool {
	data, err := readFile(path, limit)
	return err == nil && json.Unmarshal(data, value) == nil
}

func writeAtomic(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".member-*")
	if err != nil {
		return invalidStorage
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Sync()
	}
	if temp.Close() != nil || err != nil || os.Rename(temp.Name(), path) != nil {
		return invalidStorage
	}
	return nil
}

func protect(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, invalidStorage
	}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	} else {
		err = windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	}
	if err != nil {
		return nil, invalidStorage
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data)))
	return bytes.Clone(unsafe.Slice(output.Data, output.Size)), nil
}

const localPrefsFile = "preferences.json"

type localPrefs struct {
	AutoUpgrade *bool `json:"autoUpgrade,omitempty"`
}

func boolPtr(v bool) *bool {
	return &v
}

func (dirs paths) loadLocalPrefs() (localPrefs, error) {
	if dirs.data == "" {
		return localPrefs{}, os.ErrNotExist
	}
	raw, err := readFile(filepath.Join(dirs.data, localPrefsFile), 4096)
	if err != nil {
		return localPrefs{}, err
	}
	var prefs localPrefs
	if !strict(raw, &prefs) {
		return localPrefs{}, invalidStorage
	}
	return prefs, nil
}

// localAutoUpgradeEnabled reports whether silent background auto-upgrades are
// allowed by this machine's local user preference (default ON when unset).
func (dirs paths) localAutoUpgradeEnabled() bool {
	prefs, err := dirs.loadLocalPrefs()
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		// Fail-safe: if a local preferences file exists but is unreadable or
		// corrupted, avoid silently replacing the binary until rewritten cleanly.
		return false
	}
	return prefs.AutoUpgrade == nil || *prefs.AutoUpgrade
}

func (dirs paths) setLocalAutoUpgrade(enabled bool) error {
	if dirs.data == "" {
		return invalidStorage
	}
	if err := os.MkdirAll(dirs.data, 0700); err != nil {
		return invalidStorage
	}
	target := filepath.Join(dirs.data, localPrefsFile)
	if info, err := os.Lstat(target); err == nil {
		if !info.Mode().IsRegular() {
			return invalidStorage
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return invalidStorage
	}
	data, err := json.Marshal(localPrefs{AutoUpgrade: boolPtr(enabled)})
	if err != nil {
		return invalidStorage
	}
	return writeAtomic(target, data)
}

func (dirs paths) save(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return invalidStorage
	}
	sealed, err := protect(data, true)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dirs.data, name), sealed)
}

func (dirs paths) load(name string, value any) error {
	sealed, err := readFile(filepath.Join(dirs.data, name), 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		return os.ErrNotExist
	}
	if err != nil {
		return invalidStorage
	}
	plain, err := protect(sealed, false)
	if err != nil || !strict(plain, value) {
		return invalidStorage
	}
	return nil
}

func (dirs paths) enabled() bool {
	var list struct {
		Plugins []struct {
			Spec string
			Off  bool
		}
	}
	if !readJSON(filepath.Join(dirs.config, "plugins.json"), 16<<20, &list) {
		return false
	}
	for _, item := range list.Plugins {
		path := filepath.Clean(strings.TrimPrefix(item.Spec, "file://"))
		if !item.Off && strings.EqualFold(path, dirs.folder) {
			info, err := os.Stat(filepath.Join(path, "host.mjs"))
			return err == nil && info.Mode().IsRegular()
		}
	}
	return false
}

func (dirs paths) allowed() bool {
	for _, name := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "AGY_ADC_AUTH", "GOOGLE_GENAI_USE_VERTEXAI"} {
		if os.Getenv(name) != "" {
			return false
		}
	}
	switch normalize(os.Getenv("MAGPIE_NO_ACCOUNTS")) {
	case "", "false", "0":
	default:
		return false
	}
	var settings struct{ NoAccountDiscovery bool }
	config, err := readFile(filepath.Join(dirs.config, "settings.json"), 8<<20)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && len(bytes.TrimSpace(config)) > 0 && bytes.TrimSpace(config)[0] == '{' && json.Unmarshal(config, &settings) == nil && !settings.NoAccountDiscovery
}

func parseLogin(raw []byte) string {
	var login struct {
		Email   string `json:"id_token_email"`
		ID      string `json:"id_token"`
		Method  string `json:"auth_method"`
		Project string `json:"quota_project"`
		Token   struct {
			Refresh string `json:"refresh_token"`
		} `json:"token"`
	}
	if bytes.HasPrefix(raw, []byte("go-keyring-base64:")) {
		raw, _ = base64.StdEncoding.DecodeString(string(raw[len("go-keyring-base64:"):]))
	} else if bytes.HasPrefix(raw, []byte("go-keyring-encoded:")) {
		raw, _ = hex.DecodeString(string(raw[len("go-keyring-encoded:"):]))
	}
	if json.Unmarshal(raw, &login) != nil || strings.TrimSpace(login.Token.Refresh) == "" || login.Method != "" && login.Method != "consumer" || login.Project != "" {
		return ""
	}
	email := normalize(login.Email)
	if login.ID != "" {
		parts := strings.Split(login.ID, ".")
		if len(parts) != 3 {
			return ""
		}
		claims, err := base64.RawURLEncoding.DecodeString(parts[1])
		var account struct{ Email string }
		if err != nil || json.Unmarshal(claims, &account) != nil || email != "" && normalize(account.Email) != email {
			return ""
		}
		email = normalize(account.Email)
	}
	if proof("validate", email) == "" {
		return ""
	}
	return email
}

func (dirs paths) login() string {
	if !dirs.allowed() {
		return ""
	}
	return readIdentity()
}

func (dirs paths) lock() (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(filepath.Join(dirs.data, "active.lock"))
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
}
