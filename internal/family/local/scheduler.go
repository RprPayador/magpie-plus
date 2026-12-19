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
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

type quotaSource func(string, time.Time) []provider.SubscriptionQuota

type SyncStatus struct {
	State    string `json:"state"`
	Sent     int64  `json:"sent,omitempty"`
	Interval int    `json:"intervalSeconds,omitempty"`
}

var latest struct {
	sync.Mutex
	client   family.Client
	status   SyncStatus
	interval int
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
	if !client.CanUpload() || latest.client != client {
		return SyncStatus{}
	}
	return latest.status
}

func record(client family.Client, state string) {
	latest.Lock()
	defer latest.Unlock()
	if latest.client != client {
		latest.client, latest.status, latest.interval = client, SyncStatus{}, 0
	}
	latest.status.State = state
	if state == "sent" {
		latest.status.Sent = time.Now().UnixMilli()
	}
}

func recordInterval(client family.Client, seconds int) {
	if seconds < 60 || seconds > 3600 {
		return
	}
	latest.Lock()
	defer latest.Unlock()
	if latest.client != client {
		latest.client, latest.status, latest.interval = client, SyncStatus{}, 0
	}
	latest.interval = seconds
	latest.status.Interval = seconds
}

func currentInterval() time.Duration {
	latest.Lock()
	defer latest.Unlock()
	if latest.interval >= 60 && latest.interval <= 3600 {
		return time.Duration(latest.interval) * time.Second
	}
	return 0
}

func clientVersion() string {
	var parts []string
	for _, field := range strings.FieldsFunc(Version, func(r rune) bool { return r < '0' || r > '9' }) {
		if field != "" && len(field) <= 6 {
			parts = append(parts, field)
		}
		if len(parts) == 3 {
			break
		}
	}
	if len(parts) != 3 {
		return "0.0.0"
	}
	return strings.Join(parts, ".")
}

func pollPolicy(ctx context.Context, client family.Client, state string) {
	policy, err := client.Policy(ctx, "magpie-plus", clientVersion(), state)
	if err != nil {
		return
	}
	recordInterval(client, policy.IntervalSeconds)
	if !policy.UploadAllowed {
		record(client, "view-only")
	}
}

func Sync(ctx context.Context) error {
	return syncUsage(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards, nil)
}

func RefreshAndSync(ctx context.Context) error {
	return syncUsage(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards, func(login string) {
		provider.RefreshUsage(ctx, "antigravity", login)
	})
}

func syncUsage(ctx context.Context, identity func() string, cards quotaSource, refresh func(string)) error {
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
	record(client, "syncing")
	if refresh != nil {
		login := identity()
		if !client.LocalPermit(login, time.Now()) {
			err = family.ErrDenied
		} else if _, err = client.Check(ctx, login, time.Now()); err == nil {
			if current, loadErr := family.Load(); loadErr != nil || current != client || login != identity() {
				err = family.ErrDenied
			} else {
				refresh(login)
			}
		}
	}
	if err == nil {
		err = send(ctx, client, time.Now(), identity, cards)
	}
	state := "offline"
	switch err {
	case nil:
		state = "sent"
	case family.ErrDenied:
		state = "identity"
	case ErrNoQuota:
		state = "quota"
	}
	record(client, state)
	pollPolicy(ctx, client, state)
	return err
}

func Run(ctx context.Context) {
	running.Add(1)
	defer running.Add(-1)
	run(ctx, provider.ActiveAgyLogin, provider.CachedAgyCards)
}

func run(ctx context.Context, identity func() string, cards quotaSource) {
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchDesktop(ctx, identity, wake)
	}()
	scheduleWith(ctx, wake, func() error { return syncUsage(ctx, identity, cards, nil) }, currentInterval)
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
		case ErrNoQuota:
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
	ids      []int
	observer sessions.AgyDesktopObserver
}

func (seen *activity) sample(ctx context.Context, root string, identity func() string, processes func(context.Context, bool, bool) ([]int, error)) bool {
	client, err := family.Load()
	if err != nil || !client.CanUpload() {
		*seen = activity{}
		return false
	}
	changed := client != seen.client
	if changed {
		*seen = activity{client: client}
	}
	now := time.Now()
	login := identity()
	matched := client.LocalPermit(login, now)
	changed = changed || matched && !seen.matched
	seen.matched = matched
	if !matched {
		seen.observer, seen.ids = sessions.AgyDesktopObserver{}, nil
		return changed
	}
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
