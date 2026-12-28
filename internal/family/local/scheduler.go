package local

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/settings"
)

const (
	autoRefreshMaxAge = 15 * time.Minute
	autoRefreshMinGap = 5 * time.Minute
)

var semverRe = lazyre.New(`(?:^|[^0-9A-Za-z])v?([0-9]{1,6})\.([0-9]{1,6})\.([0-9]{1,6})(?:$|[^0-9])`)

type quotaSource func(string, time.Time) []provider.SubscriptionQuota

type SyncStatus struct {
	State    string `json:"state"`
	Sent     int64  `json:"sent,omitempty"`
	Interval int    `json:"intervalSeconds,omitempty"`
}

var latest struct {
	sync.Mutex
	byUpload      map[string]SyncStatus
	lastRefreshAt map[string]time.Time
	lastKey       string
}

var syncing = make(chan struct{}, 1)
var running atomic.Int32
var enrollmentChanged = make(chan struct{}, 1)

// Version is set by the app so the family service can show the built-in
// Magpie Plus uploader's version. It never receives a member plugin update.
var Version = "0.0.0"

func Running() bool { return running.Load() > 0 }

func EnrollmentChanged() {
	select {
	case enrollmentChanged <- struct{}{}:
	default:
	}
}

func Status(client family.Client) SyncStatus {
	latest.Lock()
	defer latest.Unlock()
	if !client.CanUpload() || len(latest.byUpload) == 0 {
		return SyncStatus{}
	}
	slots := client.Slots()
	for _, slot := range slots {
		if slot.Upload == latest.lastKey {
			return latest.byUpload[slot.Upload]
		}
	}
	if len(slots) == 1 {
		return latest.byUpload[slots[0].Upload]
	}
	return SyncStatus{}
}

func StatusFor(client family.Client, login string) SyncStatus {
	if !client.CanUpload() {
		return SyncStatus{}
	}
	slot, ok := client.SlotForLogin(login)
	if !ok {
		if strings.TrimSpace(login) != "" {
			return SyncStatus{State: "identity"}
		}
		return SyncStatus{}
	}
	latest.Lock()
	defer latest.Unlock()
	return latest.byUpload[slot.Upload]
}

func SlotStatus(client family.Client, binding string) SyncStatus {
	if !client.CanUpload() || binding == "" {
		return SyncStatus{}
	}
	for _, slot := range client.Slots() {
		if slot.Binding == binding || slot.PermitHash() == binding {
			latest.Lock()
			st := latest.byUpload[slot.Upload]
			latest.Unlock()
			return st
		}
	}
	return SyncStatus{}
}

func recordSlot(upload, state string) {
	if upload == "" {
		return
	}
	latest.Lock()
	defer latest.Unlock()
	if latest.byUpload == nil {
		latest.byUpload = map[string]SyncStatus{}
	}
	st := latest.byUpload[upload]
	st.State = state
	if state == "sent" {
		st.Sent = time.Now().UnixMilli()
	}
	latest.byUpload[upload] = st
	latest.lastKey = upload
}

func recordSlotInterval(upload string, seconds int) {
	if upload == "" || seconds < 60 || seconds > 3600 {
		return
	}
	latest.Lock()
	defer latest.Unlock()
	if latest.byUpload == nil {
		latest.byUpload = map[string]SyncStatus{}
	}
	st := latest.byUpload[upload]
	st.Interval = seconds
	latest.byUpload[upload] = st
	latest.lastKey = upload
}

func currentInterval() time.Duration {
	latest.Lock()
	defer latest.Unlock()
	if latest.lastKey != "" {
		if sec := latest.byUpload[latest.lastKey].Interval; sec >= 60 && sec <= 3600 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}

func clientVersion() string {
	if m := semverRe.FindStringSubmatch(strings.TrimSpace(Version)); len(m) == 4 {
		return m[1] + "." + m[2] + "." + m[3]
	}
	return "0.0.0"
}

func canAutoRefresh(upload, login string, now time.Time) bool {
	if upload == "" {
		return false
	}
	latest.Lock()
	last, ok := latest.lastRefreshAt[upload]
	latest.Unlock()
	if ok && !last.After(now) && now.Sub(last) < autoRefreshMinGap {
		return false
	}
	if _, active := provider.AgyCooldownActive(login, autoRefreshMinGap, now); active {
		return false
	}
	return true
}

func noteAutoRefresh(upload, login string, now time.Time) {
	if upload == "" {
		return
	}
	latest.Lock()
	if latest.lastRefreshAt == nil {
		latest.lastRefreshAt = map[string]time.Time{}
	}
	latest.lastRefreshAt[upload] = now
	latest.Unlock()
	provider.NoteAgyRefresh(login, now)
}

func resetAutoRefreshForTest() {
	latest.Lock()
	latest.lastRefreshAt = nil
	latest.Unlock()
	provider.ResetAgyRefreshCoordinatorForTest()
}

func pollPolicy(ctx context.Context, client family.Client, login, upload, state string) {
	policy, err := client.PolicyFor(ctx, login, "magpie-plus", clientVersion(), state)
	if err != nil {
		return
	}
	recordSlotInterval(upload, policy.IntervalSeconds)
	if !policy.UploadAllowed {
		recordSlot(upload, "view-only")
	}
}

func Sync(ctx context.Context) error {
	return syncUsageWith(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards, nil, func(login string) {
		provider.RefreshUsage(ctx, "antigravity", login)
	})
}

func RefreshAndSync(ctx context.Context) error {
	return syncUsageWith(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards, func(login string) {
		provider.RefreshUsage(ctx, "antigravity", login)
	}, nil)
}

func syncUsage(ctx context.Context, identity func() string, cards quotaSource, refresh func(string)) error {
	return syncUsageWith(ctx, identity, cards, refresh, nil)
}

func syncUsageWith(ctx context.Context, identity func() string, cards quotaSource, forceRefresh, autoRefresh func(string)) error {
	select {
	case syncing <- struct{}{}:
		defer func() { <-syncing }()
	case <-ctx.Done():
		return ctx.Err()
	}
	client, err := family.Load()
	if err != nil || !client.CanUpload() {
		return family.ErrDenied
	}
	login := identity()
	slot, hasSlot := client.SlotForLogin(login)
	if strings.TrimSpace(login) == "" || (!hasSlot && !client.HasUnidentifiedLegacySlot()) {
		return family.ErrDenied
	}
	slotUpload := slot.Upload
	if slotUpload != "" {
		recordSlot(slotUpload, "syncing")
	}
	refreshFn := forceRefresh
	isAuto := false
	if refreshFn == nil && autoRefresh != nil && !settings.AccountDiscoveryOff() && settings.Shared().QuotaReads != "asked" {
		now := time.Now()
		if client.LocalPermit(login, now) && canAutoRefresh(slotUpload, login, now) {
			var since time.Time
			if from := slot.Permit.UsageFrom(); from > 0 {
				since = time.UnixMilli(from)
			}
			if cardsNeedAutoRefresh(cards(login, now), login, since, now, autoRefreshMaxAge) {
				refreshFn = autoRefresh
				isAuto = true
			}
		}
	}
	if refreshFn != nil {
		if !client.LocalPermit(login, time.Now()) {
			err = family.ErrDenied
		} else if _, err = client.Check(ctx, login, time.Now()); err == nil {
			current, loadErr := family.Load()
			curSlot, curOK := current.SlotForLogin(login)
			if loadErr != nil || !curOK || (slot.Upload != "" && (curSlot.Upload != slot.Upload || curSlot.PermitHash() != slot.PermitHash())) || login != identity() {
				err = family.ErrDenied
			} else {
				client = current
				slot = curSlot
				slotUpload = curSlot.Upload
				if isAuto {
					noteAutoRefresh(slotUpload, login, time.Now())
				}
				refreshFn(login)
			}
		}
	}
	if err == nil {
		err = send(ctx, client, time.Now(), identity, cards)
	}
	if reloaded, rErr := family.Load(); rErr == nil {
		if curSlot, ok := reloaded.SlotForLogin(login); ok {
			client = reloaded
			slotUpload = curSlot.Upload
		}
	}
	state := "offline"
	switch err {
	case nil:
		state = "sent"
	case family.ErrDenied:
		state = "identity"
	case ErrNoQuota, ErrPartialQuota:
		state = "quota"
	}
	if slotUpload != "" {
		recordSlot(slotUpload, state)
		pollPolicy(ctx, client, login, slotUpload, state)
	}
	return err
}

func Run(ctx context.Context) {
	running.Add(1)
	defer running.Add(-1)
	runWith(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards, func(login string) {
		provider.RefreshUsage(ctx, "antigravity", login)
	})
}

func run(ctx context.Context, identity func() string, cards quotaSource) {
	runWith(ctx, identity, cards, nil)
}

func runWith(ctx context.Context, identity func() string, cards quotaSource, autoRefresh func(string)) {
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchDesktop(ctx, identity, wake)
	}()
	scheduleWith(ctx, wake, func() error { return syncUsageWith(ctx, identity, cards, nil, autoRefresh) }, currentInterval)
	<-done
}

func schedule(ctx context.Context, wake <-chan struct{}, syncNow func() error) {
	scheduleWith(ctx, wake, syncNow, nil)
}

func scheduleWith(ctx context.Context, wake <-chan struct{}, syncNow func() error, interval func() time.Duration) {
	var retry time.Duration
	var next <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-next:
		}
		if ctx.Err() != nil {
			return
		}
		delay := 15 * time.Minute
		switch syncNow() {
		case ErrNoQuota, ErrPartialQuota:
			retry, delay = 0, time.Minute
		case nil:
			retry = 0
			if interval != nil {
				if configured := interval(); configured >= time.Minute && configured <= time.Hour {
					delay = configured
				}
			}
		case family.ErrDenied:
			retry = 0
		default:
			retry = min(5*time.Minute, max(15*time.Second, 2*retry))
			delay = retry
		}
		next = time.After(delay)
	}
}

type activity struct {
	client   family.Client
	matched  bool
	binding  string
	ids      []int
	observer sessions.AgyDesktopObserver
}

func (seen *activity) sample(ctx context.Context, root string, identity func() string, processes func(context.Context, bool, bool) ([]int, error)) bool {
	client, err := family.Load()
	if err != nil || !client.CanUpload() {
		if seen.matched && seen.observer.Flush() != nil {
			log.Print("family: cannot flush desktop usage evidence")
		}
		*seen = activity{}
		return false
	}
	changed := client != seen.client
	if changed {
		if seen.matched && seen.observer.Flush() != nil {
			log.Print("family: cannot flush desktop usage evidence")
		}
		*seen = activity{client: client}
	}
	now := time.Now()
	login := identity()
	binding := family.LoginBinding(login)
	matched := client.LocalPermit(login, now)
	switchedAccount := matched && (!seen.matched || seen.binding != binding)
	if switchedAccount && seen.matched {
		if seen.observer.Flush() != nil {
			log.Print("family: cannot flush desktop usage evidence")
		}
		seen.observer, seen.ids = sessions.AgyDesktopObserver{}, nil
	}
	changed = changed || switchedAccount
	if !matched {
		if seen.matched && seen.observer.Flush() != nil {
			log.Print("family: cannot flush desktop usage evidence")
		}
		seen.matched, seen.binding, seen.observer, seen.ids = false, "", sessions.AgyDesktopObserver{}, nil
		return changed
	}
	seen.matched = true
	seen.binding = binding
	err = seen.observer.Observe(root, now, func(owner string) bool {
		return strings.EqualFold(owner, login) && strings.EqualFold(identity(), login)
	})
	if err != nil {
		log.Print("family: cannot persist desktop usage evidence")
	}
	if processes != nil {
		ids, err := processes(ctx, sessions.Reads("antigravity"), sessions.Reads("agy"))
		if err == nil {
			if !slices.Equal(seen.ids, ids) {
				if seen.observer.Flush() != nil {
					log.Print("family: cannot flush desktop usage evidence")
				}
				changed = true
			}
			seen.ids = ids
		}
	}
	return changed
}

func watchDesktop(ctx context.Context, identity func() string, wake chan<- struct{}) {
	var root string
	if config, err := os.UserConfigDir(); err == nil && filepath.IsAbs(config) {
		root = filepath.Join(config, "Antigravity")
	}
	processes := provider.AgyProcessIDs
	if runtime.GOOS != "windows" {
		processes = nil
	}
	var seen activity
	defer func() {
		if seen.matched && seen.observer.Flush() != nil {
			log.Print("family: cannot flush desktop usage evidence")
		}
	}()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		if seen.sample(ctx, root, identity, processes) {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-enrollmentChanged:
		}
	}
}
