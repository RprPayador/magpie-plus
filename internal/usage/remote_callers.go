package usage

import (
	"errors"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// RemoteCaller is one caller of this gateway from another computer, as
// its calls in the usage log say (#8318): an agent, or a client that is
// none (a script, a service), on one device under one gateway key. Two
// Claude Codes on two computers are two callers, and so are one
// computer's two keys. Nothing here is asked of the device: what it is
// is what its calls carried.
type RemoteCaller struct {
	Computer string `json:"computer,omitempty"`
	Label    string `json:"label,omitempty"`
	// Via is the computer whose magpie passed the calls on (Record.Via),
	// "" for a client that called this gateway itself
	Via string `json:"via,omitempty"`
	// Addr is the address the calls came from (Record.ClientIP): the
	// other magpie's for Via, the proxy's when Fwd is set
	Addr string `json:"addr,omitempty"`
	// Fwd is the client a proxy at Addr said it passed on
	// (Record.ClientFwd), the proxy's word
	Fwd string `json:"fwd,omitempty"`
	// Agent is the agent its calls named (Record.Agent): a magpie agent
	// id, judged by the gateway from the client's User-Agent and headers,
	// else the client's product, key or app name
	Agent   string `json:"agent"`
	KeyID   string `json:"keyId,omitempty"`
	KeyName string `json:"keyName,omitempty"`
	// Last is its newest call that wasn't turned away
	Last time.Time `json:"last"`
	// Model is the model its newest answered call went to, Provider the
	// provider; "" when no call of its was answered
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	// Calls counts its requests
	Calls int `json:"calls"`

	modelAt time.Time
}

// device is the computer c is on, as its calls tell it: the magpie that
// passed them on, else the client a proxy named, else the address.
func (c RemoteCaller) device() string {
	switch {
	case c.Computer != "":
		return "computer:" + c.Computer
	case c.Via != "":
		return "via:" + c.Via
	case c.Fwd != "":
		return c.Addr + ">" + c.Fwd
	}
	return c.Addr
}

type remoteKey struct{ device, agent, key string }

// remoteCallersCache is RemoteCallers' last fold, by the log's version,
// and its fold over the log's full blocks, which are never written again
// (as providerLastCache's): the Agents page asks each time it is drawn.
var remoteCallersCache struct {
	sync.Mutex
	version uint64
	m       map[remoteKey]RemoteCaller
	prefix  *remotePrefix
}

type remotePrefix struct {
	n    int
	last *rowChunk
	m    map[remoteKey]RemoteCaller
}

// RemoteCallers lists the callers of this gateway from other computers
// whose newest call is at since or after, newest first. False when the
// log is there but couldn't be read whole: unknown, never "no callers".
// A log not written yet has none.
//
// A call is another computer's when it names a client device
// (DeviceLabel), or another magpie passed it on (Via), or a proxy said
// it passed on another client (ClientFwd), or it came from an address
// that isn't loopback. A row kept before the address was (no ClientIP
// and no Device) says nothing of where it came from and isn't counted;
// neither is a call turned away, one magpie made itself, one a client
// reported, a probe, or one brought here by sync, which is another
// gateway's. This computer's own other addresses (its LAN address) are
// the caller's to leave out: only the gateway knows them.
func RemoteCallers(since time.Time) ([]RemoteCaller, bool) {
	snapshot := readLogSnapshot()
	if snapshot.info == nil {
		if _, err := os.Stat(snapshot.path); !errors.Is(err, fs.ErrNotExist) {
			return nil, false
		}
	} else if !snapshot.complete() {
		return nil, false
	}
	c := &remoteCallersCache
	c.Lock()
	defer c.Unlock()
	var m map[remoteKey]RemoteCaller
	if LogCalls == nil && c.m != nil && c.version == snapshot.version {
		m = c.m
	} else {
		blocks := snapshot.blocks
		cut := max(len(blocks)-1, 0)
		pre := c.prefix
		if pre == nil || pre.n > cut || pre.n > 0 && blocks[pre.n-1] != pre.last {
			pre = &remotePrefix{m: map[remoteKey]RemoteCaller{}}
		}
		if pre.n < cut {
			pm := maps.Clone(pre.m)
			foldRemote(blocks[pre.n:cut], pm)
			pre = &remotePrefix{n: cut, last: blocks[cut-1], m: pm}
		}
		m = maps.Clone(pre.m)
		foldRemote(blocks[cut:], m)
		if LogCalls == nil {
			c.version, c.m, c.prefix = snapshot.version, m, pre
		}
	}
	out := make([]RemoteCaller, 0, len(m))
	for _, rc := range m {
		if !rc.Last.Before(since) {
			out = append(out, rc)
		}
	}
	slices.SortFunc(out, func(a, b RemoteCaller) int {
		if d := b.Last.Compare(a.Last); d != 0 {
			return d
		}
		return strings.Compare(a.device()+"\x00"+a.Agent+"\x00"+a.KeyID, b.device()+"\x00"+b.Agent+"\x00"+b.KeyID)
	})
	return out, true
}

// remoteRow is whether r is a call another computer made of this
// gateway, as RemoteCallers counts them. Another computer's own calls,
// brought here by sync, are kept apart from the log (KeepShared) and
// never reach it.
func remoteRow(r Record) bool {
	if r.IsRejected() || r.IsReported() || r.IsProbe() || r.ByMagpie() {
		return false
	}
	if DeviceLabel(r.Device) != "" {
		return true
	}
	if r.ClientIP == "" {
		return false
	}
	if r.Via != "" || r.ClientFwd != "" {
		return true
	}
	a, err := netip.ParseAddr(r.ClientIP)
	return err == nil && !a.Unmap().IsLoopback() && !a.IsUnspecified()
}

// canonicalRemoteAgent maps historical or raw agent names recorded in
// usage.jsonl (such as "orca_desktop" or "orca_desktop/0.130.0") to
// their canonical magpie agent id so remote caller rows under the same
// device and key do not split into read-only duplicates.
func canonicalRemoteAgent(a string) string {
	if IsAgent(a) {
		return a
	}
	product, _, _ := strings.Cut(strings.TrimSpace(a), "/")
	if strings.EqualFold(product, "orca_desktop") {
		return "orca"
	}
	if id := AgentOf(a); id != "" && IsAgent(id) {
		return id
	}
	return a
}

// foldRemote counts blocks' calls from other computers into m.
func foldRemote(blocks []*rowChunk, m map[remoteKey]RemoteCaller) {
	self := ""
	visitBlocks(blocks, time.Time{}, func(r Record) {
		if !remoteRow(r) {
			return
		}
		label := DeviceLabel(r.Device)
		agent := canonicalRemoteAgent(r.Agent)
		rc := RemoteCaller{Via: r.Via, Addr: r.ClientIP, Fwd: r.ClientFwd, Agent: agent, KeyID: r.CallerKeyID, Label: label}
		rc.Computer = r.deviceComputer
		if rc.Computer == "" {
			if r.Via != "" && ValidComputer(r.ViaComputer) {
				rc.Computer = r.clientComputer("")
			} else if r.Via == "" && label != "" {
				if self == "" {
					self, _ = Computer()
				}
				rc.Computer = r.clientComputer(self)
			}
		}
		k := remoteKey{rc.device(), agent, r.CallerKeyID}
		if was, ok := m[k]; ok {
			rc = was
		}
		if !r.Time.Before(rc.Last) {
			rc.Last = r.Time
			// a key renamed since is said by its newest name
			rc.KeyName = r.CallerKeyName
			// the address another magpie or a proxy calls from now
			rc.Addr = r.ClientIP
			rc.Via, rc.Fwd, rc.Label = r.Via, r.ClientFwd, label
		} else if rc.Label == "" && label != "" {
			rc.Label = label
		}
		if !r.HandedOn {
			rc.Calls++
		}
		if r.Answered() && !r.HandedOn && r.Model != "" && !r.Time.Before(rc.modelAt) {
			rc.modelAt, rc.Model, rc.Provider = r.Time, r.Model, r.Provider
		}
		m[k] = rc
	})
}
