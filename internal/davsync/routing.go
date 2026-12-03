package davsync

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/usage"
)

const (
	routingExt   = ".magpie-routing"
	routingEvery = 2 * time.Minute
)

type routingState struct {
	At    time.Time         `json:"at,omitzero"`
	Retry time.Time         `json:"retry,omitzero"`
	Sent  map[string]string `json:"sent,omitempty"`
	Got   map[string]string `json:"got,omitempty"`
	Error string            `json:"error,omitempty"`
}

func dropSharedRouting() {
	for _, key := range gateway.SharedRoutingKept() {
		who, day, _ := strings.Cut(key, "/")
		gateway.DropSharedRouting(who, day)
	}
}

// routingNow runs between setup ticks. It uses the same lock and state key
// as setup sync, so an in-progress sync or config change can't lose state.
func routingNow(ctx context.Context) time.Duration {
	if c, ok := Load(); !ok || c.S3() || c.GitHub() || c.auto() == 0 || !c.Usage {
		return routingEvery
	}
	waiting, cancel := context.WithTimeout(ctx, wait)
	unlock, err := lock(waiting)
	cancel()
	if err != nil {
		return routingEvery
	}
	defer unlock()
	mu.Lock()
	defer mu.Unlock()
	c, ok := Load()
	if !ok || c.auto() == 0 || !c.Usage {
		return routingEvery
	}
	st := loadState()
	if st.Key != stateKey(c) {
		return routingEvery
	} // setup has yet to establish this server
	work, done := context.WithTimeout(ctx, routingEvery)
	defer done()
	if shareRouting(work, c, &st, false) {
		saveState(st)
	}
	if st.Routing == nil {
		return routingEvery
	}
	return max(time.Second, time.Until(st.Routing.Retry))
}

func shareRouting(ctx context.Context, c Config, st *state, force bool) bool {
	if !c.Usage || c.S3() || c.GitHub() {
		st.Routing = nil
		dropSharedRouting()
		return false
	}
	if st.Routing == nil {
		st.Routing = &routingState{}
	}
	r := st.Routing
	if !force && time.Now().Before(r.Retry) {
		return false
	}
	fs, ok := filesOf(c)
	if !ok {
		return false
	}
	r.Error = ""
	err := shareRoutingWith(ctx, c, r, fs)
	if err != nil {
		r.Error = err.Error()
	} else {
		r.At = time.Now()
	}
	r.Retry = time.Now().Add(backoffFrom(err, routingEvery, routingEvery))
	return true
}

func shareRoutingWith(ctx context.Context, c Config, r *routingState, fs files) error {
	id, _ := usage.Computer()
	if !usage.ValidComputer(id) {
		return errors.New("cannot establish this computer's routing identity")
	}
	now := usage.Clock().Local()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	since := today.AddDate(0, 0, 1-gateway.RoutingSharedDays)
	from := since.Format(time.DateOnly)
	if !r.At.IsZero() {
		since = today.AddDate(0, 0, -1)
	}
	if r.Sent == nil {
		r.Sent = map[string]string{}
	}
	if r.Got == nil {
		r.Got = map[string]string{}
	}
	listed, err := fs.list(ctx)
	if err != nil {
		return err
	}
	ids, legacy := collectViaKeys(since)
	own := gateway.OwnRoutingDays(since, ids, legacy)
	scanned, through := since.Format(time.DateOnly), today.Format(time.DateOnly)
	empty := func(day string) bool {
		return day >= scanned && day <= through && len(own[day]) == 0 && r.Sent[day] != ""
	}
	for day, plain := range own {
		f := id + "-" + day + routingExt
		h := sum(plain)
		if _, exists := listed[f]; exists && r.Sent[day] == h {
			continue
		}
		if err := writeSealed(ctx, fs, c.Passphrase, f, plain, true); err != nil {
			return err
		}
		r.Sent[day] = h
	}
	kept := map[string]bool{}
	for _, key := range gateway.SharedRoutingKept() {
		kept[key] = true
	}
	there := map[string]bool{}
	for f, version := range listed {
		who, day, ok := dailyName(f, routingExt)
		if !ok {
			continue
		}
		if who == id {
			if day < from || empty(day) {
				if err := fs.remove(ctx, f); err != nil {
					return err
				}
				delete(r.Sent, day)
			}
			continue
		}
		if day < from {
			continue
		}
		key := who + "/" + day
		there[key] = true
		if version != "" && r.Got[f] == version && kept[key] {
			continue
		}
		plain, err := readSealed(ctx, fs, f, c.Passphrase)
		if err != nil {
			return err
		}
		if err := gateway.WriteSharedRouting(who, day, plain); err != nil {
			return err
		}
		r.Got[f] = version
	}
	for key := range kept {
		if !there[key] {
			who, day, _ := strings.Cut(key, "/")
			gateway.DropSharedRouting(who, day)
		}
	}
	for f := range r.Got {
		if _, ok := listed[f]; !ok {
			delete(r.Got, f)
		}
	}
	for day := range r.Sent {
		if day < from || empty(day) {
			delete(r.Sent, day)
		}
	}
	return nil
}

func collectViaKeys(since time.Time) (map[string]bool, map[string]bool) {
	ids, legacy := map[string]bool{}, map[string]bool{}
	usage.Visit(since, func(r usage.Record) {
		if r.Via == "" {
			return
		}
		switch {
		case r.RouteID != 0:
			ids[strconv.FormatInt(r.RouteID, 10)] = true
		case r.ResponseID != "":
			ids["response:"+r.ResponseID] = true
		case r.Agent != "":
			legacy[gateway.RoutingViaKey(r.Time, r.Agent)] = true
		}
	})
	return ids, legacy
}
