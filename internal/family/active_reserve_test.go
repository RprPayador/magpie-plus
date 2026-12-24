package family

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
)

func f64(v float64) *float64 { return floatPtr(v) }

// todaySession is the Ultra family's Gemini session 12-24 14:31..19:31 as
// the VPS read it (used%, sessionUsed%), read times in minutes after 14:36.
var todaySession = []struct {
	min  int64
	used float64
	sess float64
}{
	{0, 39.9997, 0.0272}, {15, 40.0427, 0.1994}, {30, 40.1008, 0.4315},
	{45, 41.9460, 4.3069}, {60, 44.0504, 6.7243}, {76, 44.6296, 9.0411},
	{91, 44.7207, 9.4058}, {107, 45.0277, 10.1834}, {137, 45.2474, 11.1446},
	{152, 45.3508, 12.5578}, {170, 45.3849, 12.6941}, {185, 44.4113, 11.7997},
	{201, 45.4533, 12.9676},
}

const (
	testSessionReset = int64(1798111860000)
	testCycleReset   = int64(1798364246000)
	testSessionBase  = int64(1798094160000)
)

func sessionSamples(upto int) []officialQuotaSample {
	var out []officialQuotaSample
	for _, s := range todaySession[:upto] {
		out = append(out, officialQuotaSample{
			Pool: "Gemini", Reset: testCycleReset, Read: testSessionBase + s.min*60000,
			Used: s.used, SessionUsed: f64(s.sess), SessionReset: testSessionReset, Source: vpsQuotaSource,
		})
	}
	return out
}

func TestActiveReservationCountsOpenPrechargesFromOfficialSamples(t *testing.T) {
	cases := []struct {
		upto int
		want float64
	}{
		{3, 0},  // real spend only: q flat
		{4, 1},  // +0.876 step: one reservation opened
		{5, 3},  // +1.50 more: three open
		{7, 3},  // real spend keeps q flat
		{12, 2}, // one handed back at 17:41
		{13, 3}, // and opened again at 17:57
	}
	for _, c := range cases {
		samples := sessionSamples(c.upto)
		last := samples[len(samples)-1]
		if got := activeReservation(samples, last.Used, last.Read); got != c.want {
			t.Errorf("after %d samples: activeReservation = %v, want %v", c.upto, got, c.want)
		}
	}
}

func TestActiveReservationRefusesUnclearReadings(t *testing.T) {
	full := sessionSamples(len(todaySession))
	last := full[len(full)-1]

	noSession := sessionSamples(len(todaySession))
	for i := range noSession {
		noSession[i].SessionUsed = nil
	}
	if got := activeReservation(noSession, last.Used, last.Read); got != 0 {
		t.Errorf("without sessionUsed: got %v, want 0", got)
	}
	if got := activeReservation(full[len(full)-2:], last.Used, last.Read); got != 0 {
		t.Errorf("with two samples: got %v, want 0", got)
	}
	if got := activeReservation(full, last.Used-0.5, last.Read); got != 0 {
		t.Errorf("pool used not the newest official reading: got %v, want 0", got)
	}
	if got := activeReservation(full, last.Used, last.Read+reserveReadSlackMS+60000); got != 0 {
		t.Errorf("newest official sample older than the pool's reading: got %v, want 0", got)
	}
	if got := activeReservation(nil, 40, 1); got != 0 {
		t.Errorf("no samples: got %v, want 0", got)
	}

	// A session-only +1 (seen 12-24 02:52) lowers q and is never read as a
	// weekly reservation.
	sessOnly := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: 1, Used: 38.6021, SessionUsed: f64(1.9675), SessionReset: 5},
		{Pool: "Gemini", Reset: testCycleReset, Read: 2, Used: 38.6021, SessionUsed: f64(1.9675), SessionReset: 5},
		{Pool: "Gemini", Reset: testCycleReset, Read: 3, Used: 38.6021, SessionUsed: f64(2.9675), SessionReset: 5},
	}
	if got := activeReservation(sessOnly, 38.6021, 3); got != 0 {
		t.Errorf("session-only reservation: got %v, want 0", got)
	}

	// Samples of an earlier session don't count toward the current one.
	mixed := append(sessionSamples(5)[:4:4], officialQuotaSample{
		Pool: "Gemini", Reset: testCycleReset, Read: testSessionBase + 400*60000,
		Used: 46.5, SessionUsed: f64(0.4), SessionReset: testSessionReset + 5*3600000,
	})
	if got := activeReservation(mixed, 46.5, testSessionBase+400*60000); got != 0 {
		t.Errorf("first sample of a new session: got %v, want 0", got)
	}

	// Never more than the weekly meter rose since the session's lowest q.
	capped := []officialQuotaSample{
		{Pool: "Gemini", Reset: testCycleReset, Read: 1, Used: 10, SessionUsed: f64(0), SessionReset: 5},
		{Pool: "Gemini", Reset: testCycleReset, Read: 2, Used: 10, SessionUsed: f64(0), SessionReset: 5},
		{Pool: "Gemini", Reset: testCycleReset, Read: 3, Used: 10.6, SessionUsed: f64(0), SessionReset: 5},
	}
	// q rose 0.6 -> 0.8 steps -> 1 reservation, capped to the 0.6 rise.
	if got := activeReservation(capped, 10.6, 3); got != 0.6 {
		t.Errorf("capped case: got %v, want 0.6", got)
	}
}

func TestResolveEstimateTakesActiveReserveOffUsed(t *testing.T) {
	used := 45.4533
	pool := Pool{Name: "Gemini", Used: f64(used), AtRead: 931.0, Coverage: "complete", Reset: testCycleReset}
	base := (*Server)(nil).resolvePoolEstimateLocal("", &pool)
	wantRaw := roundMoney2(931.0 / (used / 100))
	if base.Value != wantRaw || strings.Contains(base.Note, "预扣") {
		t.Fatalf("without reserve: got %+v, want value %.2f and no reserve note", base, wantRaw)
	}
	pool.activeReserve = 3
	res := (*Server)(nil).resolvePoolEstimateLocal("", &pool)
	want := roundMoney2(931.0 / ((used - 3) / 100))
	if math.Abs(res.Value-want) > 1e-9 || res.Basis != EstimateBasisAligned {
		t.Fatalf("with reserve: got %+v, want value %.2f aligned", res, want)
	}
	if !strings.Contains(res.Note, "已剔除约 3% 活跃预扣") || !strings.Contains(res.Note, "$2048") {
		t.Fatalf("note should say the reserve and the estimate before: %q", res.Note)
	}

	// A reserve that would leave less than one point of used% is ignored.
	tiny := Pool{Name: "Gemini", Used: f64(2.5), AtRead: 50, Coverage: "complete", activeReserve: 2}
	if got := (*Server)(nil).resolvePoolEstimateLocal("", &tiny); got.Value != roundMoney2(50/(2.5/100)) || strings.Contains(got.Note, "预扣") {
		t.Fatalf("tiny used: got %+v", got)
	}
}

func TestAnnotateActiveReserveNeedsTwoSpendingMembers(t *testing.T) {
	dir := t.TempDir()
	samples := sessionSamples(len(todaySession))
	var lines []string
	for i := len(samples) - 1; i >= 0; i-- { // newest first, as recordOfficialQuota writes
		data, err := json.Marshal(samples[i])
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(data))
	}
	if err := os.WriteFile(officialQuotaPath(dir, "Ultra-test", "Gemini"), []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	last := samples[len(samples)-1]
	spender := func(name string) Member { return Member{Name: name, Amount: Amount{Input: 10}} }
	pool := Pool{Name: "Gemini", Reset: testCycleReset, Read: last.Read, Used: f64(last.Used), Members: []Member{spender("a")}}
	annotateActiveReserve(dir, "Ultra-test", &pool)
	if pool.activeReserve != 0 {
		t.Fatalf("single spending member: activeReserve = %v, want 0", pool.activeReserve)
	}
	pool.Members = append(pool.Members, spender("b"), Member{Name: "c", Coverage: "exempt", Amount: Amount{Input: 5}})
	annotateActiveReserve(dir, "Ultra-test", &pool)
	if pool.activeReserve != 3 {
		t.Fatalf("two spending members: activeReserve = %v, want 3", pool.activeReserve)
	}
	other := pool
	other.Reset = testCycleReset + weekMS
	annotateActiveReserve(dir, "Ultra-test", &other)
	if other.activeReserve != 0 {
		t.Fatalf("another cycle: activeReserve = %v, want 0", other.activeReserve)
	}
	annotateActiveReserve("", "Ultra-test", &pool)
	if pool.activeReserve != 0 {
		t.Fatalf("no dir resets the reserve: got %v", pool.activeReserve)
	}

	// Never serialized: older clients decode reports strictly.
	pool.activeReserve = 3
	data, err := json.Marshal(pool)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(data)), "reserve") {
		t.Fatalf("activeReserve leaked into JSON: %s", data)
	}
}
