//go:build windows

package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"time"
)

const authorizationFile = "membership.dat"
const historyFile = "readings.dat"

type localHistory struct {
	Binding  string
	Manual   []reading
	Desktop  evidence
	Sent     int64
	Interval int64
	Update   string
	State    string
}

type status struct {
	State    string   `json:"state"`
	Server   string   `json:"server,omitempty"`
	Until    int64    `json:"until,omitempty"`
	Scope    scope    `json:"scope"`
	Sent     int64    `json:"sent,omitempty"`
	Interval int      `json:"intervalSeconds,omitempty"`
	Version  string   `json:"version,omitempty"`
	Update   string   `json:"update,omitempty"`
	Busy     bool     `json:"busy"`
	Desktop  bool     `json:"observing"`
	Windows  []window `json:"windows,omitempty"`
}

type action struct {
	Op      string `json:"op"`
	Invite  string `json:"invite"`
	Server  string `json:"server"`
	Consent bool   `json:"consent"`
	History bool   `json:"history"`
	Scope   scope  `json:"scope"`
	reply   chan status
}

type result struct {
	member   membership
	report   snapshot
	manual   []reading
	interval time.Duration
	update   string
	err      error
}

func (dirs paths) join(ctx context.Context, input action) result {
	selected := input.Scope
	if selected == (scope{}) {
		selected = scope{CLI: true, Desktop: true, Gateway: true}
	}
	member, invite, err := parseInvite(input.Invite, selected)
	if err != nil || input.Server != member.Server || !dirs.enabled() {
		return result{err: invalidInvite}
	}
	login := dirs.login()
	if login == "" {
		return result{err: identityMissing}
	}
	if err := member.redeemHistory(ctx, invite, login, true); err != nil {
		return result{err: err}
	}
	if ctx.Err() != nil || !dirs.enabled() || dirs.login() != login {
		return result{err: identityMissing}
	}
	return result{member: member}
}

func (dirs paths) guard(ctx context.Context, member membership, login string) error {
	var current membership
	if ctx.Err() != nil || !dirs.enabled() || dirs.load(authorizationFile, &current) != nil || current != member {
		return invalidStorage
	}
	now := time.Now().UnixMilli()
	if now >= member.Permit.Until {
		return denied
	}
	if !member.Permit.matches(login, now) || dirs.login() != login {
		return identityMissing
	}
	return nil
}

func (dirs paths) sync(ctx context.Context, member membership, history localHistory, refresh bool) (out result) {
	login := dirs.login()
	if out.err = dirs.guard(ctx, member, login); out.err != nil {
		return
	}
	state := history.State
	if history.Update == "failed" {
		state = "update-failed"
	}
	plan, policyErr := member.policy(ctx, clientKind, version, state)
	if policyErr == nil {
		out.interval = time.Duration(plan.IntervalSeconds) * time.Second
		if plan.autoUpgradeAllowed() && plan.Update != nil && releasePublicKey != "" {
			out.update = "failed"
			if err := dirs.applyUpdate(ctx, member, *plan.Update); err == nil {
				out.update = plan.Update.Version
			}
		}
		if !plan.UploadAllowed {
			out.err = readOnly
			return
		}
	}
	if member.Scope == (scope{}) {
		if errors.Is(policyErr, denied) {
			_, policyErr = member.report(ctx)
		}
		if policyErr != nil {
			out.err = policyErr
			return
		}
		out.err = readOnly
		return
	}
	verify := func() error {
		if err := dirs.guard(ctx, member, login); err != nil {
			return err
		}
		if err := member.check(ctx); err != nil {
			return err
		}
		return dirs.guard(ctx, member, login)
	}
	if out.err = verify(); out.err != nil {
		return
	}
	collect := func() {
		out.report, out.err = dirs.collect(ctx, member, login, history.Manual, history.Desktop, time.Now())
	}
	if !refresh {
		collect()
	}
	if refresh || out.err == noQuota {
		out.manual = dirs.refresh(ctx, login, member.Permit)
		if len(out.manual) == 0 {
			if refresh {
				out.err = refreshFailed
			}
			return
		}
		for index, fresh := range out.manual {
			for _, prior := range history.Manual {
				if prior.Pool == fresh.Pool && prior.Reset == fresh.Reset && (prior.Recovered || prior.Used > fresh.Used+.005) {
					out.manual[index].Recovered = true
				}
			}
		}
		history.Manual = out.manual
		if out.err = dirs.guard(ctx, member, login); out.err != nil {
			return
		}
		collect()
	}
	if out.err != nil {
		return
	}
	if out.err = verify(); out.err != nil {
		return
	}
	for _, line := range out.report.Windows {
		if line.Reset <= time.Now().UnixMilli() {
			out.err = noQuota
			return
		}
	}
	out.err = member.post(ctx, "/v1/usage", member.Upload, &out.report, nil)
	return
}

type controller struct {
	dirs        paths
	status      status
	member      membership
	history     localHistory
	watches     map[string]*desktopWatch
	next, saved time.Time
	interval    time.Duration
	retry       time.Duration
	running     chan result
	cancel      context.CancelFunc
	restart     bool
}

func (worker *controller) restore() {
	worker.status.State = "off"
	var member membership
	err := worker.dirs.load(authorizationFile, &member)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || !isHex(member.Upload, 64) {
		worker.status.State = "storage"
		return
	}
	worker.member = member
	worker.history = localHistory{Binding: digest(member.Upload), Desktop: evidence{}}
	var cached localHistory
	if worker.dirs.load(historyFile, &cached) == nil && cached.Binding == worker.history.Binding && cached.Desktop != nil {
		worker.history = cached
	}
	worker.status = status{State: "waiting", Server: member.Server, Until: member.Permit.Until, Scope: member.Scope, Sent: worker.history.Sent}
	worker.interval = time.Duration(worker.history.Interval) * time.Second
	if worker.interval < time.Minute || worker.interval > time.Hour {
		worker.interval = 5 * time.Minute
	}
	worker.status.Interval = int(worker.interval / time.Second)
	worker.status.Version = version
	worker.status.Update = worker.history.Update
	if member.Scope == (scope{}) {
		worker.status.State = readOnly.Error()
	}
}

func (worker *controller) persist() {
	if worker.member.Upload == "" {
		return
	}
	worker.history.Interval = int64(worker.interval / time.Second)
	worker.history.State = worker.status.State
	if worker.dirs.save(historyFile, worker.history) != nil {
		worker.status.State = "storage"
	}
	worker.saved = time.Now()
}

func (worker *controller) stop(reason string) {
	if worker.cancel != nil {
		worker.cancel()
	}
	for _, name := range []string{authorizationFile, historyFile} {
		if err := os.Remove(filepath.Join(worker.dirs.data, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			reason = "storage"
		}
	}
	*worker = controller{dirs: worker.dirs, status: status{State: reason}}
}

func (worker *controller) begin(ctx context.Context, input action) {
	if worker.running != nil {
		return
	}
	joining := input.Op == "join"
	if joining != (worker.member.Upload == "") || joining && worker.status.State == "storage" {
		return
	}
	job, cancel := context.WithTimeout(ctx, 90*time.Second)
	done := make(chan result, 1)
	worker.running, worker.cancel = done, cancel
	worker.status.Busy = true
	worker.status.State = "syncing"
	dirs, member, history := worker.dirs, worker.member, worker.history
	history.Desktop = maps.Clone(history.Desktop)
	go func() {
		if joining {
			done <- dirs.join(job, input)
		} else {
			done <- dirs.sync(job, member, history, input.Op == "refresh")
		}
	}()
}

func (worker *controller) finish(ctx context.Context, out result) {
	worker.cancel()
	worker.running, worker.cancel = nil, nil
	worker.status.Busy = false
	if worker.member.Upload == "" {
		if out.err != nil {
			worker.status.State = out.err.Error()
			return
		}
		if !worker.dirs.enabled() || worker.dirs.save(authorizationFile, out.member) != nil {
			worker.status.State = "storage"
			return
		}
		worker.restore()
		worker.sample(ctx, time.Now())
		return
	}
	if out.err == denied {
		worker.stop("denied")
		return
	}
	if len(out.manual) > 0 {
		worker.history.Manual = out.manual
	}
	if out.interval >= time.Minute && out.interval <= time.Hour {
		worker.interval = out.interval
		worker.status.Interval = int(out.interval / time.Second)
	}
	if out.interval > 0 {
		worker.history.Update = out.update
		worker.status.Update = out.update
	}
	if worker.interval < time.Minute || worker.interval > time.Hour {
		worker.interval = 5 * time.Minute
	}
	delay := worker.interval
	if out.err != offline {
		worker.retry = 0
	}
	if out.err != nil {
		worker.status.State = out.err.Error()
		worker.status.Windows = nil
		switch out.err {
		case offline:
			worker.retry = min(5*time.Minute, max(15*time.Second, worker.retry*2))
			delay = worker.retry
		case noEvidence, noQuota, refreshFailed:
			delay = min(worker.interval, time.Minute)
		}
	} else {
		worker.status.State = "sent"
		worker.status.Sent = time.Now().UnixMilli()
		worker.history.Sent = worker.status.Sent
		for index := range out.report.Windows {
			out.report.Windows[index].Codes = nil
		}
		worker.status.Windows = out.report.Windows
	}
	worker.persist()
	worker.restart = out.update != "" && out.update != "failed"
	worker.next = time.Now().Add(delay)
}

func (worker *controller) sample(ctx context.Context, now time.Time) {
	member := worker.member
	if member.Upload == "" {
		return
	}
	if member.Permit.Until <= now.UnixMilli() {
		worker.stop("expired")
		return
	}
	var current membership
	if worker.dirs.load(authorizationFile, &current) != nil || current != member {
		if worker.cancel != nil {
			worker.cancel()
		}
		*worker = controller{dirs: worker.dirs, status: status{State: "storage"}}
		return
	}
	login := worker.dirs.login()
	if !member.Permit.matches(login, now.UnixMilli()) {
		if worker.cancel != nil {
			worker.cancel()
		}
		worker.watches = nil
		worker.status.State, worker.status.Desktop, worker.status.Windows = "identity", false, nil
		worker.next = time.Time{}
		return
	}
	if member.Scope == (scope{}) {
		worker.status.State = readOnly.Error()
		if worker.running == nil && !now.Before(worker.next) {
			worker.begin(ctx, action{Op: "sync"})
		}
		return
	}
	if member.Scope.Desktop && worker.status.State != readOnly.Error() {
		if worker.watches == nil {
			worker.watches = map[string]*desktopWatch{}
		}
		var added, observing, hasPending bool
		for _, src := range worker.dirs.desktopSources() {
			watch := worker.watches[src.root]
			if watch == nil {
				watch = &desktopWatch{}
				worker.watches[src.root] = watch
			}
			if watch.sample(src.root, login, now, worker.history.Desktop) {
				added = true
			}
			if watch.file != nil {
				observing = true
			}
			if len(watch.pending) > 0 {
				hasPending = true
			}
		}
		worker.status.Desktop = observing
		if added || hasPending && now.Sub(worker.saved) >= 30*time.Second {
			worker.persist()
		}
	}
	if worker.running != nil {
		return
	}
	if !now.Before(worker.next) {
		worker.begin(ctx, action{Op: "sync"})
	}
}

func (worker *controller) run(ctx context.Context, commands <-chan action) {
	worker.restore()
	defer worker.persist()
	ticks := time.NewTicker(3 * time.Second)
	defer ticks.Stop()
	worker.sample(ctx, time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks.C:
			if !worker.dirs.enabled() {
				return
			}
			worker.sample(ctx, now)
		case out := <-worker.running:
			worker.finish(ctx, out)
			if worker.restart {
				return
			}
		case input := <-commands:
			switch input.Op {
			case "join", "sync", "refresh":
				worker.begin(ctx, input)
			case "stop":
				if input.Consent {
					worker.stop("off")
				}
			}
			input.reply <- worker.status
		}
	}
}
