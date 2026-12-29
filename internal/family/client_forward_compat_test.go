package family

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/testenv"
)

func TestClientDecodesServerResponsesForwardCompatibly(t *testing.T) {
	home := t.TempDir()
	testenv.SetHome(t, home)

	adminKey := strings.Repeat("a", 64)
	viewKey := viewerKey(adminKey)
	uploadKey := strings.Repeat("b", 64)
	secret := strings.Repeat("c", 64)
	const login = "member@example.invalid"

	salt := digest(secret)
	code := identityTag(salt, login)[:16]
	now := time.Now().UTC().Truncate(time.Second)
	from := now.Add(-time.Hour).UnixMilli()
	until := now.Add(7 * 24 * time.Hour).UnixMilli()
	permit := Permit{
		Salt:  salt,
		Code:  code,
		From:  from,
		Until: until,
	}

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch {
		case req.URL.Path == "/v1/redeem":
			if mode == "trailing" {
				_, _ = rw.Write([]byte(`{"upload":"` + uploadKey + `","permit":{"salt":"` + salt + `","code":"` + code + `","from":1,"until":2}}{"extra":1}`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"upload":       uploadKey,
				"futureRedeem": "v2-feature",
				"futureNested": map[string]any{"x": 1},
				"permit": map[string]any{
					"salt":            salt,
					"code":            code,
					"from":            from,
					"until":           until,
					"futurePermitKey": true,
				},
			})
		case req.URL.Path == "/v1/check":
			if mode == "oversized" {
				_, _ = rw.Write([]byte(`{"salt":"` + salt + `","pad":"` + strings.Repeat("x", 5000) + `"}`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"salt":           salt,
				"code":           code,
				"from":           from,
				"until":          until,
				"futureCheckKey": "ok",
			})
		case req.URL.Path == "/v1/policy":
			if mode == "oversized" {
				_, _ = rw.Write([]byte(`{"intervalSeconds":300,"uploadAllowed":true,"pad":"` + strings.Repeat("x", 5000) + `"}`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"intervalSeconds": 300,
				"uploadAllowed":   true,
				"futurePolicyKey": 42,
				"nestedFuture":    []string{"a", "b"},
			})
		case req.URL.Path == "/v1/report":
			if mode == "trailing" {
				_, _ = rw.Write([]byte(`{"basis":"` + Basis + `","group":"home","pools":[]} trailing`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"basis":            Basis,
				"group":            "home",
				"now":              now.UnixMilli(),
				"pools":            []any{},
				"futureReportAttr": map[string]any{"version": 99},
			})
		case req.URL.Path == "/v1/admin/reports":
			if mode == "trailing" {
				_, _ = rw.Write([]byte(`{"reports":[],"revision":2} {"second":true}`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"reports": []map[string]any{{
					"basis":            Basis,
					"group":            "home",
					"now":              now.UnixMilli(),
					"pools":            []any{},
					"futureNestedAttr": true,
				}},
				"revision":         2,
				"serverTimeMs":     now.UnixMilli(),
				"futureTopLevel":   "ignored-safely",
				"futureNumericTag": 123,
			})
		case req.URL.Path == "/v1/admin":
			if mode == "trailing" {
				_, _ = rw.Write([]byte(`{"revision":3,"families":["home"]} {"extra":true}`))
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"name":            "home",
				"revision":        3,
				"families":        []string{"home"},
				"customers":       []any{},
				"access":          map[string]string{},
				"until":           map[string]int64{},
				"clients":         map[string]any{},
				"policy":          map[string]any{"intervalSeconds": 300},
				"serverTimeMs":    now.UnixMilli(),
				"futureAdminAttr": "forward-compat-ok",
			})
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Join (/v1/redeem via exchangeAt) accepts unknown future fields
	invite := secret + code
	if err := Join(t.Context(), srv.URL, invite, login); err != nil {
		t.Fatalf("Join should ignore unknown server fields, got: %v", err)
	}

	// 2. Check (/v1/check via exchangeAt) accepts unknown future fields
	client, err := Load()
	if err != nil {
		t.Fatalf("Load after Join failed: %v", err)
	}
	gotPermit, err := client.Check(t.Context(), login, now)
	if err != nil {
		t.Fatalf("Check should ignore unknown server fields, got: %v", err)
	}
	if gotPermit != permit {
		t.Fatalf("unexpected permit: got %+v want %+v", gotPermit, permit)
	}

	// 3. Policy & PolicyFor (/v1/policy via policySlot) accept unknown future fields
	pol, err := client.Policy(t.Context(), "magpie-plus", "0.1.0", "sent")
	if err != nil || pol.IntervalSeconds != 300 || !pol.UploadAllowed {
		t.Fatalf("Policy should ignore unknown server fields, got pol=%+v err=%v", pol, err)
	}
	polFor, err := client.PolicyFor(t.Context(), login, "magpie-plus", "0.1.0", "sent")
	if err != nil || polFor.IntervalSeconds != 300 || !polFor.UploadAllowed {
		t.Fatalf("PolicyFor should ignore unknown server fields, got pol=%+v err=%v", polFor, err)
	}

	// 4. Report (/v1/report) & Reports (/v1/admin/reports) accept unknown future fields
	adminClient := Client{base: srv.URL, admin: adminKey, view: viewKey}
	rep, err := adminClient.Report(t.Context())
	if err != nil || rep.Group != "home" {
		t.Fatalf("Report should ignore unknown server fields, got rep=%+v err=%v", rep, err)
	}
	reps, err := adminClient.Reports(t.Context())
	if err != nil || reps.Revision != 2 || len(reps.Reports) != 1 {
		t.Fatalf("Reports should ignore unknown server fields, got reps=%+v err=%v", reps, err)
	}

	// 5. Admin (/v1/admin) accepts unknown future fields
	res, err := Admin(t.Context(), srv.URL, adminKey, AdminRequest{Action: "list"})
	if err != nil || res.Revision != 3 || len(res.Families) != 1 {
		t.Fatalf("Admin should ignore unknown server fields, got res=%+v err=%v", res, err)
	}

	// 6. Single-JSON-value & bounded-size guards still hold on forward-compat decoder
	mode = "trailing"
	if _, err := adminClient.Report(t.Context()); err == nil {
		t.Fatal("Report must reject trailing garbage after JSON value")
	}
	if _, err := adminClient.Reports(t.Context()); err == nil {
		t.Fatal("Reports must reject trailing JSON value")
	}
	if _, err := Admin(t.Context(), "", "", AdminRequest{Action: "list"}); err == nil {
		t.Fatal("Admin must reject trailing JSON value")
	}

	mode = "oversized"
	if _, err := client.Check(t.Context(), login, now); err == nil {
		t.Fatal("Check must reject responses exceeding 4KiB limit")
	}
	if _, err := client.Policy(t.Context(), "magpie-plus", "0.1.0", "sent"); err == nil {
		t.Fatal("Policy must reject responses exceeding 4KiB limit")
	}
}

func TestServerInboundHandlersStillRejectUnknownFields(t *testing.T) {
	dir := t.TempDir()
	managed, err := NewManaged(dir)
	if err != nil {
		t.Fatalf("NewManaged failed: %v", err)
	}

	// Control: valid inbound /v1/admin from loopback succeeds with 200
	okReq := httptest.NewRequest(http.MethodPost, "/v1/admin", bytes.NewReader([]byte(`{"action":"list"}`)))
	okReq.RemoteAddr = "127.0.0.1:12345"
	okReq.Header.Set("Authorization", "Bearer "+managed.key)
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("Accept", adminMediaType)
	okRec := httptest.NewRecorder()
	managed.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid inbound /v1/admin, got %d", okRec.Code)
	}

	// Inbound /v1/admin must still reject unknown JSON fields (strict decode)
	req := httptest.NewRequest(http.MethodPost, "/v1/admin", bytes.NewReader([]byte(`{"action":"list","unknownInboundField":true}`)))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+managed.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", adminMediaType)
	rec := httptest.NewRecorder()
	managed.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field on inbound /v1/admin, got %d", rec.Code)
	}

	// Local strict decode() helper must still reject unknown fields
	var dst struct {
		Action string `json:"action"`
	}
	if err := decode([]byte(`{"action":"list","unexpected":1}`), &dst); err == nil {
		t.Fatal("strict decode() must still reject unknown fields")
	}
}
