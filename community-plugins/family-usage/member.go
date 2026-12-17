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
	Binding string
	Manual  []reading
	Desktop evidence
	Sent    int64
}

type status struct {
	State   string   `json:"state"`
	Server  string   `json:"server,omitempty"`
	Until   int64    `json:"until,omitempty"`
	Scope   scope    `json:"scope"`
	Sent    int64    `json:"sent,omitempty"`
	Busy    bool     `json:"busy"`
	Desktop bool     `json:"observing"`
	Windows []window `json:"windows,omitempty"`
}

type action struct {
	Op      string `json:"op"`
	Invite  string `json:"invite"`
	Server  string `json:"server"`
	Consent bool   `json:"consent"`
	Scope   scope  `json:"scope"`
	reply   chan status
}

type result struct {
	member membership
	report snapshot
	manual []reading
	err    error
}

func (dirs paths) join(ctx context.Context, input action) result {
	member, invite, err := parseInvite(input.Invite, input.Scope)
	if err != nil || !input.Consent || input.Server != member.Server || !dirs.enabled() {
		return result{err: invalidInvite}
	}
	login := dirs.login()
	if login == "" {
		return result{err: identityMissing}
	}
	if err := member.redeem(ctx, invite, login); err != nil {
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
	if refresh {
		out.manual = dirs.refresh(ctx, login, member.Permit)
		if len(out.manual) == 0 {
			out.err = refreshFailed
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
	}
	out.report, out.err = dirs.collect(ctx, member, login, history.Manual, history.Desktop, time.Now())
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
	watch       desktopWatch
	next, saved time.Time
	retry       time.Duration
	running     chan result
	cancel      context.CancelFunc
	quotaStamp  time.Time
	processes   []uint32
	pending     bool
}

func (worker *controller) restore() {
	worker.status.State = "off"
	var member membership
	err := worker.dirs.load(authorizationFile, &member)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || member.Scope == (scope{}) || !isHex(member.Upload, 64) {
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
}

func (worker *controller) persist() {
	if worker.member.Upload == "" {
		return
	}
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
	delay := 15 * time.Minute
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
			delay = time.Minute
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
	worker.next = time.Now().Add(delay)
	if worker.pending && worker.retry == 0 {
		worker.next = time.Now().Add(3 * time.Second)
	}
	worker.pending = false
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
		worker.watch = desktopWatch{}
		worker.processes = nil
		worker.status.State, worker.status.Desktop, worker.status.Windows = "identity", false, nil
		worker.next = time.Time{}
		return
	}
	wake := worker.status.State == "identity"
	if member.Scope.Desktop {
		added := worker.watch.sample(filepath.Join(worker.dirs.roaming, "Antigravity"), login, now, worker.history.Desktop)
		worker.status.Desktop = worker.watch.file != nil
		if added || len(worker.watch.pending) > 0 && now.Sub(worker.saved) >= 30*time.Second {
			worker.persist()
		}
		wake = wake || added
	}
	if info, err := os.Stat(filepath.Join(worker.dirs.config, "quotas.json")); err == nil {
		wake = wake || worker.quotaStamp != info.ModTime()
		worker.quotaStamp = info.ModTime()
	}
	if member.Scope.CLI || member.Scope.Desktop {
		wake = worker.activity(member.Scope) || wake
	}
	if worker.running != nil {
		worker.pending = worker.pending || wake
		return
	}
	if !now.Before(worker.next) || wake && worker.retry == 0 {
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
