package gui

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/agent"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// Agents on other computers (#8318, phase 1; AGI_on_the_way on X,
// wangtx-wtx and sandro1123: one gateway on a server, ~20 agents on 6
// computers, each with a gateway key, some keys shared). The Agents page
// lists the agents found on this computer only; this lists who called
// this gateway from other computers in the last 30 days, by device, as
// the usage log says (usage.RemoteCallers): each agent, by the gateway's
// judgement of its User-Agent and headers, under each key, with when it
// was last seen and the model its newest answered call went to. A caller
// that is no agent magpie knows (a script, a service) is read-only: it
// has no settings for magpie to show. Nothing is asked of, or written on,
// another computer. It is the window's and the signed-in page's, as all
// of /api is; a gateway key never reaches it.

// remoteDays is how far back a caller is listed.
const remoteDays = 30

// remoteName is gateway.ClientName; a test's own, so none looks a name up.
var remoteName, defaultRemoteName = gateway.ClientName, gateway.ClientName

// remoteAgent is one row of the list.
type remoteAgent struct {
	usage.RemoteCaller
	// Device is what tells the computer apart: the other magpie's name
	// (Via), the client a proxy said it passed on (Fwd), the name a
	// lookup found for the address, else the address
	Device string `json:"device"`
	// DeviceLabel is the server-resolved custom display name from
	// settings.RemoteDeviceNames when one matches this caller.
	DeviceLabel string `json:"deviceLabel,omitempty"`
	// Name and Icon are the agent's as magpie knows it; ReadOnly a
	// caller that is no agent
	Name     string `json:"name"`
	Icon     string `json:"icon,omitempty"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	// Kind is "agent" for known coding agents, "client" for standalone AI
	// client apps (such as Operit, LobeHub, FlowDown, Bob), and "utility"
	// for built-in helpers, HTTP libraries, browsers, and other read-only
	// scripts/services. Auxiliary is true when Kind == "utility" so the UI
	// can tuck non-agent callers into a secondary section by default.
	Kind      string `json:"kind,omitempty"`
	Auxiliary bool   `json:"auxiliary,omitempty"`
}

// remoteClientApps are standalone external AI client applications shown
// alongside coding agents in the primary list.
var remoteClientApps = map[string]bool{
	"operit": true, "lobehub": true, "flowdown": true, "bob": true,
	"cherry-studio": true, "cherrystudio": true, "chatbox": true,
	"kelivo": true, "rikka-hub": true, "rikkahub": true,
}

func remoteCallerKind(c usage.RemoteCaller, readOnly bool) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(c.Agent))
	switch {
	case id == "", id == "other", id == "memory", id == "magpie", strings.HasPrefix(id, "magpie-"):
		return "utility", true
	case id == "curl", usage.IsLibrary(id), strings.HasPrefix(id, "python"):
		return "utility", true
	case id == "mozilla", strings.HasPrefix(id, "mozilla/"):
		return "utility", true
	case remoteClientApps[id]:
		return "client", false
	case !readOnly:
		return "agent", false
	default:
		return "utility", true
	}
}

type remoteAgentsReply struct {
	Agents  []remoteAgent     `json:"agents"`
	Aliases map[string]string `json:"aliases,omitempty"`
	// Unknown is why the list couldn't be read; the list says nothing then
	Unknown string `json:"unknown,omitempty"`
}

type remoteDeviceRenameReply struct {
	OK      bool              `json:"ok"`
	Key     string            `json:"key"`
	Name    string            `json:"name,omitempty"`
	Aliases map[string]string `json:"aliases"`
}

func resolveRemoteDeviceAlias(aliases map[string]string, c usage.RemoteCaller, device string) string {
	if len(aliases) == 0 {
		return ""
	}
	look := func(k string) string {
		if k == "" {
			return ""
		}
		return strings.TrimSpace(aliases[k])
	}
	if c.Computer != "" {
		if v := look("id:" + c.Computer); v != "" {
			return v
		}
		if v := look("computer:" + c.Computer); v != "" {
			return v
		}
		if len(c.Computer) > 8 {
			short := c.Computer[:8]
			if v := look("id:" + short); v != "" {
				return v
			}
			if v := look("computer:" + short); v != "" {
				return v
			}
		}
	}
	if c.Label != "" {
		if v := look("label:" + c.Label); v != "" {
			return v
		}
	}
	if c.Via != "" {
		if v := look("via:" + c.Via); v != "" {
			return v
		}
	}
	if device != "" {
		if v := look("name:" + device); v != "" {
			return v
		}
	}
	if c.Via == "" && c.Label == "" && c.Fwd != "" && c.Addr != "" {
		if v := look("name:" + c.Fwd + " via " + c.Addr); v != "" {
			return v
		}
	}
	if c.Label != "" {
		if v := look(c.Label); v != "" {
			return v
		}
	}
	if c.Via != "" {
		if v := look(c.Via); v != "" {
			return v
		}
	}
	if device != "" {
		if v := look(device); v != "" {
			return v
		}
	}
	return ""
}

func remoteAgents(now time.Time) remoteAgentsReply {
	list, ok := usage.RemoteCallers(now.AddDate(0, 0, -remoteDays))
	if !ok {
		return remoteAgentsReply{Agents: []remoteAgent{}, Unknown: "Couldn't read the usage log"}
	}
	aliases := settings.RemoteDeviceNamesNow()
	out := make([]remoteAgent, 0, len(list))
	for _, c := range list {
		ra := remoteAgent{RemoteCaller: c}
		switch {
		case c.Computer != "" && c.Label != "":
			ra.Device = c.Label
		case c.Via != "":
			ra.Device = c.Via
		case c.Label != "":
			ra.Device = c.Label
		case c.Fwd != "":
			// the proxy's word for the client it passed on, never looked up
			ra.Device = c.Fwd
		default:
			name, own := remoteName(c.Addr)
			if own {
				// this computer's own address (its LAN one): its own agents
				continue
			}
			ra.Device = name
			if ra.Device == "" {
				ra.Device = c.Addr
			}
		}
		ra.DeviceLabel = resolveRemoteDeviceAlias(aliases, c, ra.Device)
		ra.ReadOnly = !usage.IsAgent(c.Agent)
		ra.Name = usage.AgentName(c.Agent)
		if a, err := agent.Find(c.Agent); err == nil && !ra.ReadOnly {
			ra.Name, ra.Icon = a.Name, a.Icon
		}
		ra.Kind, ra.Auxiliary = remoteCallerKind(c, ra.ReadOnly)
		out = append(out, ra)
	}
	return remoteAgentsReply{Agents: out, Aliases: aliases}
}

func remoteAgentsAPI(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/agents/remote", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Cache-Control", "no-store")
		writeJSON(rw, remoteAgents(time.Now()))
	})
	mux.HandleFunc("POST /api/agents/remote/rename", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Key       string   `json:"key"`
			Name      string   `json:"name"`
			ClearKeys []string `json:"clearKeys,omitempty"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 16<<10))
		if err := dec.Decode(&in); err != nil {
			fail(rw, err)
			return
		}
		key, name, aliases, err := settings.SetRemoteDeviceName(in.Key, in.Name, in.ClearKeys...)
		if err != nil {
			fail(rw, err)
			return
		}
		if aliases == nil {
			aliases = map[string]string{}
		}
		rw.Header().Set("Cache-Control", "no-store")
		writeJSON(rw, remoteDeviceRenameReply{
			OK:      true,
			Key:     key,
			Name:    name,
			Aliases: aliases,
		})
	})
}
