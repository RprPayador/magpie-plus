package local

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/testenv"
)

func setupEnrolledFamilyForSchedulerTest(t *testing.T, logins ...string) {
	t.Helper()
	home := t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	var random [32]byte
	_, _ = rand.Read(random[:])
	view := hex.EncodeToString(random[:])
	sum := sha256.Sum256([]byte(view))
	viewHash := hex.EncodeToString(sum[:])

	var members []string
	for i := range logins {
		members = append(members, fmt.Sprintf(`{"name":"m%d"}`, i+1))
	}
	cfg := fmt.Sprintf(`[{"name":"home","members":[%s],"viewers":["%s"]}]`, strings.Join(members, ","), viewHash)
	service, err := family.NewServer([]byte(cfg), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(service)
	t.Cleanup(srv.Close)

	if err := os.WriteFile(filepath.Join(home, ".magpie-family.json"), []byte(`{"server":"`+srv.URL+`","view":"`+view+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, login := range logins {
		invite, err := service.Invite("home", fmt.Sprintf("m%d", i+1), login, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := family.Join(t.Context(), srv.URL, invite, login); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrcaPureTrailingSettlingAndMaxWaitCap(t *testing.T) {
	const login = "orca@example.invalid"
	setupEnrolledFamilyForSchedulerTest(t, login)

	orcaDir := filepath.Join(t.TempDir(), "Orca")
	slotRoot := filepath.Join(orcaDir, "agy-sessions")
	const slot = "0123456789abcdef0123456789abcdef"
	slotDir := filepath.Join(slotRoot, slot)
	convDir := filepath.Join(slotDir, "conversations")
	logDir := filepath.Join(slotDir, "log")
	if err := os.MkdirAll(convDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Second)
	seen := activity{
		nowFn: func() time.Time { return now },
		orcaPaths: func() ([]string, []string) {
			return []string{orcaDir}, []string{slotRoot}
		},
		orca: orcaObserver{
			settleDelay: 8 * time.Second,
			maxWait:     45 * time.Second,
		},
	}

	// Missing Antigravity Desktop root (pure Orca user).
	missingDesktop := filepath.Join(t.TempDir(), "nonexistent-antigravity")
	sample := func() bool {
		return seen.sample(t.Context(), missingDesktop, func() string { return login }, nil)
	}

	// Initial enrollment sample wakes once and initializes watermarks.
	if !sample() {
		t.Fatal("expected initial enrollment wake")
	}
	if sample() {
		t.Fatal("unexpected wake with no Orca activity")
	}

	// Single turn writes WAL, then goes quiet -> wakes once after 8s trailing settling.
	wal := filepath.Join(convDir, "turn.db-wal")
	if err := os.WriteFile(wal, []byte("chunk-1"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	if sample() {
		t.Fatal("woke immediately before trailing settling window")
	}

	// Still quiet at +3s and +6s after write -> no wake yet.
	now = now.Add(3 * time.Second)
	if sample() {
		t.Fatal("woke at 3s quiet (< 8s settleDelay)")
	}
	now = now.Add(3 * time.Second)
	if sample() {
		t.Fatal("woke at 6s quiet (< 8s settleDelay)")
	}

	// At +9s quiet (>= 8s settleDelay) -> wakes ONCE.
	now = now.Add(3 * time.Second)
	if !sample() {
		t.Fatal("missed trailing settling wake after 9s quiet")
	}
	// Subsequent quiet ticks do not re-wake.
	now = now.Add(3 * time.Second)
	if sample() {
		t.Fatal("repeated wake after settling already fired")
	}

	// Continuous high-frequency writes -> no sync storm, fires once at Max-Wait Cap (45s).
	wakes := 0
	for tick := 1; tick <= 16; tick++ {
		now = now.Add(3 * time.Second)
		payload := fmt.Sprintf("stream-chunk-%02d", tick)
		if err := os.WriteFile(wal, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(wal, now, now); err != nil {
			t.Fatal(err)
		}
		if sample() {
			wakes++
			if tick < 15 {
				t.Fatalf("unexpected early wake during continuous writes at tick %d (%ds)", tick, tick*3)
			}
		}
	}
	if wakes != 1 {
		t.Fatalf("continuous writes triggered %d wakes over 48s, want exactly 1 Max-Wait Cap wake", wakes)
	}
}

func TestOrcaMetaChangeImmediateIdentityRecheck(t *testing.T) {
	const loginA = "a@example.invalid"
	const loginB = "b@example.invalid"
	const privateLogin = "private@example.invalid"
	setupEnrolledFamilyForSchedulerTest(t, loginA, loginB)

	orcaDir := filepath.Join(t.TempDir(), "Orca")
	vaultPath := filepath.Join(orcaDir, "antigravity-accounts", "vault")
	hostPath := filepath.Join(orcaDir, "antigravity-profiles", "selected-host")
	if err := os.MkdirAll(filepath.Dir(vaultPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vaultPath, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath, []byte("h1"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Second)
	seen := activity{
		nowFn: func() time.Time { return now },
		orcaPaths: func() ([]string, []string) {
			return []string{orcaDir}, []string{filepath.Join(orcaDir, "agy-sessions")}
		},
	}

	active := loginA
	var idCalls atomic.Int32
	identity := func() string {
		idCalls.Add(1)
		return active
	}

	if !seen.sample(t.Context(), "", identity, nil) {
		t.Fatal("expected initial enrollment wake")
	}
	if seen.sample(t.Context(), "", identity, nil) {
		t.Fatal("unexpected wake without changes")
	}

	// Touch vault without switching account: identity is re-checked, no spurious wake.
	beforeCalls := idCalls.Load()
	now = now.Add(3 * time.Second)
	if err := os.WriteFile(vaultPath, []byte("v2-refresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(vaultPath, now, now); err != nil {
		t.Fatal(err)
	}
	if seen.sample(t.Context(), "", identity, nil) {
		t.Fatal("vault touch with unchanged account should not wake")
	}
	if idCalls.Load()-beforeCalls < 2 {
		t.Fatalf("expected immediate identity re-check on vault change, got %d calls", idCalls.Load()-beforeCalls)
	}

	// Update selected-host + switch to loginB -> immediate wake.
	now = now.Add(3 * time.Second)
	active = loginB
	if err := os.WriteFile(hostPath, []byte("h2-switched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(hostPath, now, now); err != nil {
		t.Fatal(err)
	}
	if !seen.sample(t.Context(), "", identity, nil) {
		t.Fatal("selected-host change with account switch did not wake immediately")
	}

	// Switch to unauthorized private account on vault change -> must not wake.
	now = now.Add(3 * time.Second)
	active = privateLogin
	if err := os.WriteFile(vaultPath, []byte("v3-private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(vaultPath, now, now); err != nil {
		t.Fatal(err)
	}
	if seen.sample(t.Context(), "", identity, nil) {
		t.Fatal("switch to unauthorized account should not wake")
	}
}

func TestOrcaObserverTopNAndBoundedWatermarks(t *testing.T) {
	slotRoot := filepath.Join(t.TempDir(), "agy-sessions")
	if err := os.MkdirAll(slotRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 28, 14, 0, 0, 0, time.UTC)

	// Create 40 valid 32-hex slots with distinct mtimes.
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("%032x", i)
		dir := filepath.Join(slotRoot, name)
		if err := os.MkdirAll(filepath.Join(dir, "log"), 0o700); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(dir, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	obs := orcaObserver{topN: 32, maxWatermarks: 256}
	candidates := obs.collectSlotCandidates([]string{slotRoot})
	if len(candidates) != 32 {
		t.Fatalf("collectSlotCandidates returned %d slots, want 32", len(candidates))
	}
	// Most recent slot (index 39) must be first; oldest (index 0) must be excluded.
	wantFirst := filepath.Join(slotRoot, fmt.Sprintf("%032x", 39))
	if candidates[0] != wantFirst {
		t.Fatalf("first candidate = %q, want %q", candidates[0], wantFirst)
	}
	excluded := filepath.Join(slotRoot, fmt.Sprintf("%032x", 0))
	if slices.Contains(candidates, excluded) {
		t.Fatalf("oldest slot %q should have been excluded by Top-N cap", excluded)
	}

	// Verify bounded watermark map eviction at capacity 256.
	obs.slotMarks = make(map[string]slotWatermark, 300)
	for i := 0; i < 300; i++ {
		obs.slotMarks[fmt.Sprintf("slot-%03d", i)] = slotWatermark{
			stamp:    fileStamp{modTime: int64(i), size: int64(i)},
			lastSeen: base.Add(time.Duration(i) * time.Second),
		}
	}
	obs.evictWatermarks()
	if len(obs.slotMarks) != 256 {
		t.Fatalf("after eviction len(slotMarks) = %d, want 256", len(obs.slotMarks))
	}
	if _, ok := obs.slotMarks["slot-000"]; ok {
		t.Fatal("oldest watermark slot-000 was not evicted")
	}
	if _, ok := obs.slotMarks["slot-299"]; !ok {
		t.Fatal("newest watermark slot-299 was unexpectedly evicted")
	}
}

func TestOrcaPathsOnCrossPlatform(t *testing.T) {
	t.Setenv("ORCA_USER_DATA_PATH", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")

	t.Run("darwin", func(t *testing.T) {
		userDirs, slotRoots := orcaPathsOn("darwin", "/Users/u", "", "")
		wantUser := filepath.Join("/Users/u", "Library", "Application Support", "Orca")
		wantRoot := filepath.Join(wantUser, "agy-sessions")
		if !slices.Contains(userDirs, wantUser) {
			t.Fatalf("darwin userDirs = %v, missing %q", userDirs, wantUser)
		}
		if !slices.Contains(slotRoots, wantRoot) {
			t.Fatalf("darwin slotRoots = %v, missing %q", slotRoots, wantRoot)
		}
		if slices.Contains(slotRoots, filepath.Join("/Users/u", ".gemini", "sessions")) {
			t.Fatalf("darwin slotRoots unexpectedly contains Windows sessions fallback: %v", slotRoots)
		}
	})

	t.Run("linux", func(t *testing.T) {
		userDirs, slotRoots := orcaPathsOn("linux", "/home/u", "", "/home/u/.config")
		wantUser := filepath.Join("/home/u", ".config", "orca")
		wantRoot := filepath.Join(wantUser, "agy-sessions")
		if !slices.Contains(userDirs, wantUser) {
			t.Fatalf("linux userDirs = %v, missing %q", userDirs, wantUser)
		}
		if !slices.Contains(slotRoots, wantRoot) {
			t.Fatalf("linux slotRoots = %v, missing %q", slotRoots, wantRoot)
		}
	})

	t.Run("windows includes gemini sessions fallback", func(t *testing.T) {
		_, slotRoots := orcaPathsOn("windows", `C:\Users\u`, `C:\Users\u\AppData\Roaming`, "")
		wantFallback := filepath.Join(`C:\Users\u`, ".gemini", "sessions")
		if !slices.Contains(slotRoots, wantFallback) {
			t.Fatalf("windows slotRoots = %v, missing %q", slotRoots, wantFallback)
		}
	})
}
