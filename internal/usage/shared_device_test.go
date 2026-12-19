package usage

import (
	"testing"
	"time"

	"github.com/yetone/magpie/internal/settings"
)

func TestOwnDeviceDaysPartition(t *testing.T) {
	settleHome(t)
	now := time.Now()
	for i, tag := range []struct{ device, via string }{{"tablet", ""}, {"phone", ""}, {"tablet", "office"}, {"", ""}} {
		Append(Record{Time: now.Add(time.Duration(i) * time.Second), Device: tag.device, Via: tag.via, Provider: "api", Model: "model", Input: i + 1, Status: 200, ClientIP: "192.0.2.1", ClientFwd: "192.0.2.2"})
	}
	day := now.Local().Format(time.DateOnly)
	since := now.Add(-time.Minute)
	own, devs := OwnDays(since), OwnDeviceDays(since)
	labels := OwnDevices()
	if len(own[day]) != 1 || own[day][0].Input != 4 || len(devs) != 2 || len(labels) != 2 {
		t.Fatalf("host=%+v, devices=%+v, labels=%v", own, devs, labels)
	}
	id := DeviceComputerID("phone")
	if page := QueryPage(All, Filter{Computer: id}, 0, 10); page.Total != 1 || page.Sum.Input != 2 || page.Names[id] != "phone" || page.Rows[0].OriginComputer() != id {
		t.Fatalf("device view total=%d input=%d names=%v", page.Total, page.Sum.Input, page.Names)
	}
	for _, d := range devs {
		calls := d.Days[day]
		if len(calls) != 1 || labels[d.Computer] != d.Name || calls[0].ClientIP != "" || calls[0].ClientFwd != "" || calls[0].Device != "" {
			t.Fatalf("device day %+v", d)
		}
	}
}

func TestOriginAndOrcaDisplay(t *testing.T) {
	settleHome(t)
	Append(Record{Time: time.Now(), Agent: "orca_desktop/0.130.0", Device: "Tablet", Provider: "api", Model: "model", Input: 12, Status: 200})
	Append(Record{Time: time.Now(), Agent: "orca", Provider: "api", Model: "codex", Input: 5, Status: 200})
	page := QueryPage(All, Filter{Agent: "codex", Computer: DeviceComputerID("Tablet")}, 0, 10)
	if page.Total != 1 || page.Sum.Input != 12 || page.Rows[0].Agent != "codex" || ReportedAs("orca") != "orca" {
		t.Fatalf("agent filter total=%d input=%d", page.Total, page.Sum.Input)
	}
	original := map[string]string{"aabbccdd": "Tablet", "11223344": "tablet", "aabbccdd99": "Tablet"}
	_, names := computerShares(map[string]*Share{}, original)
	if names["aabbccdd"] == original["aabbccdd"] || names["11223344"] == original["11223344"] || names["aabbccdd"] == names["aabbccdd99"] {
		t.Fatal("ambiguous computer labels")
	}
}

func TestForwardedOriginBeforeSync(t *testing.T) {
	settleHome(t)
	self, _ := Computer()
	now := time.Now()
	for index, call := range []Record{
		{Via: "Desk", ViaComputer: "11111111", Device: "Tablet"},
		{Via: "Desk", ViaComputer: "22222222", Device: "Tablet"},
		{Via: "Desk", ViaComputer: "11111111"},
		{Via: "Returned", ViaComputer: self},
		{Device: "Tablet"},
	} {
		call.Time, call.Input, call.Status, call.Provider, call.Model = now, index+1, 200, "api", "sample"
		Append(call)
	}
	first, second := deviceComputerID("11111111", "Tablet"), deviceComputerID("22222222", "Tablet")
	all := QueryPage(All, Filter{}, 0, 10)
	if all.Total != 5 || all.Sum.Input != 15 || len(all.Computers) != 5 || all.Names[first] == all.Names[second] || len(OwnDevices()) != 1 {
		t.Fatalf("unexpected device shares %v, %v", all.Computers, all.Names)
	}
	for _, share := range all.Computers {
		page := QueryPage(All, Filter{Computer: share.ID}, 0, 10)
		want := map[string]int{first: 1, second: 2, "11111111": 3, ThisComputer: 4, DeviceComputerID("Tablet"): 5}[share.ID]
		if page.Total != 1 || page.Sum.Input != want || share.Input != want || page.Rows[0].OriginComputer() != "" && page.Rows[0].OriginComputer() != share.ID {
			t.Fatalf("%s summary=%d filtered=%d count=%d", share.ID, share.Input, page.Sum.Input, page.Total)
		}
	}
	row := Row{Record: Record{deviceComputer: first}, forwarded: &Row{}}
	if row.OriginComputer() != first || !(Filter{Computer: first}).keepsRow(&row) {
		t.Fatal("empty synced origin dropped the local projection")
	}
	row.forwarded.deviceComputer = second
	if row.OriginComputer() != second || (Filter{Computer: first}).keepsRow(&row) {
		t.Fatal("synced device did not override serving projection")
	}
}

func TestOrcaReportingOverride(t *testing.T) {
	settleHome(t)
	Append(Record{Time: time.Now(), Agent: "orca_desktop", Provider: "api", Model: "demo", Input: 5, Status: 200})
	if LastSeen("orca").IsZero() {
		t.Fatal("Orca host lost its last connection")
	}
	prefs := settings.Load()
	prefs.ClientAgents = map[string]string{"orca": "pi"}
	if err := settings.Save(prefs); err != nil {
		t.Fatal(err)
	}
	page := QueryPage(All, Filter{Agent: "pi"}, 0, 5)
	if page.Total != 1 || page.Rows[0].Client != "orca" {
		t.Fatalf("user mapping lost, agents %v", page.Agents)
	}
}
