package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	familyupdate "github.com/RprPayador/magpie-plus/community-plugins/family-update"
)

const authorizationFile = "membership.dat"
const historyFile = "readings.dat"
const localPrefsFile = "preferences.json"

type localPrefs struct {
	AutoUpgrade *bool `json:"autoUpgrade,omitempty"`
}

func boolPtr(v bool) *bool {
	return &v
}

func (dirs paths) loadLocalPrefs() (localPrefs, error) {
	if dirs.data == "" {
		return localPrefs{}, os.ErrNotExist
	}
	raw, err := readFile(filepath.Join(dirs.data, localPrefsFile), 4096)
	if err != nil {
		return localPrefs{}, err
	}
	var prefs localPrefs
	if !decodeStorage(raw, &prefs) {
		return localPrefs{}, invalidStorage
	}
	return prefs, nil
}

// localAutoUpgradeEnabled reports whether silent background auto-upgrades are
// allowed by this machine's local user preference (default ON when unset).
func (dirs paths) localAutoUpgradeEnabled() bool {
	prefs, err := dirs.loadLocalPrefs()
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		// Fail-safe: if a local preferences file exists but is unreadable or
		// corrupted, avoid silently replacing the binary until rewritten cleanly.
		return false
	}
	return prefs.AutoUpgrade == nil || *prefs.AutoUpgrade
}

func (dirs paths) setLocalAutoUpgrade(enabled bool) error {
	if dirs.data == "" {
		return invalidStorage
	}
	if err := os.MkdirAll(dirs.data, 0700); err != nil {
		return invalidStorage
	}
	target := filepath.Join(dirs.data, localPrefsFile)
	if info, err := os.Lstat(target); err == nil {
		if !info.Mode().IsRegular() {
			return invalidStorage
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return invalidStorage
	}
	data, err := json.Marshal(localPrefs{AutoUpgrade: boolPtr(enabled)})
	if err != nil {
		return invalidStorage
	}
	return writeAtomic(target, data)
}

type localHistory struct {
	Binding           string
	Manual            []reading
	Desktop           evidence
	Sent              int64
	Interval          int64
	Update            string
	AvailableUpdate   string
	ManualTarget      bool
	ServerAutoUpgrade *bool
	State             string
}

func normalizeServerAutoUpgrade(v *bool) *bool {
	if v != nil && !*v {
		return boolPtr(false)
	}
	return nil
}

func detectAvailableUpdate(plan clientPolicy, currentVersion, pubKey string) string {
	if plan.Update != nil && pubKey != "" && plan.Update.Trusted(clientKind, currentVersion, pubKey) {
		return plan.Update.Version
	}
	if target := strings.TrimSpace(plan.TargetVersion); familyupdate.Newer(target, currentVersion) {
		return target
	}
	return ""
}

func shouldAutoInstall(serverAuto, manualTarget, localAuto bool) bool {
	return (serverAuto || manualTarget) && localAuto
}

type status struct {
	State             string   `json:"state"`
	Server            string   `json:"server,omitempty"`
	Until             int64    `json:"until,omitempty"`
	Scope             scope    `json:"scope"`
	Sent              int64    `json:"sent,omitempty"`
	Interval          int      `json:"intervalSeconds,omitempty"`
	Version           string   `json:"version,omitempty"`
	Update            string   `json:"update,omitempty"`
	AvailableUpdate   string   `json:"availableUpdate,omitempty"`
	ManualTarget      bool     `json:"manualTarget,omitempty"`
	AutoUpgrade       *bool    `json:"autoUpgrade,omitempty"`
	ServerAutoUpgrade *bool    `json:"serverAutoUpgrade,omitempty"`
	UpgradeResult     string   `json:"upgradeResult,omitempty"`
	Busy              bool     `json:"busy"`
	Desktop           bool     `json:"observing"`
	Windows           []window `json:"windows,omitempty"`
}

type action struct {
	Op          string `json:"op"`
	Invite      string `json:"invite"`
	Server      string `json:"server"`
	Consent     bool   `json:"consent"`
	History     bool   `json:"history"`
	AutoUpgrade *bool  `json:"autoUpgrade,omitempty"`
	Scope       scope  `json:"scope"`
	reply       chan status
}

type result struct {
	member            membership
	report            snapshot
	manual            []reading
	interval          time.Duration
	update            string
	availableUpdate   string
	manualTarget      bool
	serverAutoUpgrade *bool
	autoUpgrade       *bool
	upgradeResult     string
	policyChecked     bool
	manualUpgrade     bool
	err               error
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
		out.policyChecked = true
		out.interval = time.Duration(plan.IntervalSeconds) * time.Second
		serverAuto := plan.autoUpgradeAllowed()
		localAuto := dirs.localAutoUpgradeEnabled()
		out.serverAutoUpgrade = boolPtr(serverAuto)
		out.autoUpgrade = boolPtr(localAuto)
		if shouldAutoInstall(serverAuto, plan.ManualTarget, localAuto) {
			if plan.Update != nil && releasePublicKey != "" {
				out.update = "failed"
				if err := dirs.applyUpdate(ctx, member, *plan.Update); err == nil {
					out.update = plan.Update.Version
				} else if plan.ManualTarget {
					out.availableUpdate = detectAvailableUpdate(plan, version, releasePublicKey)
					out.manualTarget = out.availableUpdate != ""
				}
			}
		} else {
			out.availableUpdate = detectAvailableUpdate(plan, version, releasePublicKey)
			out.manualTarget = plan.ManualTarget && out.availableUpdate != ""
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

func (dirs paths) manualUpgrade(ctx context.Context, member membership, history localHistory) (out result) {
	out.manualUpgrade = true
	login := dirs.login()
	if err := dirs.guard(ctx, member, login); err != nil {
		out.err = err
		out.upgradeResult = err.Error()
		return
	}
	state := history.State
	if history.Update == "failed" {
		state = "update-failed"
	}
	plan, policyErr := member.policy(ctx, clientKind, version, state)
	if policyErr != nil {
		out.err = policyErr
		out.upgradeResult = policyErr.Error()
		return
	}
	out.policyChecked = true
	out.interval = time.Duration(plan.IntervalSeconds) * time.Second
	out.serverAutoUpgrade = boolPtr(plan.autoUpgradeAllowed())
	out.autoUpgrade = boolPtr(dirs.localAutoUpgradeEnabled())

	switch {
	case releasePublicKey == "":
		out.availableUpdate = detectAvailableUpdate(plan, version, "")
		out.manualTarget = plan.ManualTarget && out.availableUpdate != ""
		out.upgradeResult = "unsigned"
	case plan.Update == nil:
		out.availableUpdate = detectAvailableUpdate(plan, version, releasePublicKey)
		out.manualTarget = plan.ManualTarget && out.availableUpdate != ""
		if !plan.autoUpgradeAllowed() {
			out.upgradeResult = "server-disabled"
		} else {
			out.upgradeResult = "up-to-date"
		}
	case !familyupdate.Newer(plan.Update.Version, version):
		out.availableUpdate = ""
		out.manualTarget = false
		out.upgradeResult = "up-to-date"
	default:
		if err := dirs.applyUpdate(ctx, member, *plan.Update); err == nil {
			out.update = plan.Update.Version
			out.availableUpdate = ""
			out.manualTarget = false
			out.upgradeResult = "installed"
		} else {
			out.update = "failed"
			out.availableUpdate = detectAvailableUpdate(plan, version, releasePublicKey)
			out.manualTarget = plan.ManualTarget && out.availableUpdate != ""
			out.upgradeResult = "failed"
		}
	}
	return
}

type controller struct {
	dirs            paths
	status          status
	member          membership
	history         localHistory
	historyReadOnly bool
	watches         map[string]*desktopWatch
	next, saved     time.Time
	interval        time.Duration
	retry           time.Duration
	running         chan result
	cancel          context.CancelFunc
	prevState       string
	restart         bool
}

func (worker *controller) restore() {
	worker.historyReadOnly = false
	worker.status = status{
		State:       "off",
		Version:     version,
		AutoUpgrade: boolPtr(worker.dirs.localAutoUpgradeEnabled()),
	}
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
	err = worker.dirs.load(historyFile, &cached)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// First run: keep fresh empty history and allow persisting.
	case err != nil:
		// Existing readings.dat failed to decrypt or decode: preserve the on-disk
		// file until explicit stop() instead of silently overwriting it.
		worker.historyReadOnly = true
	case cached.Binding == worker.history.Binding:
		if cached.Desktop == nil {
			cached.Desktop = evidence{}
		}
		worker.history = cached
	case !isHex(cached.Binding, 64):
		// Unrecognized/corrupt binding: do not overwrite on-disk history.
		worker.historyReadOnly = true
	default:
		// Valid history from a different enrollment binding: start fresh for
		// the current member without leaking cross-member data.
	}
	worker.status = status{
		State:             "waiting",
		Server:            member.Server,
		Until:             member.Permit.Until,
		Scope:             member.Scope,
		Sent:              worker.history.Sent,
		Version:           version,
		Update:            worker.history.Update,
		AvailableUpdate:   worker.history.AvailableUpdate,
		ManualTarget:      worker.history.ManualTarget,
		AutoUpgrade:       boolPtr(worker.dirs.localAutoUpgradeEnabled()),
		ServerAutoUpgrade: boolPtr(worker.history.ServerAutoUpgrade == nil || *worker.history.ServerAutoUpgrade),
	}
	worker.interval = time.Duration(worker.history.Interval) * time.Second
	if worker.interval < time.Minute || worker.interval > time.Hour {
		worker.interval = 5 * time.Minute
	}
	worker.status.Interval = int(worker.interval / time.Second)
	if member.Scope == (scope{}) {
		worker.status.State = readOnly.Error()
	}
}

func (worker *controller) persist() {
	if worker.member.Upload == "" || worker.historyReadOnly {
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
	*worker = controller{
		dirs: worker.dirs,
		status: status{
			State:       reason,
			Version:     version,
			AutoUpgrade: boolPtr(worker.dirs.localAutoUpgradeEnabled()),
		},
	}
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
	worker.status.UpgradeResult = ""
	if input.Op == "upgrade" {
		worker.prevState = worker.status.State
	} else {
		worker.status.State = "syncing"
	}
	dirs, member, history := worker.dirs, worker.member, worker.history
	history.Desktop = maps.Clone(history.Desktop)
	go func() {
		switch input.Op {
		case "join":
			done <- dirs.join(job, input)
		case "upgrade":
			done <- dirs.manualUpgrade(job, member, history)
		default:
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
		if out.manualUpgrade {
			worker.status.UpgradeResult = "denied"
		}
		return
	}
	if out.interval >= time.Minute && out.interval <= time.Hour {
		worker.interval = out.interval
		worker.status.Interval = int(out.interval / time.Second)
	}
	if out.policyChecked {
		worker.history.ServerAutoUpgrade = normalizeServerAutoUpgrade(out.serverAutoUpgrade)
		worker.status.ServerAutoUpgrade = out.serverAutoUpgrade
		worker.status.AutoUpgrade = out.autoUpgrade
		worker.history.Update = out.update
		worker.status.Update = out.update
		worker.history.AvailableUpdate = out.availableUpdate
		worker.status.AvailableUpdate = out.availableUpdate
		worker.history.ManualTarget = out.manualTarget
		worker.status.ManualTarget = out.manualTarget
	}
	if out.manualUpgrade {
		worker.status.UpgradeResult = out.upgradeResult
		if out.err != nil && out.err != offline {
			worker.status.State = out.err.Error()
		} else if worker.prevState != "" {
			worker.status.State = worker.prevState
		}
		worker.prevState = ""
		worker.persist()
		worker.restart = out.upgradeResult == "installed"
		return
	}
	if len(out.manual) > 0 {
		worker.history.Manual = out.manual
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
			reply := worker.status
			switch input.Op {
			case "join", "sync", "refresh":
				worker.begin(ctx, input)
				reply = worker.status
			case "upgrade":
				if worker.running != nil {
					reply = worker.status
					reply.UpgradeResult = "busy"
				} else if worker.member.Upload == "" {
					reply = worker.status
					reply.UpgradeResult = "off"
				} else {
					worker.begin(ctx, input)
					reply = worker.status
				}
			case "set-auto-upgrade":
				if input.AutoUpgrade == nil {
					reply = worker.status
					reply.State = "invite"
				} else if err := worker.dirs.setLocalAutoUpgrade(*input.AutoUpgrade); err != nil {
					reply = worker.status
					reply.State = invalidStorage.Error()
					reply.AutoUpgrade = boolPtr(worker.dirs.localAutoUpgradeEnabled())
				} else {
					worker.status.AutoUpgrade = boolPtr(*input.AutoUpgrade)
					reply = worker.status
				}
			case "stop":
				if input.Consent {
					worker.stop("off")
				}
				reply = worker.status
			}
			input.reply <- reply
		}
	}
}
