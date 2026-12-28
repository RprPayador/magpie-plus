package gui

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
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

type familySlotView struct {
	Binding string                 `json:"binding"`
	Code    string                 `json:"code,omitempty"`
	Server  string                 `json:"server,omitempty"`
	Active  bool                   `json:"active"`
	Matched bool                   `json:"matched"`
	State   string                 `json:"state"`
	From    int64                  `json:"from,omitempty"`
	Until   int64                  `json:"until,omitempty"`
	Sync    familylocal.SyncStatus `json:"sync,omitempty"`
}

func maskFamilyLogin(login string) string {
	norm := strings.ToLower(strings.TrimSpace(login))
	local, domain, ok := strings.Cut(norm, "@")
	if !ok || local == "" || domain == "" {
		return ""
	}
	maskPart := func(s string) string {
		r := []rune(s)
		switch len(r) {
		case 0:
			return "*"
		case 1:
			return "*"
		case 2:
			return string(r[:1]) + "*"
		default:
			return string(r[:2]) + "***"
		}
	}
	host, tld, hasDot := strings.Cut(domain, ".")
	maskedDomain := maskPart(domain)
	if hasDot && tld != "" {
		maskedDomain = maskPart(host) + "." + tld
	}
	masked := maskPart(local) + "@" + maskedDomain
	if masked == norm || strings.Contains(masked, norm) {
		return "***"
	}
	return masked
}

func slotStateRank(state string) int {
	switch state {
	case "active":
		return 0
	case "standby":
		return 1
	case "expired":
		return 2
	default:
		return 3
	}
}

func familyStatus(web bool) (map[string]any, error) {
	client, err := family.Load()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	nowMS := now.UnixMilli()
	login := familyLogin()
	slots := client.Slots()
	slotViews := make([]familySlotView, 0, len(slots))
	baseServer := client.BaseServer()
	for _, slot := range slots {
		isActive := login != "" && slot.MatchesLogin(login)
		isMatched := isActive && slot.LocalPermit(login, now)
		state := "standby"
		switch {
		case slot.Permit.From == 0 && slot.Permit.Until == 0 && slot.Binding != slot.PermitHash():
			state = "revoked"
		case slot.Permit.Until > 0 && nowMS >= slot.Permit.Until:
			state = "expired"
		case isMatched:
			state = "active"
		case isActive && slot.Permit.From > 0 && slot.Permit.Until > 0 && !isMatched:
			state = "revoked"
		}
		effServer, _ := slot.EffectiveServer(baseServer, "")
		slotViews = append(slotViews, familySlotView{
			Binding: slot.Binding,
			Code:    slot.Permit.Code,
			Server:  effServer,
			Active:  isActive,
			Matched: isMatched,
			State:   state,
			From:    slot.Permit.From,
			Until:   slot.Permit.Until,
			Sync:    familylocal.SlotStatus(client, slot.Binding),
		})
	}
	slices.SortFunc(slotViews, func(a, b familySlotView) int {
		if d := cmp.Compare(slotStateRank(a.State), slotStateRank(b.State)); d != 0 {
			return d
		}
		return cmp.Compare(a.Binding, b.Binding)
	})
	matched := client.LocalPermit(login, now)
	syncStatus := familylocal.StatusFor(client, login)
	out := map[string]any{
		"signedIn":      login != "",
		"activeBinding": family.LoginBinding(login),
		"activeAccount": maskFamilyLogin(login),
		"uploading":     client.CanUpload(),
		"matched":       matched,
		"slotCount":     len(slotViews),
		"slots":         slotViews,
		"desktop":       sessions.Reads("antigravity"),
		"cli":           sessions.Reads("agy"),
		"sync":          syncStatus,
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
		(req.Method != http.MethodGet && req.Method != http.MethodHead) && req.Header.Get("Origin") != origin ||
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

func familyAdminGuard(req *http.Request, web bool) (family.Client, bool) {
	client, err := family.Load()
	if err != nil || !client.CanAdmin() {
		return family.Client{}, false
	}
	if familyLocal(req, web) {
		return client, true
	}
	_, trusted := familyWeb(req, client)
	if !web || !trusted {
		return family.Client{}, false
	}
	return client, true
}

func familyArtifact(mux *http.ServeMux, web bool) {
	proxyAgent := func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		client, ok := familyAdminGuard(req, web)
		if !ok {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		if req.URL.RawQuery != "" {
			if parsed, err := url.ParseQuery(req.URL.RawQuery); err != nil {
				rw.WriteHeader(http.StatusBadRequest)
				return
			} else {
				for k := range parsed {
					switch strings.ToLower(strings.TrimSpace(k)) {
					case "key", "token", "admin", "secret", "auth", "authorization", "api_key", "apikey", "bearer", "password":
						rw.WriteHeader(http.StatusUnauthorized)
						return
					}
				}
			}
		}
		subPath := strings.TrimPrefix(req.URL.EscapedPath(), "/api/artifacts/family/agent")
		if subPath == "" || !strings.HasPrefix(subPath, "/") {
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		var body []byte
		if req.Method != http.MethodGet {
			if req.ContentLength > 128<<10 {
				rw.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			ct := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Type")))
			if ct != "" && !strings.HasPrefix(ct, "application/json") {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
			var err error
			body, err = io.ReadAll(http.MaxBytesReader(rw, req.Body, 128<<10))
			if err != nil {
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(strings.TrimSpace(string(body))) > 0 && ct == "" {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
		}
		status, data, headers, err := client.AgentProxy(req.Context(), req.Method, subPath, req.URL.RawQuery, body, req.Header)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json; charset=utf-8")
			if errors.Is(err, family.ErrDenied) {
				rw.WriteHeader(http.StatusForbidden)
				_, _ = rw.Write([]byte(`{"ok":false,"apiVersion":"v1","revision":0,"error":{"code":"unauthorized","message":"family admin access denied"}}`))
				return
			}
			rw.WriteHeader(http.StatusBadGateway)
			_, _ = rw.Write([]byte(`{"ok":false,"apiVersion":"v1","revision":0,"error":{"code":"internal_error","message":"family agent service unavailable"}}`))
			return
		}
		for k, vals := range headers {
			for _, v := range vals {
				rw.Header().Add(k, v)
			}
		}
		if rw.Header().Get("Content-Type") == "" {
			rw.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		rw.WriteHeader(status)
		_, _ = rw.Write(data)
	}
	mux.HandleFunc("GET /api/artifacts/family/agent/{rest...}", proxyAgent)
	mux.HandleFunc("POST /api/artifacts/family/agent/{rest...}", proxyAgent)
	mux.HandleFunc("PATCH /api/artifacts/family/agent/{rest...}", proxyAgent)
	mux.HandleFunc("DELETE /api/artifacts/family/agent/{rest...}", proxyAgent)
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
		decoder := json.NewDecoder(http.MaxBytesReader(rw, req.Body, 65536))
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
			writeJSON(rw, familyAdminError(err, input.Request.Action, input.Key != ""))
			return
		}
		writeJSON(rw, result)
	})
	mux.HandleFunc("POST /api/artifacts/family/sync-orca-quotas", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if !familyLocal(req, web) || req.URL.RawQuery != "" || req.URL.ForceQuery || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		client, err := family.Load()
		if err != nil || !client.CanAdmin() {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		result, err := familylocal.SyncOrcaQuotas(req.Context())
		if err != nil {
			writeJSON(rw, map[string]any{"ok": false, "failed": true})
			return
		}
		writeJSON(rw, result)
	})
	mux.HandleFunc("POST /api/artifacts/family/refresh-all-quotas", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if req.URL.RawQuery != "" || req.URL.ForceQuery || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		client, err := family.Load()
		if err != nil || !client.CanAdmin() {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		local := familyLocal(req, web)
		if !local {
			_, trusted := familyWeb(req, client)
			if !web || !trusted {
				rw.WriteHeader(http.StatusForbidden)
				return
			}
		}
		var body struct {
			Family string `json:"family"`
		}
		if req.Body != nil {
			dec := json.NewDecoder(io.LimitReader(req.Body, 4<<10))
			if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		reqFamily := strings.TrimSpace(body.Family)
		// Always trigger server-side VPS isolated AGY refresh via request-refresh.
		// Never spawn local wsl.exe / orca_quotas from this route; manual local
		// Orca sync remains available via POST /api/artifacts/family/sync-orca-quotas.
		adminReq := family.AdminRequest{Action: "request-refresh", LedgerOnly: true}
		if reqFamily != "" {
			adminReq.Family = &reqFamily
		}
		sig, err := family.Admin(req.Context(), "", "", adminReq)
		if err != nil {
			writeJSON(rw, map[string]any{
				"ok":           false,
				"failed":       true,
				"vps":          true,
				"remote":       !local,
				"serverTimeMs": time.Now().UnixMilli(),
				"message":      "发送 VPS 刷新信号失败，请检查服务连接",
			})
			return
		}
		serverTimeMs := sig.ServerTimeMs
		if serverTimeMs <= 0 {
			serverTimeMs = time.Now().UnixMilli()
		}
		requestedAt := sig.RefreshRequestedAt
		completedAt := sig.RefreshCompletedAt
		var refreshingCount, cooldownCount, unauthCount, boundCount int
		var maxCooldownUntil int64
		var queuedFamilies []string
		for _, fam := range sig.Families {
			if reqFamily != "" && !strings.EqualFold(fam, reqFamily) {
				continue
			}
			if strings.TrimSpace(sig.Owners[fam]) == "" {
				continue
			}
			boundCount++
			st, ok := sig.RefreshStatuses[fam]
			if !ok {
				continue
			}
			if reqFamily != "" {
				if st.RequestedAt > 0 {
					requestedAt = st.RequestedAt
				}
				if st.CompletedAt > 0 {
					completedAt = st.CompletedAt
				} else if st.RequestedAt > 0 {
					completedAt = 0
				}
			}
			if st.Refreshing || st.Mode == "refreshing" {
				refreshingCount++
				queuedFamilies = append(queuedFamilies, fam)
			} else if st.Cooldown || st.Mode == "cooldown" {
				cooldownCount++
				if st.CooldownUntil > maxCooldownUntil {
					maxCooldownUntil = st.CooldownUntil
				}
			} else if st.Mode == "unauthenticated" {
				unauthCount++
			}
		}
		if boundCount == 0 {
			writeJSON(rw, map[string]any{
				"ok":           true,
				"vps":          true,
				"remote":       !local,
				"completed":    true,
				"serverTimeMs": serverTimeMs,
				"message":      "暂无绑定主号的家庭组",
			})
			return
		}
		// All bound owners are in anti-risk cooldown: return cached immediately.
		if refreshingCount == 0 && unauthCount == 0 && cooldownCount > 0 {
			remSec := int64(math.Ceil(float64(maxCooldownUntil-serverTimeMs) / 1000))
			if remSec < 1 {
				remSec = 1
			}
			writeJSON(rw, map[string]any{
				"ok":              true,
				"vps":             true,
				"remote":          !local,
				"completed":       false,
				"cooldown":        true,
				"cooldownUntil":   maxCooldownUntil,
				"cooldownSeconds": remSec,
				"serverTimeMs":    serverTimeMs,
				"message":         fmt.Sprintf("防风控冷却中（剩余 %ds），已展示最新读数", remSec),
			})
			return
		}
		// VPS refresher queued >=1 owners: return immediately so the UI
		// finishes via lightweight auto-poll without blocking HTTP.
		if refreshingCount > 0 {
			resp := map[string]any{
				"ok":           true,
				"vps":          true,
				"remote":       !local,
				"completed":    false,
				"refreshing":   true,
				"requestedAt":  requestedAt,
				"serverTimeMs": serverTimeMs,
				"message":      "VPS 美区出口正在后台串行刷新，页面将自动更新",
			}
			if len(queuedFamilies) > 0 {
				resp["queuedFamilies"] = queuedFamilies
			}
			writeJSON(rw, resp)
			return
		}
		if unauthCount > 0 {
			writeJSON(rw, map[string]any{
				"ok":              true,
				"vps":             true,
				"remote":          !local,
				"completed":       false,
				"unauthenticated": true,
				"cooldown":        cooldownCount > 0,
				"cooldownUntil":   maxCooldownUntil,
				"requestedAt":     requestedAt,
				"serverTimeMs":    serverTimeMs,
				"message":         "主号尚未在服务端完成授权，请运行 family-owner-login 完成一次性登录（当前展示已有读数）",
			})
			return
		}
		completed := completedAt >= requestedAt && requestedAt > 0
		msg := "已向 VPS 发送刷新信号，当前展示最新服务端读数"
		if completed {
			msg = "VPS 美区出口已完成官方 AGY 刷新"
		}
		writeJSON(rw, map[string]any{
			"ok":           true,
			"vps":          true,
			"remote":       !local,
			"completed":    completed,
			"completedAt":  completedAt,
			"requestedAt":  requestedAt,
			"serverTimeMs": serverTimeMs,
			"message":      msg,
		})
	})
	mux.HandleFunc("POST /api/artifacts/family/manage", func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		if !familyLocal(req, web) || req.URL.RawQuery != "" || req.Header.Get("Content-Type") != "application/json" {
			rw.WriteHeader(http.StatusForbidden)
			return
		}
		var input struct {
			Action  string        `json:"action"`
			Binding string        `json:"binding"`
			Options familyOptions `json:"options"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(rw, req.Body, 1024))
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
			var stopErr error
			if strings.TrimSpace(input.Binding) != "" {
				stopErr = family.StopUpload(input.Binding)
			} else {
				stopErr = family.StopUploads()
			}
			if stopErr != nil {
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
			case familylocal.ErrNoQuota, familylocal.ErrPartialQuota:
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
			log.Printf("gui: family report unavailable (admin=%v): %v", client.CanAdmin(), err)
			data = []byte(`{"error":"unavailable"}`)
		default:
			data, err = json.Marshal(report)
			if err != nil {
				rw.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		resp := map[string]any{
			"report": json.RawMessage(data),
		}
		var localRaw []byte
		if familyLocal(req, web) {
			if localStat, statErr := familyStatus(web); statErr == nil {
				if raw, mErr := json.Marshal(localStat); mErr == nil {
					localRaw = raw
					resp["localStatus"] = json.RawMessage(localRaw)
				}
			}
		}
		resp["html"] = renderFamilyPageHTML(data, localRaw)
		writeJSON(rw, resp)
	})
}

func renderFamilyPageHTML(data, localRaw []byte) string {
	safeData := strings.ReplaceAll(string(data), "</", `<\/`)
	localReplacement := "null"
	if len(localRaw) > 0 {
		localReplacement = strings.ReplaceAll(string(localRaw), "</", `<\/`)
	}
	return strings.NewReplacer(
		"__REPORT__", safeData,
		"/*__LOCAL_STATUS__*/null", localReplacement,
	).Replace(familyPage)
}

func familyAdminError(err error, action string, connecting bool) map[string]any {
	code := "unavailable"
	msg := "家庭统计服务暂不可用或请求被拒绝，请刷新后重试。"
	var netErr net.Error
	var urlErr *url.Error
	switch {
	case errors.Is(err, family.ErrDenied):
		code = "denied"
		if connecting {
			msg = "连接失败：管理密钥无效、格式错误或与当前家庭服务不匹配。"
		} else {
			msg = "无管理员权限或管理密钥已失效，请重新连接家庭统计服务。"
		}
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		code = "timeout"
		msg = "连接家庭统计服务超时，请检查网络或加密隧道状态后重试。"
	case errors.Is(err, context.Canceled):
		code = "canceled"
		msg = "请求已取消，请重试。"
	case errors.As(err, &urlErr) || errors.As(err, &netErr):
		code = "network_error"
		msg = "无法连接到家庭统计服务，请检查服务地址与网络连接。"
	default:
		code = "rejected"
		switch action {
		case "add", "edit", "renew", "profile":
			msg = "操作被服务端拒绝，可能存在数据版本冲突、重复邮箱、订单周期重叠或字段无效，请刷新后重试。"
		case "create":
			msg = "创建家庭组失败，可能存在重复名称、版本冲突或主号邮箱无效，请刷新后重试。"
		case "delete-family":
			msg = "删除家庭组失败，请确认家庭组为空且数据已刷新后重试。"
		case "family-owner":
			msg = "更新主号邮箱失败，请检查邮箱格式或刷新后重试。"
		case "invite", "revoke":
			msg = "授权操作失败，可能存在版本冲突、成员未分组或设备数量已达上限，请刷新后重试。"
		case "capacity", "set-member-limit":
			msg = "保存上限设置失败，可能存在版本冲突或参数超出范围，请刷新后重试。"
		case "policy", "upgrade", "cancel-upgrade", "set-member-auto-upgrade":
			msg = "更新同步或升级策略失败，请刷新后重试。"
		default:
			if connecting {
				msg = "连接家庭统计服务失败，请检查服务地址、管理密钥及网络状态。"
			}
		}
	}
	return map[string]any{
		"failed":  true,
		"error":   code,
		"message": msg,
	}
}
