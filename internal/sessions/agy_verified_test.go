package sessions

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestFamilyDesktopSwitch(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	const member = "member@example.invalid"
	const private = "other@example.invalid"
	const active = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=true"
	const logout = "auth_status_telemetry.go:58] [auth-status] rpc=has_auth_token has_token=false"
	const direct = "http_helpers.go:816] URL: https://cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: tid ResponseID: "
	base := time.Date(2026, 12, 31, 23, 59, 55, 0, time.Local)
	var observer AgyDesktopObserver
	var text string
	log := filepath.Join(root, "logs", "language_server.log")
	write := func(offset int, event string) {
		text += "ERROR: logging before google.Init: I" + base.Add(time.Duration(offset)*time.Second).Format("0102 15:04:05.000000") + "   12 " + event + "\n"
		if err := os.WriteFile(log, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sample := func(offset int, account string) {
		if err := os.WriteFile(filepath.Join(root, "app_storage.json"), []byte(`{"agy.onboarding.lastLoginUsername":"`+account+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := observer.Observe(root, base.Add(time.Duration(offset)*time.Second), func(login string) bool { return login == member }); err != nil {
			t.Fatal(err)
		}
	}
	write(-3, active)
	write(-1, direct+"prior-response")
	sample(0, member)
	write(3, direct+"first-response")
	write(4, direct+"second-response")
	sample(6, member)
	write(7, logout)
	write(8, active)
	write(9, direct+"private-response")
	sample(10, private)
	write(11, logout)
	write(12, active)
	sample(13, member)
	write(14, direct+"relogin-response")
	write(15, logout)
	write(16, active)
	sample(17, member)
	write(18, direct+"return-response")
	sample(20, member)
	sample(22, member)
	if err := observer.Flush(); err != nil {
		t.Fatal(err)
	}
	beforeExit, err := readDesktopLedger()
	if err != nil || beforeExit[desktopKey("return-response")].Until != base.Add(22*time.Second).UnixNano() {
		t.Fatal("exit did not persist the final observed completion boundary")
	}
	write(24, direct+"missing-response")
	sample(35, member)
	ledger, err := readDesktopLedger()
	if err != nil || len(ledger) != 3 {
		t.Fatalf("expected three responses, got %d, error %v", len(ledger), err)
	}
	for _, test := range []struct {
		id         string
		begin, end int
		want       bool
	}{
		{"first-response", 1, 5, true},
		{"second-response", 2, 5, true},
		{"second-response", 2, 8, false},
		{"return-response", 9, 19, false},
		{"return-response", 18, 19, true},
		{"return-response", 18, 21, true},
		{"return-response", 18, 23, false},
		{"prior-response", -2, 0, false},
		{"private-response", 8, 10, false},
		{"relogin-response", 13, 15, false},
		{"missing-response", 22, 26, false},
	} {
		step := agAppCall{response: test.id, began: base.Add(time.Duration(test.begin) * time.Second), completed: base.Add(time.Duration(test.end) * time.Second)}
		if ledger.accepts(step, member) != test.want || ledger.accepts(step, private) {
			t.Errorf("incorrect ownership for %+v", test)
		}
	}
	data, err := os.ReadFile(desktopLedgerPath())
	if err != nil || bytes.Contains(data, []byte("@")) || bytes.Contains(data, []byte("-response")) {
		t.Fatal("desktop evidence leaked identifiers")
	}
}

func TestFamilyAgyProcessEvidence(t *testing.T) {
	const account = "member@example.invalid"
	const auth = "I1212 13:02:01.217036    655 server_oauth.go:243] applyAuthResult: email=member@example.invalid, authMethod=consumer, quotaProject=\n"
	const response = "I1212 13:02:05.135003   1007 http_helpers.go:54] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: test-only ResponseID: private-response-00001\n"
	path := filepath.Join(t.TempDir(), "acp-server-20261212_130201-2332.log")
	private := strings.Replace(auth, account, "private@example.invalid", 1)
	for _, test := range []struct {
		name, body string
		want       bool
	}{
		{"own", auth + response, true},
		{"another sign-in", private + response, false},
		{"mixed before response", auth + private + response, false},
		{"mixed after response", auth + response + private, false},
		{"no auth", response, false},
		{"late auth", response + auth, false},
		{"wrong auth mode", strings.Replace(auth, "consumer", "vertex", 1) + response, false},
		{"nonempty project", strings.TrimSuffix(auth, "\n") + "company\n" + response, false},
		{"other endpoint", auth + strings.Replace(response, "googleapis.com", "googleapis.com.invalid", 1), false},
		{"unrelated log", auth + strings.Replace(response, "http_helpers.go", "errorreport.go", 1), false},
		{"quoted event", auth + "text " + response, false},
		{"torn response", auth + strings.TrimSuffix(response, "\n"), false},
		{"overlong record", auth + strings.Repeat("x", 70000) + "\n" + response, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
				t.Fatal(err)
			}
			ids, ok := agyLogResponses(path, account)
			if (ok && len(ids) == 1 && ids[0] == "private-response-00001") != test.want {
				t.Fatal("incorrect native account attribution")
			}
		})
	}
}
