package davsync

import (
	"bytes"
	"compress/gzip"
	"context"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/backup"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/usage"
)

const (
	routingExt           = ".magpie-routing"
	routingSchemaVersion = 3
)

// routingEvery keeps Context/Routing and local Antigravity transcripts in sync
// on the 3-minute davsync tick even while usageEvery stays 15 minutes.
var routingEvery = 2 * time.Minute

type routingState struct {
	At     time.Time         `json:"at,omitzero"`
	Sent   map[string]string `json:"sent,omitempty"`
	Got    map[string]string `json:"got,omitempty"`
	Whole  bool              `json:"whole,omitempty"`
	Schema int               `json:"schema,omitempty"`
	Error  string            `json:"error,omitempty"`
}

func shareRouting(ctx context.Context, c Config, st *state, force bool) {
	if !c.Usage {
		st.Routing = nil
		for _, k := range gateway.SharedRoutingKept() {
			who, day, _ := strings.Cut(k, "/")
			gateway.DropSharedRouting(who, day)
		}
		return
	}
	rs := st.Routing
	if rs == nil {
		rs = &routingState{}
		st.Routing = rs
	}
	if !force && time.Since(rs.At) < routingEvery {
		return
	}
	r, err := newRemote(c)
	if err != nil {
		return
	}
	fs, ok := r.(files)
	if !ok {
		return
	}
	rs.Error = ""
	if err := shareRoutingWith(ctx, c, rs, fs); err != nil {
		rs.Error = err.Error()
		return
	}
	rs.At = time.Now()
}

func shareRoutingWith(ctx context.Context, c Config, rs *routingState, fs files) error {
	id, _ := usage.Computer()
	now := usage.Clock()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	first := today.AddDate(0, 0, 1-usage.SharedDays)
	from := first.Format(time.DateOnly)
	since := first
	if rs.Whole && rs.Schema == routingSchemaVersion {
		since = today.AddDate(0, 0, -1)
	}
	if rs.Sent == nil {
		rs.Sent = map[string]string{}
	}
	if rs.Got == nil {
		rs.Got = map[string]string{}
	}

	viaRespIDs, viaTimeAgents := collectViaKeys(since)
	ownDays := gateway.OwnRoutingDays(since, viaRespIDs, viaTimeAgents)

	for day, plain := range ownDays {
		if day < from {
			continue
		}
		h := sum(plain)
		if rs.Sent[day] == h {
			continue
		}
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write(plain)
		_ = w.Close()
		sealed, err := backup.SealData(z.Bytes(), c.Passphrase)
		if err != nil {
			return err
		}
		if err := fs.write(ctx, id+"-"+day+routingExt, sealed); err != nil {
			return err
		}
		rs.Sent[day] = h
	}
	for d := since; !d.After(today); d = d.AddDate(0, 0, 1) {
		day := d.Format(time.DateOnly)
		if day >= from && len(ownDays[day]) == 0 && rs.Sent[day] != "" {
			_ = fs.remove(ctx, id+"-"+day+routingExt)
			delete(rs.Sent, day)
		}
	}
	rs.Whole = true
	rs.Schema = routingSchemaVersion

	listed, err := fs.list(ctx)
	if err != nil {
		return err
	}
	ownDevs := usage.OwnDevices()
	there := map[string]bool{}
	for f, ver := range listed {
		who, day, ok := routingName(f)
		if !ok {
			continue
		}
		if who == id || ownDevs[who] != "" {
			if day < from {
				_ = fs.remove(ctx, f)
			}
			continue
		}
		if day < from {
			continue
		}
		there[who+"/"+day] = true
		if rs.Schema == routingSchemaVersion && ver != "" && rs.Got[f] == ver && keptRouting(who, day) {
			continue
		}
		plain, err := readSealed(ctx, fs, f, c.Passphrase)
		if err != nil {
			return err
		}
		if err := gateway.KeepSharedRouting(who, day, plain); err != nil {
			return err
		}
		rs.Got[f] = ver
	}
	for day := range rs.Sent {
		if day < from {
			delete(rs.Sent, day)
		}
	}
	for _, k := range gateway.SharedRoutingKept() {
		if !there[k] {
			who, day, _ := strings.Cut(k, "/")
			gateway.DropSharedRouting(who, day)
		}
	}
	for f := range rs.Got {
		if who, day, ok := routingName(f); !ok || !there[who+"/"+day] {
			delete(rs.Got, f)
		}
	}
	return nil
}

func collectViaKeys(since time.Time) (map[string]bool, map[string]bool) {
	viaIDs := map[string]bool{}
	viaTimeAgents := map[string]bool{}
	for _, recs := range usage.OwnDays(since) {
		for _, r := range recs {
			if r.Via == "" {
				continue
			}
			if r.ResponseID != "" {
				viaIDs[r.ResponseID] = true
			}
			if r.Agent != "" && !r.Time.IsZero() {
				k := r.Time.UTC().Truncate(time.Second).Format(time.RFC3339) + "\x00" + r.Agent
				viaTimeAgents[k] = true
			}
		}
	}
	return viaIDs, viaTimeAgents
}

func keptRouting(who, day string) bool {
	target := who + "/" + day
	for _, k := range gateway.SharedRoutingKept() {
		if k == target {
			return true
		}
	}
	return false
}

func routingName(f string) (who, day string, ok bool) {
	base, ok := strings.CutSuffix(f, routingExt)
	if !ok || len(base) < 12 {
		return "", "", false
	}
	who, day = base[:len(base)-11], base[len(base)-10:]
	if base[len(base)-11] != '-' || !usage.ValidComputer(who) {
		return "", "", false
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return "", "", false
	}
	return who, day, true
}
