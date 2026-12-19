package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/family"
	"github.com/yetone/magpie/internal/testenv"
)

func TestMain(main *testing.M) { testenv.Main(main) }

func TestFamilyAdmin(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)
	groupFile, dir := filepath.Join(home, "groups.json"), filepath.Join(home, "data")
	output := filepath.Join(home, "invite")
	config := []byte(`[{"name":"home","members":[{"name":"one"}]}]`)
	if err := os.WriteFile(groupFile, config, 0600); err != nil {
		t.Fatal(err)
	}
	handler, err := family.NewServer(config, dir)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	const login = "one@example.invalid"
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := writer.WriteString(login + "\n"); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	args, stdin := os.Args, os.Stdin
	t.Cleanup(func() { os.Args, os.Stdin = args, stdin })
	os.Stdin = reader
	os.Args = []string{"family-usage", groupFile, dir, "invite", "home", "one", output}
	main()
	code, err := os.ReadFile(output)
	if err != nil || bytes.Contains(code, []byte(login)) || family.Join(t.Context(), server.URL, string(code), login) != nil {
		t.Fatal("invitation did not redeem")
	}
	client, err := family.Load()
	if err != nil || !client.CanUpload() || client.CanView() {
		t.Fatal("wrong permissions")
	}
	if grant, err := client.Check(t.Context(), login, time.Now()); err != nil || grant.FullLedger {
		t.Fatal("invalid grant")
	}
	os.Args = []string{"family-usage", groupFile, dir, "revoke", "home", "one"}
	main()
	if _, err := client.Check(t.Context(), login, time.Now()); err == nil {
		t.Fatal("revoke did not reach the running service")
	}
}
