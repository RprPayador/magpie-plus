package provider

// The last allowance each account reported, kept on disk, so a vendor
// turning the usage endpoint away for a while (Anthropic's 429s) or not
// answering shows what was last read, not an error — across restarts too.
// A reading that comes back replaces it at once.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/lazyre"
)

const lastQuotasSettled = 2 * time.Second

var lastQuotas = lastQuotasT{
	fl: filelock.Mutex{Path: func() string { return lastQuotasPath() + ".lock" }},
}

type lastQuotasT struct {
	fl     filelock.Mutex
	m      map[string]lastQuota // provider/user
	loaded bool
	path   string
	mod    time.Time
	size   int64
	raw    []byte // kept while mod is within lastQuotasSettled for coarse FS clocks
}

func (c *lastQuotasT) Lock() {
	if c.fl.Path == nil {
		c.fl.Path = func() string { return lastQuotasPath() + ".lock" }
	}
	c.fl.Lock()
}

func (c *lastQuotasT) Unlock() {
	c.fl.Unlock()
}

type lastQuota struct {
	At time.Time         `json:"at"`
	Q  SubscriptionQuota `json:"quota"`
	// what the windows' json leaves out, for routing
	Spans []lastWindow `json:"spans,omitempty"`
}

// effectiveAt returns the effective sampling timestamp of a persisted quota
// entry: Q.ReadAt when present and non-zero, falling back to At for legacy
// entries that lack ReadAt.
func (e lastQuota) effectiveAt() time.Time {
	if e.Q.ReadAt != nil && !e.Q.ReadAt.IsZero() {
		return *e.Q.ReadAt
	}
	return e.At
}

type lastWindow struct {
	Span  time.Duration `json:"span,omitempty"`
	Model string        `json:"model,omitempty"`
	Aside bool          `json:"aside,omitempty"`
	// the models a plugin's window counts, or those it doesn't: agy-cli's
	// pools ("Claude & GPT"), so one is kept and read back as it was told
	Models    []string `json:"models,omitempty"`
	NotModels []string `json:"notModels,omitempty"`
}

func lastQuotasPath() string { return filepath.Join(filepath.Dir(Path()), "quotas.json") }

// passing is an error that says nothing about the account: the vendor
// rate limiting, failing or out of reach, or a Claude account's usage not
// read this time (errClaudeNotAsked, errClaudeSaved), or one a setup-token
// can't read at all (errClaudeSetupToken). A sign-in gone bad
// is not one. agy-cli reads its quota through agy alone and says three of
// its own: agy isn't run while its sign-in is due to be renewed (an hour
// after agy last ran), agy is still reading past magpie's wait, and agy's
// read ran out of time and is asked again (usage.mjs's DUE_FOR_RENEWAL,
// STILL_READING and its timeouts). Its quota showed nothing at all an
// hour after a chat (punk2sang on X). A connection the path dropped is
// out of reach in Go's words too: "server closed idle connection" (one
// closed as it was dialled, before the request went out), a broken pipe,
// "transport connection broken".
var passing = lazyre.New(`(?i)ClinePass limits couldn't be read|is due to be renewed|is still reading|asked again in a minute|not read yet|a setup-token can't read|doesn't read a saved account|rate.?limit|too many requests|429|internal server error|bad gateway|service unavailable|gateway timeout|deadline exceeded|timeout|timed out|connection (refused|reset)|server closed idle connection|broken pipe|transport connection broken|no such host|network is unreachable|EOF|asks again|fetch failed|unable to connect|ECONN[A-Z]+|ENOTFOUND|EAI_AGAIN|socket hang up|HTTP 5\d\d`)

// keyTag names a key's card among the last readings, by what it is (a
// plan's windows, a balance) and a digest of the key, never the key: a
// key's card has no user to go by.
func keyTag(kind, key string) string {
	sum := sha256.Sum256([]byte(key))
	return kind + " " + hex.EncodeToString(sum[:8])
}

// isAgyQuotaProvider reports whether provider belongs to the Antigravity quota
// family whose readings are synchronized across processes via quotas.json.
func isAgyQuotaProvider(provider string) bool {
	switch provider {
	case "antigravity", "agy-cli", "agy-cli-plugin":
		return true
	default:
		return false
	}
}

// keepLast is q, or the last reading of its account when q failed in
// passing; a good reading is kept for next time.
func keepLast(q SubscriptionQuota, user string) SubscriptionQuota {
	if user == "" {
		user = q.User
	}
	if user == "" || q.Provider == "" {
		return q
	}
	key := q.Provider + "/" + strings.ToLower(user)
	c := &lastQuotas
	c.Lock()
	defer c.Unlock()
	c.load()
	if q.Error == "" {
		if existing, hasExisting := c.m[key]; hasExisting {
			if q.readSeq != 0 && existing.Q.readSeq > q.readSeq {
				kept := existing.Q
				kept.Name, kept.Icon, kept.User = q.Name, q.Icon, q.User
				return kept
			}
			if isAgyQuotaProvider(q.Provider) &&
				q.ReadAt != nil && !q.ReadAt.IsZero() &&
				existing.Q.ReadAt != nil && !existing.Q.ReadAt.IsZero() &&
				!q.ReadAt.After(*existing.Q.ReadAt) {
				kept := existing.Q
				kept.Name, kept.Icon, kept.User = q.Name, q.Icon, q.User
				return kept
			}
		}
		if len(q.Windows) == 0 && q.Balance == "" {
			return q
		}
		at := time.Now()
		if isAgyQuotaProvider(q.Provider) && q.ReadAt != nil && !q.ReadAt.IsZero() {
			at = *q.ReadAt
		}
		e := lastQuota{At: at, Q: q}
		for _, w := range q.Windows {
			if w.matches != nil && w.models == nil && w.notModels == nil {
				return q // a pool that can't be written down isn't kept
			}
			e.Spans = append(e.Spans, lastWindow{w.Span, w.Model, w.Aside, w.models, w.notModels})
		}
		e.Q.Error = ""
		e.Q.AsOf = nil
		e.Q.ReadDeferred = false
		e.Q.ReadError = ""
		// a stand-in for a failed reading shows no plugin card actions:
		// the plugin names them again on its next reading
		e.Q.Actions = nil
		if c.m == nil {
			c.m = map[string]lastQuota{}
		}
		c.m[key] = e
		c.saveLocked()
		return q
	}
	if q.Provider == "claude" && claudeDenied(q.Error) {
		return q
	}
	claudeUnavailable := q.Provider == "claude" && claudeUsageUnknown.MatchString(q.Error)
	if !claudeUnavailable && !passing.MatchString(q.Error) {
		return q
	}
	read := c.reading
	if claudeUnavailable {
		read = c.reported // keep the reported values, even after their reset
	}
	out, ok := read(key)
	if !ok {
		return q
	}
	out.ReadDeferred = readDeferred(q.Error)
	if !out.ReadDeferred {
		out.ReadError = q.Error
	}
	out.Name, out.Icon, out.User = q.Name, q.Icon, q.User
	if out.Name == "" {
		out.Name, out.Icon = c.m[key].Q.Name, c.m[key].Q.Icon
	}
	return out
}

// saveLocked persists c.m atomically to quotas.json. Called with c held.
func (c *lastQuotasT) saveLocked() bool {
	b, err := json.Marshal(c.m)
	if err != nil {
		return false
	}
	path := lastQuotasPath()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if writeFileAtomic(path, b) != nil {
		return false
	}
	c.path = path
	if info, err := os.Stat(path); err == nil {
		c.mod = info.ModTime()
		c.size = info.Size()
		if time.Since(c.mod) < lastQuotasSettled {
			c.raw = b
		} else {
			c.raw = nil
		}
	}
	return true
}

// recordQuotaMonotonic persists q under key in quotas.json only if readAt is
// not older than the existing persisted reading. Protected by quotas.json.lock.
func recordQuotaMonotonic(key string, q SubscriptionQuota, readAt time.Time) bool {
	if key == "" || len(q.Windows) == 0 || readAt.IsZero() {
		return false
	}
	c := &lastQuotas
	c.Lock()
	defer c.Unlock()
	c.load()
	if existing, ok := c.m[key]; ok {
		if existing.effectiveAt().After(readAt) {
			return false
		}
	}
	e := lastQuota{At: readAt, Q: q}
	for _, w := range q.Windows {
		if w.matches != nil && w.models == nil && w.notModels == nil {
			return false
		}
		e.Spans = append(e.Spans, lastWindow{w.Span, w.Model, w.Aside, w.models, w.notModels})
	}
	e.Q.Error = ""
	e.Q.AsOf = nil
	e.Q.ReadDeferred = false
	e.Q.ReadError = ""
	e.Q.Actions = nil
	if c.m == nil {
		c.m = map[string]lastQuota{}
	}
	c.m[key] = e
	return c.saveLocked()
}

// hadReading is whether a good reading of provider's account (or key
// tag) user is kept: the account or key was read with windows or a
// balance before.
func hadReading(provider, user string) bool {
	if provider == "" || user == "" {
		return false
	}
	c := &lastQuotas
	c.Lock()
	defer c.Unlock()
	c.load()
	_, ok := c.m[provider+"/"+strings.ToLower(user)]
	return ok
}

// readDeferred is whether err says no read was made this time (allowances
// read only when asked, agy-cli's and agy-tui's alike, a Claude account's
// /usage not run) rather than a read that failed. A read held back by
// holdUnasked fails inside the vendor's HTTP call, so its error carries
// errNotAsked wrapped: "Get \"https://…\": not read yet: …".
func readDeferred(err string) bool {
	for _, e := range []error{errNotAsked, errClaudeNotAsked, errClaudeSaved, errLeftAlone, errAgyNotAsked, errAgyTUINotAsked} {
		if strings.Contains(err, e.Error()) {
			return true
		}
	}
	return false
}

// lastQuotaNewer reports whether cand represents a strictly newer reading than
// cur, comparing effective sampling time (ReadAt when present, else At) first
// and breaking ties by At.
func lastQuotaNewer(cand, cur lastQuota) bool {
	candEff, curEff := cand.effectiveAt(), cur.effectiveAt()
	if candEff.After(curEff) {
		return true
	}
	if curEff.After(candEff) {
		return false
	}
	return cand.At.After(cur.At)
}

// load reads the last readings from disk on first use and reloads whenever
// quotas.json changes on disk (e.g. written by another magpie process),
// merging strictly newer per-account entries without dropping newer in-memory
// readings or wiping state on transient read/parse errors. Called with c held.
func (c *lastQuotasT) load() {
	path := lastQuotasPath()
	info, statErr := os.Stat(path)
	if !c.loaded {
		c.loaded = true
		c.path = path
		c.mod = time.Time{}
		c.size = 0
		c.raw = nil
		if statErr != nil {
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var disk map[string]lastQuota
		if json.Unmarshal(b, &disk) != nil {
			return
		}
		c.m = disk
		c.mod = info.ModTime()
		c.size = info.Size()
		if time.Since(c.mod) < lastQuotasSettled {
			c.raw = b
		}
		return
	}
	if statErr != nil {
		return
	}
	var b []byte
	if c.path == path && info.ModTime().Equal(c.mod) && info.Size() == c.size {
		if c.raw == nil {
			return
		}
		if time.Since(info.ModTime()) >= lastQuotasSettled {
			c.raw = nil
			return
		}
		var err error
		b, err = os.ReadFile(path)
		if err != nil || bytes.Equal(b, c.raw) {
			return
		}
	} else {
		var err error
		b, err = os.ReadFile(path)
		if err != nil {
			return
		}
	}
	var disk map[string]lastQuota
	if json.Unmarshal(b, &disk) != nil {
		return
	}
	c.path = path
	c.mod = info.ModTime()
	c.size = info.Size()
	if time.Since(c.mod) < lastQuotasSettled {
		c.raw = b
	} else {
		c.raw = nil
	}
	if c.m == nil {
		c.m = disk
		return
	}
	for k, de := range disk {
		if me, ok := c.m[k]; !ok || lastQuotaNewer(de, me) {
			c.m[k] = de
		}
	}
}

// reading is the last reading kept under key, its windows as they stand
// now. Called with c held.
func (c *lastQuotasT) reading(key string) (SubscriptionQuota, bool) {
	out, ok := c.reported(key)
	if ok {
		now := time.Now()
		if holdEnded(out, time.Time{}, now) {
			out.Held = false
		}
		out.Windows = elapsed(out.Windows, *out.AsOf, now)
	}
	return out, ok
}

// holdEnded is whether q's hold, read at read, is over at now: one that
// came with a window used up ends when that window starts again. One with
// no window used up stands till a fresh read. A kept reading, on disk
// (reading) or in memory (loginUsageEntry.asOf), says nothing of a window
// that started again since it was read. A zero read is the reading as the
// vendor gave it, every window as it was then.
func holdEnded(q SubscriptionQuota, read, now time.Time) bool {
	return q.Held && usedUp(q, read) && !usedUp(q, now)
}

// reported is the dated snapshot, without treating a passed reset as a
// newly read zero. Called with c held.
func (c *lastQuotasT) reported(key string) (SubscriptionQuota, bool) {
	e, ok := c.m[key]
	if !ok {
		return SubscriptionQuota{}, false
	}
	out := e.Q
	out.Windows = make([]QuotaWindow, len(e.Q.Windows))
	copy(out.Windows, e.Q.Windows)
	for i := range out.Windows {
		if i < len(e.Spans) {
			sp := e.Spans[i]
			out.Windows[i].Span, out.Windows[i].Model, out.Windows[i].Aside = sp.Span, sp.Model, sp.Aside
			out.Windows[i].matches, out.Windows[i].models, out.Windows[i].notModels = windowMatches(sp.Models, sp.NotModels)
		}
	}
	at := e.effectiveAt()
	out.AsOf = &at
	return out, true
}

// lastAllowances is each of an agent's accounts' allowance as it last
// read, kept on disk: what routing goes by while the first reading since
// magpie started is still out, rather than by none — with none, every
// account counts as unused and the first in order went first, until the
// reading came back and put another first, taking conversations off the
// account that had them cached (vincentzhang on Discord).
func lastAllowances(agent string) map[string]Allowance {
	logins, ok := usageLogins(agent)
	if !ok {
		return nil
	}
	now := time.Now()
	out := map[string]Allowance{}
	c := &lastQuotas
	c.Lock()
	defer c.Unlock()
	c.load()
	for _, l := range logins {
		q, ok := c.reading(loginProvider(l) + "/" + strings.ToLower(l.User))
		if !ok || len(q.Windows) == 0 {
			continue
		}
		if a, ok := routedAllowance(agent, l.User, q, now); ok {
			out[l.User] = a
		}
	}
	return out
}
