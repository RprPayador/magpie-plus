package gateway

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/provider"
)

func (s *Server) antigravityProxyToggle(w http.ResponseWriter, r *http.Request) {
	if !local(r) && !sharedWith(r) {
		writeError(w, provider.Chat, http.StatusForbidden, "share this gateway and send a full-access gateway key to toggle an Antigravity proxy account")
		return
	}
	who := access.Caller(r.Context())
	if who.KeyID == "" || who.ReadOnly || who.Browser {
		writeError(w, provider.Chat, http.StatusUnauthorized, "toggling an Antigravity proxy account requires a full-access gateway key")
		return
	}
	if refuseHeld(w, r, "a held gateway key cannot toggle Antigravity proxy accounts") {
		return
	}
	q := r.URL.Query()
	user := strings.TrimSpace(q.Get("user"))
	enabled, err := strconv.ParseBool(q.Get("enabled"))
	if user == "" || err != nil {
		writeError(w, provider.Chat, http.StatusBadRequest, "provide the account with ?user=<email>&enabled=<true|false>")
		return
	}
	on, err := provider.ToggleAntigravityProxyAccount(user, enabled)
	if err != nil {
		writeError(w, provider.Chat, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "enabled": on})
}
