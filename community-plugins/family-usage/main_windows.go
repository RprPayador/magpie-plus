package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	familyupdate "github.com/RprPayador/magpie-plus/community-plugins/family-update"
	"golang.org/x/sys/windows"
)

const clientKind = "magpie"

var version = "1.2.6"
var releasePublicKey string

//go:embed panel.html
var familyPanel string

func (dirs paths) engine() familyupdate.Engine {
	return familyupdate.Engine{Data: dirs.data, Client: clientKind, Version: version, Key: releasePublicKey}
}

func (dirs paths) applyUpdate(ctx context.Context, member membership, release familyupdate.Release) error {
	return member.installUpdate(ctx, dirs.engine(), release)
}

func (member membership) installUpdate(ctx context.Context, engine familyupdate.Engine, release familyupdate.Release) error {
	if !release.Trusted(engine.Client, engine.Version, engine.Key) {
		return invalidStorage
	}
	response, err := member.raw(ctx, http.MethodGet, "/v1/update", member.Upload, nil, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "application/octet-stream" ||
		response.ContentLength != -1 && response.ContentLength != release.Size {
		return offline
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, release.Size+1))
	if err != nil {
		return offline
	}
	return engine.Install(ctx, release, data)
}

func panel(address, key string, dirs paths, commands chan<- action) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		headers := writer.Header()
		headers.Set("Cache-Control", "no-store")
		headers.Set("Referrer-Policy", "no-referrer")
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src http://"+address+"; base-uri 'none'; form-action 'none'")
		if request.Host != address || request.URL.RawQuery != "" || request.URL.ForceQuery {
			writer.WriteHeader(403)
			return
		}
		if request.Method == "GET" && request.URL.Path == "/" {
			headers.Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(writer, familyPanel)
			return
		}
		if request.URL.Path != "/member" || request.Header.Get("Origin") != "null" {
			writer.WriteHeader(403)
			return
		}
		headers.Set("Access-Control-Allow-Origin", "null")
		headers.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		headers.Set("Access-Control-Allow-Methods", "POST")
		if request.Method == "OPTIONS" {
			writer.WriteHeader(204)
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
			headers.Set("Content-Type", "application/json")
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
			headers.Set("Content-Type", "application/json")
			json.NewEncoder(writer).Encode(state)
		case <-request.Context().Done():
		}
	})
}

func supervise(ctx context.Context, cancel context.CancelFunc, dirs paths, ready chan<- struct{}) {
	beats := make(chan struct{})
	go func() {
		defer close(beats)
		input := bufio.NewScanner(os.Stdin)
		for input.Scan() && input.Text() == "alive" {
			select {
			case beats <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
	}()
	defer cancel()
	timer := time.NewTimer(9 * time.Second)
	defer timer.Stop()
	enabled := time.NewTicker(time.Second)
	defer enabled.Stop()
	for {
		select {
		case _, ok := <-beats:
			if !ok {
				return
			}
			if ready != nil {
				close(ready)
				ready = nil
			}
			timer.Reset(9 * time.Second)
		case <-enabled.C:
			if !dirs.enabled() {
				return
			}
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

func serve(dirs paths) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	go supervise(ctx, cancel, dirs, ready)
	select {
	case <-ctx.Done():
		return 0
	case <-ready:
	}
	if !dirs.enabled() {
		return 0
	}
	if os.MkdirAll(dirs.data, 0700) != nil {
		return 1
	}
	lock, err := dirs.lock()
	if err != nil {
		return 1
	}
	defer windows.CloseHandle(lock)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	defer listener.Close()
	address := listener.Addr().String()
	var secret [32]byte
	rand.Read(secret[:])
	key := hex.EncodeToString(secret[:])
	commands := make(chan action)
	server := http.Server{Handler: panel(address, key, dirs, commands), ReadTimeout: 6 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	defer server.Close()
	pageFile := filepath.Join(dirs.folder, "page", "endpoint.js")
	bootstrap := `globalThis.familyPanel="http://` + address + `/#` + key + `";`
	if writeAtomic(pageFile, []byte(bootstrap)) != nil {
		return 1
	}
	defer os.Remove(pageFile)
	go func() { server.Serve(listener); cancel() }()
	worker := controller{dirs: dirs}
	worker.run(ctx, commands)
	if worker.restart {
		return familyupdate.Restart
	}
	return 0
}

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--update-version" {
		fmt.Println(version)
		return
	}
	if len(args) < 1 || len(args) > 2 {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	folder := filepath.Dir(exe)
	if len(args) == 2 {
		folder = args[1]
	}
	dirs, err := layout(args[0], folder)
	if err != nil {
		return
	}
	if dirs.enabled() {
		if code, running := dirs.engine().Run([]string{args[0], folder}); running {
			os.Exit(code)
		}
	}
	os.Exit(serve(dirs))
}
