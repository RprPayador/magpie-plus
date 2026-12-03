package usage

import (
	"testing"
	"time"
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
	if page := QueryPage(All, Filter{Computer: id}, 0, 10); page.Total != 1 || page.Sum.Input != 2 || page.Names[id] != "phone" {
		t.Fatalf("device view total=%d input=%d names=%v", page.Total, page.Sum.Input, page.Names)
	}
	for _, d := range devs {
		calls := d.Days[day]
		if len(calls) != 1 || labels[d.Computer] != d.Name || calls[0].ClientIP != "" || calls[0].ClientFwd != "" || calls[0].Device != "" {
			t.Fatalf("device day %+v", d)
		}
	}
}
