package family

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFamilyManagedGroupsAndMemberReports(t *testing.T) {
	dir := t.TempDir()
	const legacy = `{"name":"Existing","revision":3,"customers":[{"email":"alpha@example.invalid","source":"referral","intent":"active","note":"private order","terms":[{"start":"2026-12-01","end":"2027-01-01","fen":4500}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "customers.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManaged(dir)
	if err != nil {
		t.Fatal(err)
	}
	admin := func(request AdminRequest) AdminResult {
		t.Helper()
		if request.Action != "list" {
			request.Revision = manager.book.Revision
		}
		result, err := manager.handle(request)
		if err != nil {
			t.Fatalf("%s: %v", request.Action, err)
		}
		return result
	}
	old := admin(AdminRequest{Action: "list"})
	if len(old.Families) != 1 || old.Customers[0].Family != "Existing" || old.Customers[0].Terms[0].Fen != 4500 ||
		old.Customers[0].Terms[0].Product != "" || old.Revision != 3 {
		t.Fatal("legacy membership or billing migrated incorrectly")
	}
	admin(AdminRequest{Action: "create", Name: "Separate"})
	familyName, unassigned, nickname, waive := "Separate", "", "Guest", true
	salutation, contact := "private salutation", "private contact"
	term := Term{Start: "2026-12-01", End: "2027-01-01", Fen: 1000, Product: "Web only"}
	add := AdminRequest{Action: "add", Email: "beta@example.invalid", Source: "referral", Intent: "active",
		Note: "private order", Family: &familyName, Term: term, Alias: &nickname, ViewOnly: &waive,
		Salutation: &salutation, Contact: &contact}
	admin(add)
	add.Email, add.Family = "ungrouped@example.invalid", &unassigned
	admin(add)
	add.Email, add.Family, add.Alias, add.ViewOnly = "gamma@example.invalid", &familyName, nil, nil
	admin(add)
	read := admin(AdminRequest{Action: "list"})
	if len(read.Families) != 2 || len(read.Customers) != 4 || read.Customers[1].Terms[0].Product != "Web only" || read.Customers[2].Family != "" {
		t.Fatal("separate groups, product and unassigned order missing")
	}
	beta := AdminRequest{Action: "renew", Email: "beta@example.invalid", Source: "referral", Intent: "active",
		Term: Term{Start: term.End, End: "2027-02-01", Fen: 2000}, LedgerOnly: true}
	admin(beta)
	beta.Action, beta.OrderStart, beta.Term = "edit", term.Start, term
	beta.Term.Fen = 900
	admin(beta)
	beta.Action, beta.OrderStart, beta.Term, beta.Contact = "profile", "", Term{}, &contact
	profile := admin(beta).Customers[1]
	if profile.Salutation != salutation || profile.Contact != contact || len(profile.Terms) != 2 ||
		profile.Terms[0].Fen != 900 || profile.Terms[1].Fen != 2000 {
		t.Fatal("profile and individual orders were not saved independently")
	}

	server := httptest.NewServer(manager)
	defer server.Close()
	call := func(method, path, bearer, accept string, input []byte, history bool) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Accept", accept)
		if history {
			req.Header.Set("X-Magpie-Family-History", "allow")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header, data
	}
	enroll := func(email string, history bool) redemption {
		t.Helper()
		invite := admin(AdminRequest{Action: "invite", Email: email, History: true}).Invite
		code, _, data := call("POST", "/v1/redeem", identityTag(invite[:64], email), "", nil, history)
		var member redemption
		if code != 200 || json.Unmarshal(data, &member) != nil {
			t.Fatalf("enrollment failed with status %d", code)
		}
		return member
	}
	owner := enroll("alpha@example.invalid", true)
	viewer := enroll("beta@example.invalid", true)
	if owner.Permit.HistoryFrom != owner.Permit.From-weekMS || viewer.Permit.HistoryFrom != 0 {
		t.Fatal("history consent or view-only policy escaped its scope")
	}
	gamma := enroll("gamma@example.invalid", false)
	if gamma.Permit.HistoryFrom != 0 {
		t.Fatal("history was authorized without client consent")
	}
	now := time.Now().UnixMilli()
	used := 40.0
	window := Window{Pool: "Gemini", Read: now, Reset: now + weekMS/2, Last: owner.Permit.From - 5,
		Used: &used, Codes: []string{owner.Permit.Code}, AtRead: .3, Amount: Amount{Input: .3, Incomplete: true}}
	body, err := json.Marshal(Snapshot{Basis: Basis, At: now, Windows: []Window{window}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call("POST", "/v1/usage", owner.Upload, "", body, false); code != 204 {
		t.Fatalf("eligible historical snapshot rejected: %d", code)
	}
	const reportType = "application/vnd.magpie.family-report+json"
	admin(AdminRequest{Action: "capacity", Name: "Existing", Pool: "Gemini", CapacityX: new(20.0)})
	for _, client := range []redemption{owner, viewer} {
		req := httptest.NewRequest(http.MethodPost, "/v1/check", nil)
		req.Header.Set("Authorization", "Bearer "+client.Upload)
		req.Header.Set("Accept", reportType)
		req.Header.Set("X-Magpie-Family-Limits", "1")
		recorder := httptest.NewRecorder()
		manager.ServeHTTP(recorder, req)
		var result memberReport
		if recorder.Code != 200 || decode(recorder.Body.Bytes(), &result) != nil {
			t.Fatal("extended member report unavailable")
		}
		if client.Upload == owner.Upload {
			if limit := result.Limits["Gemini"]; limit.Reset != window.Reset || limit.CapacityX != 20 {
				t.Fatal("family capacity or reset missing")
			}
		} else if len(result.Limits) != 0 {
			t.Fatal("family capacity leaked to another group")
		}
	}
	check := func(member redemption) memberReport {
		t.Helper()
		code, headers, data := call("POST", "/v1/check", member.Upload, reportType, nil, false)
		var report memberReport
		if code != 200 || headers.Get("Content-Type") != reportType || json.Unmarshal(data, &report) != nil {
			t.Fatalf("group report unavailable: %d", code)
		}
		for _, private := range []string{"example.invalid", "private order", "Web only", salutation, contact, owner.Permit.Code, "customers", "fen", `"limits"`} {
			if bytes.Contains(data, []byte(private)) {
				t.Fatal("private ledger data exposed")
			}
		}
		return report
	}
	if report := check(owner); report.Group != "Existing" || len(report.Members) != 1 || len(report.Members[0].Usage) != 1 ||
		report.Members[0].Usage[0].Input != .3 || !report.Members[0].You || !report.UploadAllowed {
		t.Fatal("wrong report for the uploading group")
	}
	if report := check(viewer); report.Group != "Separate" || len(report.Members) != 2 || report.UploadAllowed ||
		report.Members[0].Name != "Guest" || !report.Members[0].You || !report.Members[0].ViewOnly || len(report.Pools) != 0 {
		t.Fatal("wrong report for the view-only group")
	}
	for _, path := range []string{"/v1/check", "/v1/usage"} {
		if code, headers, _ := call("POST", path, viewer.Upload, "", nil, false); code != 403 || headers.Get("X-Magpie-Family-Mode") != "view-only" {
			t.Fatal("view-only credential reached the upload path")
		}
	}
	for _, attack := range []string{"/v1/report", "/v1/admin/reports", "/v1/check?group=Existing"} {
		if code, _, _ := call("GET", attack, viewer.Upload, reportType, nil, false); code == 200 {
			t.Fatal("view-only credential escaped its own group")
		}
	}
	if code, _, _ := call("POST", "/v1/admin", viewer.Upload, "", nil, false); code == 200 {
		t.Fatal("member authorizes administration")
	}
	now = time.Now().UnixMilli()
	window.Read, window.Last, window.Codes = now, now, []string{gamma.Permit.Code}
	window.Input, window.AtRead = 1.2, 1.2
	body, err = json.Marshal(Snapshot{Basis: Basis, At: now, Windows: []Window{window}})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call("POST", "/v1/usage", gamma.Upload, "", body, false); code != 204 {
		t.Fatalf("second group's snapshot rejected: %d", code)
	}
	code, _, data := call("GET", "/v1/admin/reports", manager.key, "", nil, false)
	var all AdminReports
	if code != 200 || json.Unmarshal(data, &all) != nil || len(all.Reports) != 2 ||
		all.Reports[0].Group != "Existing" || all.Reports[1].Group != "Separate" ||
		len(all.Reports[0].Pools) != 1 || all.Reports[0].Pools[0].Total.USD() != .3 ||
		len(all.Reports[1].Pools) != 1 || all.Reports[1].Pools[0].Total.USD() != 1.2 ||
		bytes.Contains(data, []byte(contact)) || bytes.Contains(data, []byte(salutation)) || bytes.Contains(data, []byte("private order")) {
		t.Fatal("administrator did not receive separate family reports free of ledger details")
	}
	if code, _, _ = call("GET", "/v1/admin/reports", viewerKey(manager.key), "", nil, false); code != 403 {
		t.Fatal("single-group viewer received all reports")
	}
	if report := check(viewer); len(report.Pools) != 1 || len(report.Members[1].Usage) != 1 || report.Members[1].Usage[0].Input != 1.2 {
		t.Fatal("member did not receive the second group's own amount")
	}
	admin(AdminRequest{Action: "revoke", Email: "beta@example.invalid"})
	if code, _, _ := call("POST", "/v1/check", viewer.Upload, reportType, nil, false); code != 401 {
		t.Fatal("revocation did not block reads")
	}
	inFamily := "Existing"
	move := AdminRequest{Action: "edit", Email: "gamma@example.invalid", Source: "referral", Intent: "active", Term: term, Family: &inFamily}
	admin(move)
	move.Family = &familyName
	admin(move)
	if code, _, _ := call("POST", "/v1/check", gamma.Upload, reportType, nil, false); code != 401 {
		t.Fatal("moving back restored a superseded membership")
	}
	reopened, err := NewManaged(dir)
	if err != nil || !strings.EqualFold(reopened.book.Customers[3].Family, "Separate") || reopened.book.Customers[3].Membership == "" {
		t.Fatal("moved membership not persisted")
	}
}
