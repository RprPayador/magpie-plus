package family

import (
	"net"
	"net/http"
	"strings"
)

const (
	edgeProxyHeader = "X-Magpie-Edge"
	edgeMemberProxy = "member-proxy"
)

var forbiddenDirectProxyHeaders = []string{
	"X-Forwarded-For",
	"X-Real-IP",
	"Forwarded",
	"X-Forwarded-Host",
	"X-Forwarded-Proto",
	"Via",
	edgeProxyHeader,
}

// requireDirectLoopback enforces that privileged routes (/v1/admin,
// /v1/admin/reports, /v1/agent/*, /v1/report) are only reachable over a
// direct loopback connection and NEVER through a reverse proxy, even if the
// caller presents a valid administrator or viewer bearer token.
func requireDirectLoopback(req *http.Request) bool {
	if req == nil {
		return false
	}
	host := strings.TrimSpace(req.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	for _, key := range forbiddenDirectProxyHeaders {
		for _, val := range req.Header.Values(key) {
			if strings.TrimSpace(val) != "" {
				return false
			}
		}
	}
	return true
}

// clientIPFromRequest extracts the caller's IP for rate limiting. It trusts
// X-Real-IP only when the request arrived over loopback from the local member
// reverse proxy stamped with X-Magpie-Edge: member-proxy.
func clientIPFromRequest(req *http.Request) string {
	if req == nil {
		return "unknown"
	}
	host := strings.TrimSpace(req.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	peer := net.ParseIP(strings.Trim(host, "[]"))
	if peer != nil && peer.IsLoopback() && strings.TrimSpace(req.Header.Get(edgeProxyHeader)) == edgeMemberProxy {
		if realIP := strings.TrimSpace(req.Header.Get("X-Real-IP")); realIP != "" {
			if parsed := net.ParseIP(strings.Trim(realIP, "[]")); parsed != nil {
				return parsed.String()
			}
		}
	}
	if peer != nil {
		return peer.String()
	}
	if host != "" {
		return host
	}
	return "unknown"
}
