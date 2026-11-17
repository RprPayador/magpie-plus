package gateway

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

func TestOwnRoutingDaysFiltersViaAndSharedFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	_ = provider.Path()

	day := time.Now().Local().Format(dayForm)
	if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ts := now.Format(time.RFC3339)

	ownLines := `{"id":101,"time":"` + ts + `","agent":"Operit","model":"m","done":true,"status":200,"responseId":"r-own"}` + "\n" +
		`{"id":102,"time":"` + ts + `","agent":"Operit","model":"m","done":true,"status":200,"responseId":"r-via"}` + "\n"
	if err := os.WriteFile(filepath.Join(HistoryDir(), day+".jsonl"), []byte(ownLines), 0o600); err != nil {
		t.Fatal(err)
	}
	sharedLine := `{"id":201,"time":"` + ts + `","agent":"codex","model":"m","done":true,"status":200}` + "\n"
	if err := KeepSharedRouting("abcdef0123456789", day, []byte(sharedLine)); err != nil {
		t.Fatal(err)
	}

	got := OwnRoutingDays(now, map[string]bool{"r-via": true}, map[string]bool{})
	raw := string(got[day])
	if !containsAll(raw, `"id":101`) || containsAny(raw, `"id":102`, `"id":201`) {
		t.Fatalf("unexpected OwnRoutingDays output: %s", raw)
	}

	_, hist, _ := History(day)
	if len(hist) < 2 {
		t.Fatalf("expected History to merge own + shared files, got %d routes", len(hist))
	}
	kept := SharedRoutingKept()
	if len(kept) != 1 || kept[0] != "abcdef0123456789/"+day {
		t.Fatalf("SharedRoutingKept=%v", kept)
	}
	DropSharedRouting("abcdef0123456789", day)
	if len(SharedRoutingKept()) != 0 {
		t.Fatalf("expected shared routing file removed")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !bytesContains(s, sub) {
			return false
		}
	}
	return true
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if bytesContains(s, sub) {
			return true
		}
	}
	return false
}

func bytesContains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && stringIndex(s, sub) >= 0)
}

func stringIndex(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
