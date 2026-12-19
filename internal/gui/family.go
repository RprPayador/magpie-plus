package gui

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/autostart"
	"github.com/yetone/magpie/internal/family"
	familylocal "github.com/yetone/magpie/internal/family/local"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

//go:embed family.html
var familyPage string
var familyLogin = provider.ActiveAgyLogin
var familyTray func() (bool, bool)
var setFamilyTray = autostart.Set

type familyOptions struct {
	Desktop bool  `json:"desktop"`
	CLI     bool  `json:"cli"`
	Tray    *bool `json:"tray"`
}

func familyStatus(web bool) (map[string]any, error) {
	client, err := family.Load()
	if err != nil {
		return nil, err
	}
	login := familyLogin()
	out := map[string]any{
		"signedIn": login != "", "uploading": client.CanUpload(),
		"matched": client.LocalPermit(login, time.Now()),
		"desktop": sessions.Reads("antigravity"), "cli": sessions.Reads("agy"),
		"sync": familylocal.Status(client),
	}
	if !web && familyTray != nil {
		out["tray"], out["available"] = familyTray()
		out["running"] = familylocal.Running()
	}
	return out, nil
}

func (options familyOptions) apply(web bool) bool {
	client, err := family.Load()
	if err != nil || !client.LocalPermit(familyLogin(), time.Now()) {
		return false
	}
	agents := map[string]bool{}
	if options.Desktop && !sessions.Reads("antigravity") {
		agents["antigravity"] = true
	}
	if options.CLI && !sessions.Reads("agy") {
		agents["agy"] = true
	}
	if len(agents) > 0 {
		if sessions.SetReads(nil, agents) != nil {
			return false
		}
		forgetStats()
	}
	if options.Tray != nil {
		if web || familyTray == nil {
			return false
		}
		on, available := familyTray()
		if !available || on != *options.Tray && setFamilyTray(*options.Tray) != nil {
			return false
		}
		on, available = familyTray()
		if !available || on != *options.Tray {
			return false
		}
	}
	return (!options.Desktop || sessions.Reads("antigravity")) && (!options.CLI || sessions.Reads("agy"))
}

func familyLocal(req *http.Request, web bool) bool {
	if !web {
		return req.Context().Value(windowSchemeKey{}) != nil
	}
	host := (&url.URL{Host: req.Host}).Hostname()
	return loopbackPeer(req.RemoteAddr) && (host == "localhost" || net.ParseIP(host).IsLoopback()) &&
		gateway.FromThisComputer(req) && req.Header.Get("X-Forwarded-Host") == ""
}

func familyWeb(req *http.Request, client family.Client) (configured, trusted bool) {
	origin, peer := client.WebAccess()
	if !client.CanView() || net.ParseIP(peer) == nil || !loopbackPeer(req.RemoteAddr) ||
		origin != "http://"+req.Host && origin != "https://"+req.Host {
		return false, false
	}
	if len(req.Header.Values("Origin")) > 1 || req.Header.Get("Origin") != "" && req.Header.Get("Origin") != origin ||
		req.Method == http.MethodPost && req.Header.Get("Origin") != origin ||
		req.Header.Get("Forwarded") != "" || req.Header.Get("X-Forwarded-Host") != "" {
		return false, false
	}
	for _, key := range []string{"X-Real-IP", "X-Forwarded-For"} {
		if len(req.Header.Values(key)) != 1 || req.Header.Get(key) != peer {
			return true, false
		}
	}
	if strings.HasPrefix(origin, "https://") && (len(req.Header.Values("X-Forwarded-Proto")) != 1 || req.Header.Get("X-Forwarded-Proto") != "https") {
		return true, false
	}
	return true, true
}

func familyEntries(out map[string]any, req *http.Request, web bool) {
	local := familyLocal(req, web)
	if local {
		out["familyJoin"] = true
	}
	client, err := family.Load()
	if err != nil {
		return
	}
	if local {
		out["familyUploading"] = client.CanUpload()
		out["familyAdmin"] = client.CanAdmin() || !client.CanView() && !client.CanUpload()
	} else if web {
		configured, trusted := familyWeb(req, client)
		if !configured {
			return
		}
		if !trusted {
			out["familyLocked"] = true
			return
		}
		out["familyAdmin"] = client.CanAdmin()
	} else {
		return
	}
	if client.CanView() {
		out["family"] = true
	}
}

func familyArtifact(mux *http.ServeMux, web bool) {
	mux.HandleFunc("POST /api/artifacts/family/admin", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if req.URL.RawQuery != "" || req.URL.ForceQuery || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		local := familyLocal(req, web)
		if !local {
			client, err := family.Load()
			_, trusted := familyWeb(req, client)
			if !web || err != nil || !trusted || !client.CanAdmin() {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
		}
		var input struct {
			Server  string              `json:"server"`
			Key     string              `json:"key"`
			Request family.AdminRequest `json:"request"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(rw, req.Body, 12288))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			rw.WriteHeader(400)
			return
		}
		if !local && (input.Server != "" || input.Key != "") {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		result, err := family.Admin(req.Context(), input.Server, input.Key, input.Request)
		if err != nil {
			writeJSON(rw, map[string]bool{"failed": true})
			return
		}
		writeJSON(rw, result)
	})
	mux.HandleFunc("POST /api/artifacts/family/manage", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if !familyLocal(req, web) || req.URL.RawQuery != "" || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		var input struct {
			Action  string
			Options familyOptions
		}
		decoder := json.NewDecoder(http.MaxBytesReader(rw, req.Body, 512))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		var state string
		switch input.Action {
		case "status":
			status, err := familyStatus(web)
			if err != nil {
				rw.WriteHeader(http.StatusConflict)
				return
			}
			writeJSON(rw, status)
			return
		case "configure":
			if !input.Options.apply(web) {
				rw.WriteHeader(http.StatusConflict)
				return
			}
			familylocal.EnrollmentChanged()
			state = "configured"
		case "stop":
			if family.StopUploads() != nil {
				rw.WriteHeader(http.StatusConflict)
				return
			}
			familylocal.EnrollmentChanged()
			state = "stopped"
		case "sync", "refresh":
			syncNow := familylocal.Sync
			if input.Action == "refresh" {
				syncNow = familylocal.RefreshAndSync
			}
			switch syncNow(req.Context()) {
			case nil:
				state = "sent"
			case family.ErrDenied:
				state = "denied"
			case familylocal.ErrNoQuota:
				state = "quota"
			default:
				state = "unavailable"
			}
		default:
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSON(rw, map[string]string{"state": state})
	})
	mux.HandleFunc("POST /api/artifacts/family/join", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if !familyLocal(req, web) || req.URL.RawQuery != "" || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		var input struct {
			Server  string        `json:"server"`
			Invite  string        `json:"invite"`
			Consent bool          `json:"consent"`
			Options familyOptions `json:"options"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(rw, req.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
			!input.Consent || input.Options.Tray != nil && (web || familyTray == nil) ||
			family.Join(req.Context(), input.Server, input.Invite, familyLogin()) != nil {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		configured := input.Options.apply(web)
		familylocal.EnrollmentChanged()
		writeJSON(rw, map[string]bool{"joined": true, "configured": configured})
	})
	mux.HandleFunc("GET /api/artifacts/family", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if req.URL.RawQuery != "" || req.URL.ForceQuery || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		client, err := family.Load()
		_, trusted := familyWeb(req, client)
		if err != nil || !client.CanView() || !familyLocal(req, web) && !(web && trusted) {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		var report any
		if client.CanAdmin() {
			report, err = client.Reports(req.Context())
		} else {
			report, err = client.Report(req.Context())
		}
		var data []byte
		switch {
		case errors.Is(err, family.ErrDenied):
			data = []byte(`{"error":"denied"}`)
		case err != nil:
			data = []byte(`{"error":"unavailable"}`)
		default:
			data, err = json.Marshal(report)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		writeJSON(rw, map[string]string{"html": strings.Replace(familyPage, "__REPORT__", string(data), 1)})
	})
}
