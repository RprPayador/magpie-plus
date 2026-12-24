package family

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
)

// Active quota reservations on Antigravity's Gemini pool.
//
// The pool's official reading carries two meters: the weekly used% and the
// 5h session's sessionUsed%. Calibrated on 2026-12-24 against the Ultra
// family's official samples, real spend that moves the weekly meter by x
// moves the session meter by sessionScale·x (4x). A member's newly opened
// active window instead pre-charges both meters by the same +1.00 and hands
// it back later. So within one session q = used - sessionUsed/sessionScale
// stays flat under real spend and steps by +0.75 per open reservation
// (1 - 1/sessionScale). Counting those steps from the session's lowest q
// gives the reservations still open, which would otherwise make the
// full-window estimate look about $70 lower per open reservation.
const (
	sessionScale        = 4.0
	reserveStep         = 1 - 1/sessionScale // 0.75 of q per +1.00 reservation
	reserveUnit         = 1.0                // what one reservation adds to weekly used%
	reserveRoundUp      = 0.2                // a step of 0.8+ counts as a whole reservation
	maxActiveReserve    = 5.0                // never take off more than this many points
	minReserveSamples   = 3                  // samples in the current session
	reserveUsedSlack    = 0.05               // latest official used% must match the pool's
	reserveReadSlackMS  = int64(20 * 60 * 1000)
	minReserveMembers   = 2 // concurrent members; one member is never corrected
	minReservedUsedLeft = 1.0
)

// activeReservation is how many weekly used% points of reservations are
// open at the newest official sample of the current session. It is 0 when
// the samples can't say so plainly: no sessionUsed, too few samples, a
// newest sample that isn't the pool's own reading, or a step that would take
// the weekly meter below where it stood at the session's lowest q.
func activeReservation(samples []officialQuotaSample, used float64, read int64) float64 {
	latest := -1
	for i, s := range samples {
		if latest < 0 || s.Read > samples[latest].Read {
			latest = i
		}
	}
	if latest < 0 {
		return 0
	}
	newest := samples[latest]
	if newest.SessionUsed == nil || newest.SessionReset <= 0 || !validPercent(newest.SessionUsed) {
		return 0
	}
	if math.Abs(newest.Used-used) > reserveUsedSlack || newest.Read < read-reserveReadSlackMS {
		return 0
	}
	count := 0
	qMin, usedAtMin := math.Inf(1), 0.0
	for _, s := range samples {
		if s.SessionReset != newest.SessionReset || s.SessionUsed == nil || !validPercent(s.SessionUsed) || s.Read > newest.Read {
			continue
		}
		if !(s.Used >= 0 && s.Used <= 100) {
			continue
		}
		count++
		if q := s.Used - *s.SessionUsed/sessionScale; q < qMin {
			qMin, usedAtMin = q, s.Used
		}
	}
	if count < minReserveSamples {
		return 0
	}
	q := newest.Used - *newest.SessionUsed/sessionScale
	open := math.Floor((q-qMin)/reserveStep + reserveRoundUp + 1e-9)
	if open < 1 {
		return 0
	}
	reserve := min(open*reserveUnit, maxActiveReserve, newest.Used-usedAtMin, newest.Used-minReservedUsedLeft)
	if reserve < reserveUnit/2 {
		return 0
	}
	return math.Round(reserve*100) / 100
}

// activeReserveMembers counts the pool's members that are spending.
func activeReserveMembers(pool *Pool) int {
	count := 0
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		if m.USD() > 0 {
			count++
		}
	}
	return count
}

// annotateActiveReserve sets pool.activeReserve from the family's official
// quota samples of the pool's current cycle (0 when there is nothing to
// correct). It reads the same bounded file mergeOfficialQuotaObservations
// does.
func annotateActiveReserve(dir, group string, pool *Pool) {
	if pool == nil {
		return
	}
	pool.activeReserve = 0
	if dir == "" || group == "" || pool.Used == nil || pool.Reset <= 0 || activeReserveMembers(pool) < minReserveMembers {
		return
	}
	raw, err := readOfficialQuotaHistory(officialQuotaPath(dir, group, pool.Name))
	if err != nil || len(raw) == 0 {
		return
	}
	var samples []officialQuotaSample
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry officialQuotaSample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != pool.Name || entry.Reset != pool.Reset || entry.Read <= 0 {
			continue
		}
		samples = append(samples, entry)
	}
	pool.activeReserve = activeReservation(samples, *pool.Used, pool.Read)
}

// reservedNote is what the estimate note says about the reservations taken
// off: how many points, and the estimate before.
func reservedNote(note string, reserve, rawEstimate float64) string {
	part := fmt.Sprintf("已剔除约 %.0f%% 活跃预扣（未剔除 $%.0f）", reserve, rawEstimate)
	if note == "" {
		return part
	}
	return note + " · " + part
}
