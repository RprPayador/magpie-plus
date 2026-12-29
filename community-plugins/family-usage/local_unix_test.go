//go:build !windows

package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	familyupdate "github.com/RprPayador/magpie-plus/community-plugins/family-update"
)

const clientKind = "magpie"

var version = "1.2.6"
var releasePublicKey string

type paths struct {
	config, home, roaming, folder, cache, data string
}

func localPath(path string) bool {
	return filepath.IsAbs(path)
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

var unixTestKey = sha256.Sum256([]byte("family-usage-unix-test-seal-key"))

func protect(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, invalidStorage
	}
	block, err := aes.NewCipher(unixTestKey[:])
	if err != nil {
		return nil, invalidStorage
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, invalidStorage
	}
	nonce := make([]byte, gcm.NonceSize())
	if encrypt {
		return gcm.Seal(nonce, nonce, data, nil), nil
	}
	if len(data) < gcm.NonceSize() {
		return nil, invalidStorage
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return nil, invalidStorage
	}
	return plain, nil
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
	if err != nil || !decodeStorage(plain, value) {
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
	return ""
}

func (dirs paths) refresh(ctx context.Context, login string, grant permit) []reading {
	return nil
}

func (dirs paths) applyUpdate(ctx context.Context, member membership, release familyupdate.Release) error {
	return invalidStorage
}

func panel(address, key string, dirs paths, commands chan<- action) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Host != address || request.URL.RawQuery != "" || request.URL.ForceQuery {
			writer.WriteHeader(403)
			return
		}
		if request.URL.Path != "/member" || request.Header.Get("Origin") != "null" {
			writer.WriteHeader(403)
			return
		}
		if request.Method != "POST" || request.Header.Get("Content-Type") != "application/json" ||
			!hmac.Equal([]byte(request.Header.Get("Authorization")), []byte("Bearer "+key)) {
			writer.WriteHeader(403)
			return
		}
		var input action
		body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, 4096))
		if err != nil || !strict(body, &input) {
			writer.WriteHeader(400)
			return
		}
		if input.Op == "report" {
			writer.Header().Set("Content-Type", "application/json")
			var member membership
			login := dirs.login()
			err := dirs.load(authorizationFile, &member)
			if errors.Is(err, os.ErrNotExist) {
				json.NewEncoder(writer).Encode(map[string]string{"state": "off"})
				return
			}
			if err != nil || !isHex(member.Upload, 64) {
				json.NewEncoder(writer).Encode(map[string]string{"state": "storage"})
				return
			}
			ctx, cancel := context.WithTimeout(request.Context(), 8*time.Second)
			defer cancel()
			if err := dirs.guard(ctx, member, login); err != nil {
				json.NewEncoder(writer).Encode(map[string]string{"state": err.Error()})
				return
			}
			report, err := member.report(ctx)
			if err == nil {
				err = dirs.guard(ctx, member, login)
			}
			if err != nil {
				json.NewEncoder(writer).Encode(map[string]string{"state": err.Error()})
				return
			}
			json.NewEncoder(writer).Encode(report)
			return
		}
		input.reply = make(chan status, 1)
		select {
		case commands <- input:
		case <-request.Context().Done():
			return
		case <-time.After(4 * time.Second):
			writer.WriteHeader(503)
			return
		}
		select {
		case state := <-input.reply:
			writer.Header().Set("Content-Type", "application/json")
			json.NewEncoder(writer).Encode(state)
		case <-request.Context().Done():
		}
	})
}
