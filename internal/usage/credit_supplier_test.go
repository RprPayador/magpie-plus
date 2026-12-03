package usage

import (
	"reflect"
	"testing"
	"time"
)

func TestCreditSupplierDailySpendUsesActualUpstream(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	east := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, east)
	charge := new(2.5)
	s := summarize(All, now, []Record{
		{Time: now, Provider: "remote-magpie", Model: "auto/m", Upstream: "auto:trae-cn", CreditCharged: charge},
		{Time: now, Provider: "remote-magpie:auto:trae-cn", CreditCharged: charge},
		{Time: now, Provider: "auto:raccoon", CreditCharged: charge},
		{Time: now, Provider: "remote-magpie", Model: "auto/m", CreditCharged: charge},
		{Time: now, Provider: "remote-magpie", Model: "raccoon/m", Requested: "remote-magpie/raccoon/m", Credits: charge},
		{Time: now.Add(-2 * time.Hour), Provider: "trae-cn", CreditCharged: charge},
		{Time: now, Provider: "raccoon", CreditCharged: new(0.0)},
		{Time: now, Provider: "raccoon", CreditCharged: charge, Rejected: true},
	})
	want := []DailyCreditSpend{
		{"2026-11-27", "raccoon", 5, 2},
		{"2026-11-27", "trae-cn", 5, 2},
		{"2026-11-26", "trae-cn", 2.5, 1},
	}
	if !reflect.DeepEqual(s.DailyCreditSpend, want) {
		t.Fatalf("spend = %+v, want %+v", s.DailyCreditSpend, want)
	}
}
