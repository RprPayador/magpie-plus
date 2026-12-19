package usage

// Shared usage (#542): with WebDAV or S3 sync on, each computer puts the
// calls its Usage page lists on the server, a file a day, under an id of
// its own, and brings the others' down to usage-others beside usage.jsonl.
// The Usage page adds them to this computer's, each row saying which
// computer it was made on. What goes is what the ledger shows of a call —
// times, tokens, models, providers, status — never a request's content.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yetone/magpie/internal/edit"
	"github.com/yetone/magpie/internal/filelock"
	"github.com/yetone/magpie/internal/filememo"
	"github.com/yetone/magpie/internal/lastgood"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

// ThisComputer is the Filter.Computer of the calls made here.
const ThisComputer = "this"

// SharedDays is how many days of calls a computer keeps on the server.
const SharedDays = 90

// SharedDay is one computer's calls of one day, as it puts them on the server.
type SharedDay struct {
	Computer string       `json:"computer"`        // its id
	Owner    string       `json:"owner,omitempty"` // gateway that writes a client device shard
	Name     string       `json:"name"`            // what it is called, its host name
	Day      string       `json:"day"`             // 2006-01-02, the day where it is
	Calls    []SharedCall `json:"calls"`
	// Served are the rids of the calls its gateway served through a
	// plugin that lists its account's calls (auth.calls), the plugin's
	// own: a copy another computer read of the account's listing is
	// counted already, by this computer's own row (plugins#1835)
	Served []string `json:"served,omitempty"`
}

// SharedCall is a call as the ledger has it: Source "log" for one read from
// an agent's session file.
type SharedCall struct {
	Record
	Source string `json:"source,omitempty"`
}

func dir() string { return filepath.Dir(provider.Path()) }

// OthersDir is where the other computers' days are kept: one folder each.
func OthersDir() string { return filepath.Join(dir(), "usage-others") }

// computerFile is usage-computer.json.
type computerFile struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Computer is this computer's id and name, the id made the first time and
// kept in usage-computer.json, which no backup or sync carries.
func Computer() (id, name string) {
	p := filepath.Join(dir(), "usage-computer.json")
	c := readComputerFile(p)
	if !validID(c.ID) {
		c = createComputerFile(p)
	}
	name = c.Name
	if name == "" {
		name, _ = os.Hostname()
		name = strings.TrimSuffix(name, ".local")
	}
	if name == "" {
		name = c.ID
	}
	return c.ID, name
}

func readComputerFile(path string) computerFile {
	c, _ := filememo.Read("usage computer", path, func(b []byte) (computerFile, error) {
		var c computerFile
		err := json.Unmarshal(b, &c)
		return c, err
	})
	return c
}

func createComputerFile(path string) computerFile {
	unlock, held := filelock.Lock(path+".lock", time.Second)
	defer unlock()
	c := readComputerFile(path)
	if validID(c.ID) || !held {
		return c
	}
	b := make([]byte, 8)
	rand.Read(b)
	c.ID = hex.EncodeToString(b)
	// Preserve a malformed file before replacing the ID the sync used.
	j, err := json.Marshal(c)
	if err == nil && lastgood.KeepUnparsed(path, lastgood.Into[computerFile]) == nil && edit.WriteAtomic(path, j) == nil {
		return c
	}
	return computerFile{}
}

func validID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			return false
		}
	}
	return true
}

// ValidComputer is whether id can be another computer's id: a folder name
// and a file name's first part, nothing else.
func ValidComputer(id string) bool { return validID(id) }

// OwnDays are this computer's calls since the day of since, by day, as the
// Usage page lists them: a call another magpie passed on here is left to
// that computer, which counts it itself, and where the request archive
// keeps a call is this computer's own.
func OwnDays(since time.Time) map[string][]SharedCall {
	days, _ := OwnUsageDays(since)
	return days
}

// DeviceLabel is a printable client label of at most 64 bytes.
func DeviceLabel(v string) string {
	if len(v) > 64 || !utf8.ValidString(v) || strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return ""
	}
	return strings.TrimSpace(v)
}

// deviceComputerID scopes a client label to the gateway that owns its shards.
// Another gateway with a client of the same name has its own files to write.
func deviceComputerID(owner, label string) string {
	h := sha256.Sum256([]byte("device\x00" + owner + "\x00" + strings.ToLower(label)))
	return hex.EncodeToString(h[:16])
}

// DeviceComputerID is this gateway's stable ID for a client label.
func DeviceComputerID(name string) string {
	if name = DeviceLabel(name); name == "" {
		return ""
	}
	owner, _ := Computer()
	return deviceComputerID(owner, name)
}

// usageComputer identifies the row in filters without changing accounting ownership.
func (r Record) usageComputer() string {
	if r.Computer != "" {
		return r.Computer
	}
	return r.deviceComputer
}

func (r *Record) clientComputer(self string) string {
	if r.deviceComputer != "" {
		return r.deviceComputer
	}
	owner := self
	if r.Via != "" {
		if !ValidComputer(r.ViaComputer) {
			return ""
		}
		owner = r.ViaComputer
	}
	if label := DeviceLabel(r.Device); label != "" {
		return deviceComputerID(owner, label)
	}
	if owner != self {
		return owner
	}
	return ""
}

func (r *Row) OriginComputer() string {
	if r.forwarded != nil {
		if id := r.forwarded.usageComputer(); id != "" {
			return id
		}
	}
	return r.usageComputer()
}

// DeviceShared is one client device's calls, partitioned by local day.
type DeviceShared struct {
	Computer string
	Name     string
	Days     map[string][]SharedCall
}

// OwnDevices reports the labels of direct client devices seen by this gateway.
func OwnDevices() map[string]string {
	snapshot := readLogSnapshot()
	if len(snapshot.devices) == 0 {
		return nil
	}
	owner, _ := Computer()
	out := map[string]string{}
	for key, label := range snapshot.devices {
		if strings.HasPrefix(key, viaDevicePrefix) {
			continue
		}
		out[deviceComputerID(owner, label)] = label
	}
	return out
}

const viaDevicePrefix = "\x00via:"

func computerNames() map[string]string {
	names := sharedNames()
	for key, label := range readLogSnapshot().devices {
		if id, ok := strings.CutPrefix(key, viaDevicePrefix); ok && names[id] == "" {
			names[id] = label
		}
	}
	return names
}

// OwnDeviceDays returns the direct calls attributed to client devices.
func OwnDeviceDays(since time.Time) []DeviceShared {
	_, devices := OwnUsageDays(since)
	return devices
}

// OwnUsageDays partitions a single ledger snapshot into host and client days.
func OwnUsageDays(since time.Time) (map[string][]SharedCall, []DeviceShared) {
	reader := LogCalls
	if reader == nil {
		reader = sessions.Calls
	}
	rows, _, _, _ := ledgerWith(since, Filter{}, gatewayRecords(since.Add(-24*time.Hour)), reader(since))
	own := map[string][]SharedCall{}
	byID := map[string]*DeviceShared{}
	owner := ""
	for i := len(rows) - 1; i >= 0; i-- { // oldest first
		r := rows[i]
		if r.Via != "" {
			continue
		}
		days := own
		if label := DeviceLabel(r.Device); label != "" {
			if owner == "" {
				owner, _ = Computer()
			}
			id := deviceComputerID(owner, label)
			d := byID[id]
			if d == nil {
				d = &DeviceShared{Computer: id, Days: map[string][]SharedCall{}}
				byID[id] = d
			}
			d.Name = label
			days = d.Days
		}
		r.Archive, r.Computer, r.ClientIP, r.ClientFwd, r.Device = "", "", "", "", ""
		if len(r.Error) > 300 {
			r.Error = r.Error[:300]
		}
		day := r.Time.Local().Format(time.DateOnly)
		days[day] = append(days[day], SharedCall{Record: r.Record, Source: r.Source})
	}
	devices := make([]DeviceShared, 0, len(byID))
	for _, d := range byID {
		devices = append(devices, *d)
	}
	slices.SortFunc(devices, func(a, b DeviceShared) int { return strings.Compare(a.Computer, b.Computer) })
	return own, devices
}

// sharedFile is where another computer's day is kept here.
func sharedFile(computer, day string) string {
	return filepath.Join(OthersDir(), computer, day+".json")
}

// KeepShared keeps another computer's day here, over the one kept before,
// as it came: SettleShared, after the days a sync brought in, holds back
// the copies of a reported call counted elsewhere.
func KeepShared(d SharedDay) error {
	settleMu.Lock()
	defer settleMu.Unlock()
	if !validID(d.Computer) {
		return os.ErrInvalid
	}
	if _, err := time.Parse(time.DateOnly, d.Day); err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	f := sharedFile(d.Computer, d.Day)
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		return err
	}
	if err := edit.WriteAtomic(f, b); err != nil {
		return err
	}
	if d.Name != "" && d.Day >= latestDay(d.Computer) {
		edit.WriteAtomic(nameFile(d.Computer), []byte(d.Name))
	}
	return os.Chmod(f, 0o600)
}

// nameFile keeps what another computer is called, as its latest day says.
func nameFile(computer string) string { return filepath.Join(OthersDir(), computer, "name") }

func latestDay(computer string) string {
	days, _ := os.ReadDir(filepath.Join(OthersDir(), computer))
	last := ""
	for _, d := range days {
		if day, ok := strings.CutSuffix(d.Name(), ".json"); ok && day > last {
			last = day
		}
	}
	return last
}

// sharedNames are the other computers kept here, by id, and what each is called.
func sharedNames() map[string]string {
	out := OwnDevices()
	if out == nil {
		out = map[string]string{}
	}
	kept := SharedKept()
	if len(kept) == 0 {
		return out
	}
	self, _ := Computer()
	for _, k := range kept {
		c, _, _ := strings.Cut(k, "/")
		if c == self || out[c] != "" {
			continue
		}
		name, _ := os.ReadFile(nameFile(c))
		out[c] = strings.TrimSpace(string(name))
		if out[c] == "" {
			out[c] = c
		}
	}
	return out
}

// SharedKept are the other computers' days kept here, as "<id>/<day>".
func SharedKept() []string {
	var out []string
	cs, _ := os.ReadDir(OthersDir())
	for _, c := range cs {
		if !c.IsDir() {
			continue
		}
		days, _ := os.ReadDir(filepath.Join(OthersDir(), c.Name()))
		for _, d := range days {
			if day, ok := strings.CutSuffix(d.Name(), ".json"); ok {
				out = append(out, c.Name()+"/"+day)
			}
		}
	}
	slices.Sort(out)
	return out
}

// DropShared lets another computer's day go, and its folder with its last.
func DropShared(computer, day string) {
	if !validID(computer) {
		return
	}
	settleMu.Lock()
	defer settleMu.Unlock()
	os.Remove(sharedFile(computer, day))
	if latestDay(computer) == "" {
		os.Remove(nameFile(computer))
		os.Remove(filepath.Join(OthersDir(), computer))
	}
}

// DropAllShared lets every other computer's usage go: sync, or its sharing
// of usage, was turned off.
func DropAllShared() {
	settleMu.Lock()
	defer settleMu.Unlock()
	os.RemoveAll(OthersDir())
}

// sharedSource is one kept day, for the request page to read when it changed.
type sharedSource struct {
	path, computer, day string
	size                int64
	mod                 time.Time
}

// sharedSources are the days kept from day since on (all for zero), and
// whether any is kept at all, of any day; this computer's id is never among them.
func sharedSources(since time.Time) (out []sharedSource, some bool) {
	kept := SharedKept()
	if len(kept) == 0 {
		return nil, false
	}
	self, _ := Computer()
	from := ""
	// A day's calls began where it was a day, and since is the reader's
	// day, which can begin up to 26 hours from that computer's (UTC-12 and
	// UTC+14): two days before.
	if !since.IsZero() {
		from = since.AddDate(0, 0, -2).Format(time.DateOnly)
	}
	for _, k := range kept {
		c, day, _ := strings.Cut(k, "/")
		if c == self || !validID(c) {
			continue
		}
		some = true
		if day < from {
			continue
		}
		p := sharedFile(c, day)
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		out = append(out, sharedSource{path: p, computer: c, day: day, size: fi.Size(), mod: fi.ModTime()})
	}
	return out, some
}

func readShared(p string) (SharedDay, bool) {
	var d SharedDay
	b, err := os.ReadFile(p)
	if err != nil || json.Unmarshal(b, &d) != nil {
		return d, false
	}
	return d, true
}

func (d SharedDay) deviceOwner() string {
	label := DeviceLabel(d.Name)
	if label == "" || !ValidComputer(d.Owner) || deviceComputerID(d.Owner, label) != d.Computer {
		return ""
	}
	return d.Owner
}

// sharedRecords are the other computers' calls since since, each with its
// computer.
func sharedRecords(since time.Time) (calls []SharedCall) {
	srcs, _ := sharedSources(since)
	for _, s := range srcs {
		d, ok := readShared(s.path)
		if !ok {
			continue
		}
		for _, c := range d.Calls {
			if !since.IsZero() && c.Time.Before(since) {
				continue
			}
			c.Computer = s.computer
			c.shardOwner = d.deviceOwner()
			calls = append(calls, c)
		}
	}
	return calls
}
