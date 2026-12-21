package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/testenv"
)

func TestParseOrcaAccountListAndFallback(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	raw := []byte(`{
		"ok": true,
		"result": {
			"rateLimits": {
				"antigravityAccounts": [
					{
						"accountId": "acc-177",
						"email": "owner-a@example.com",
						"active": false,
						"rateLimits": {
							"status": "ok",
							"updatedAt": 1797758217089,
							"buckets": [
								{"id": "gemini-weekly", "group": "Gemini Models", "usedPercent": 57, "windowMinutes": 10080, "resetsAt": 1798026351000},
								{"id": "gemini-5h", "group": "Gemini Models", "usedPercent": 0, "windowMinutes": 300, "resetsAt": 1797776215000},
								{"id": "3p-weekly", "group": "Claude and GPT models", "usedPercent": 0, "windowMinutes": 10080, "resetsAt": null},
								{"id": "3p-5h", "group": "Claude and GPT models", "usedPercent": 0, "windowMinutes": 300, "resetsAt": null}
							]
						}
					},
					{
						"accountId": "acc-dana",
						"email": "owner-b@example.com",
						"active": false,
						"rateLimits": {
							"status": "ok",
							"updatedAt": 1797566810811,
							"buckets": [
								{"id": "gemini-weekly", "group": "Gemini Models", "usedPercent": 20, "windowMinutes": 10080, "resetsAt": 1798026351000},
								{"id": "gemini-5h", "group": "Gemini Models", "usedPercent": 0, "windowMinutes": 300, "resetsAt": 1797584810000}
							]
						}
					}
				]
			}
		}
	}`)
	items, idEmails, err := parseOrcaAccountList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("want 3 items, got %d: %+v", len(items), items)
	}
	if idEmails["acc-177"] != "owner-a@example.com" || idEmails["acc-dana"] != "owner-b@example.com" {
		t.Fatalf("unexpected idEmails: %+v", idEmails)
	}
	saveOrcaAccountEmails(idEmails)

	// Test fallback to orca-usage-readings.json when CLI fails
	prevCLI, prevPath := runOrcaAccountList, orcaReadingsFilePath
	t.Cleanup(func() { runOrcaAccountList, orcaReadingsFilePath = prevCLI, prevPath })
	runOrcaAccountList = func(ctx context.Context) ([]byte, error) { return nil, errors.New("orca unavailable") }
	tmpFile := filepath.Join(t.TempDir(), "orca-usage-readings.json")
	fallbackJSON := []byte(`{"version":1,"series":{
		"local|antigravity|acc-177|gemini-weekly":{"windowMinutes":10080,"points":[[1797671653,57,1798026351]]},
		"local|antigravity|acc-177|gemini-5h":{"windowMinutes":300,"points":[[1797758217,4,1797776215]]},
		"local|antigravity|acc-dana|gemini-weekly":{"windowMinutes":10080,"points":[[1797566810,20,1798026351]]}
	}}`)
	if err := os.WriteFile(tmpFile, fallbackJSON, 0600); err != nil {
		t.Fatal(err)
	}
	orcaReadingsFilePath = func() string { return tmpFile }

	got, source, err := ReadLocalQuotas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if source != "orca-cache" || len(got) != 2 {
		t.Fatalf("unexpected fallback result: source=%q items=%+v", source, got)
	}
	if got[0].Email != "owner-a@example.com" || got[0].Used != 57 || got[0].SessionUsed == nil || *got[0].SessionUsed != 4 {
		t.Fatalf("unexpected fallback item[0]: %+v", got[0])
	}
}
