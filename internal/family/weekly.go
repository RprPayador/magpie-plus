package family

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"time"
)

const freshMS = int64(45 * time.Minute / time.Millisecond)

func freshWindow(intervalSeconds int) int64 {
	fresh := freshMS
	if intervalSeconds > 0 {
		if doubled := int64(2 * intervalSeconds * 1000); doubled > fresh {
			fresh = doubled
		}
	}
	return fresh
}

type sample struct {
	At int64
	Window
}

type period struct {
	Reset         int64
	Entries       map[string]sample
	DeviceEntries map[string]map[string]sample `json:",omitempty"`
	FirstRead     int64
	Read          int64
	Used          float64
	Conflict      bool
	Recovered     bool
}

type archive struct {
	Start, End    int64
	Entries       map[string]sample
	DeviceEntries map[string]map[string]sample `json:",omitempty"`
	Uncertain     bool
	Estimate      float64 `json:"estimate,omitempty"`
}

type ledger struct {
	Current period
	Pending *period
	History []archive
}

func newPeriod(reset int64) period {
	return period{Reset: reset, Entries: map[string]sample{}}
}

func cloneSample(s sample) sample {
	copied := s
	copied.Used = cloneFloat(s.Used)
	if len(s.Codes) > 0 {
		copied.Codes = slices.Clone(s.Codes)
	}
	if len(s.Previous) > 0 {
		copied.Previous = slices.Clone(s.Previous)
	}
	if len(s.Buckets) > 0 {
		copied.Buckets = slices.Clone(s.Buckets)
	}
	if len(s.Models) > 0 {
		copied.Models = slices.Clone(s.Models)
	}
	return copied
}

func (cycle *period) memberDevices(member string) map[string]sample {
	if cycle.DeviceEntries != nil {
		if devs := cycle.DeviceEntries[member]; len(devs) > 0 {
			return devs
		}
	}
	if legacy, ok := cycle.Entries[member]; ok {
		return map[string]sample{defaultDeviceID: legacy}
	}
	return nil
}

func (past *archive) memberDevices(member string) map[string]sample {
	if past.DeviceEntries != nil {
		if devs := past.DeviceEntries[member]; len(devs) > 0 {
			return devs
		}
	}
	if legacy, ok := past.Entries[member]; ok {
		return map[string]sample{defaultDeviceID: legacy}
	}
	return nil
}

func mergeDeviceSamples(devices map[string]sample) sample {
	if len(devices) == 0 {
		return sample{}
	}
	if len(devices) == 1 {
		for _, only := range devices {
			return cloneSample(only)
		}
	}
	devIDs := slices.Sorted(maps.Keys(devices))
	var merged sample
	seenCodes := map[string]bool{}
	bucketMap := map[int64]UsageBucket{}
	var bestReadAt int64

	for _, devID := range devIDs {
		s := devices[devID]
		if merged.Pool == "" {
			merged.Pool = s.Pool
		}
		if merged.Reset == 0 {
			merged.Reset = s.Reset
		}
		if s.At > merged.At {
			merged.At = s.At
		}
		if s.Last > merged.Last {
			merged.Last = s.Last
		}
		if s.CoverageFrom > merged.CoverageFrom {
			merged.CoverageFrom = s.CoverageFrom
		}
		merged.Conflict = merged.Conflict || s.Conflict
		merged.Recovered = merged.Recovered || s.Recovered

		if s.Used != nil && (merged.Used == nil || s.Read > merged.Read || (s.Read == merged.Read && s.At > bestReadAt)) {
			if merged.Used != nil && s.Read == merged.Read && *merged.Used != *s.Used {
				merged.Conflict = true
			}
			merged.Read = s.Read
			merged.Used = cloneFloat(s.Used)
			bestReadAt = s.At
		} else if s.Used != nil && merged.Used != nil && s.Read == merged.Read && *merged.Used != *s.Used {
			merged.Conflict = true
		}

		for _, code := range s.Codes {
			if code == "" || seenCodes[code] || len(merged.Codes) >= 64 {
				continue
			}
			seenCodes[code] = true
			merged.Codes = append(merged.Codes, code)
		}

		merged.Amount.add(s.Amount)

		for _, b := range s.Buckets {
			cur := bucketMap[b.At]
			cur.At = b.At
			cur.Input += b.Input
			cur.Output += b.Output
			cur.Cache += b.Cache
			cur.InputTokens += b.InputTokens
			cur.OutputTokens += b.OutputTokens
			cur.CacheTokens += b.CacheTokens
			bucketMap[b.At] = cur
		}
	}

	if len(bucketMap) > 0 {
		buckets := make([]UsageBucket, 0, len(bucketMap))
		for _, b := range bucketMap {
			buckets = append(buckets, b)
		}
		slices.SortFunc(buckets, func(left, right UsageBucket) int {
			return cmp.Compare(left.At, right.At)
		})
		merged.Buckets = buckets
	}

	// Compute aligned AtRead across all contributing devices at merged.Read.
	var sumAtRead float64
	for _, devID := range devIDs {
		s := devices[devID]
		switch {
		case merged.Read > 0 && s.Read == merged.Read:
			sumAtRead += s.AtRead
		case merged.Read > 0 && s.Last <= merged.Read:
			sumAtRead += s.USD()
		case merged.Read > 0 && len(s.Buckets) > 0:
			var bSum float64
			for _, b := range s.Buckets {
				if b.At*1000 <= merged.Read {
					bSum += b.USD()
				}
			}
			if bSum > s.USD() {
				bSum = s.USD()
			}
			sumAtRead += bSum
		default:
			sumAtRead += s.AtRead
		}
	}
	if sumAtRead > merged.USD() {
		sumAtRead = merged.USD()
	}
	merged.AtRead = sumAtRead
	return merged
}

func (window *Window) retain(before Window) {
	const tolerance = 1e-7
	bucketPreserved := false
	hasBothBuckets := len(before.Buckets) > 0 && len(window.Buckets) > 0
	if hasBothBuckets {
		newByAt := make(map[int64]UsageBucket, len(window.Buckets))
		merged := make(map[int64]UsageBucket, len(window.Buckets)+len(before.Buckets))
		for _, b := range window.Buckets {
			newByAt[b.At] = b
			merged[b.At] = b
		}
		var dIn, dOut, dCache, dAtRead float64
		var dInTok, dOutTok, dCacheTok int64
		for _, bBefore := range before.Buckets {
			bNew := newByAt[bBefore.At]
			if bBefore.USD() > bNew.USD()+tolerance {
				inDelta := max(0.0, bBefore.Input-bNew.Input)
				outDelta := max(0.0, bBefore.Output-bNew.Output)
				cacheDelta := max(0.0, bBefore.Cache-bNew.Cache)
				inTokDelta := max(int64(0), bBefore.InputTokens-bNew.InputTokens)
				outTokDelta := max(int64(0), bBefore.OutputTokens-bNew.OutputTokens)
				cacheTokDelta := max(int64(0), bBefore.CacheTokens-bNew.CacheTokens)

				merged[bBefore.At] = UsageBucket{
					At:           bBefore.At,
					Input:        bNew.Input + inDelta,
					Output:       bNew.Output + outDelta,
					Cache:        bNew.Cache + cacheDelta,
					InputTokens:  bNew.InputTokens + inTokDelta,
					OutputTokens: bNew.OutputTokens + outTokDelta,
					CacheTokens:  bNew.CacheTokens + cacheTokDelta,
				}
				dIn += inDelta
				dOut += outDelta
				dCache += cacheDelta
				dInTok += inTokDelta
				dOutTok += outTokDelta
				dCacheTok += cacheTokDelta
				if bBefore.At*1000 <= window.Read {
					dAtRead += inDelta + outDelta + cacheDelta
				}
				bucketPreserved = true
			}
		}
		if bucketPreserved {
			window.Input += dIn
			window.Output += dOut
			window.Cache += dCache
			window.InputTokens += dInTok
			window.OutputTokens += dOutTok
			window.CacheTokens += dCacheTok
			if before.Last > window.Last {
				window.Last = before.Last
			}
			window.AtRead += dAtRead
			if window.Last <= window.Read {
				window.AtRead = window.USD()
			} else if window.AtRead > window.USD() {
				window.AtRead = window.USD()
			}
			window.Retained = true
		}
		buckets := make([]UsageBucket, 0, len(merged))
		for _, b := range merged {
			buckets = append(buckets, b)
		}
		slices.SortFunc(buckets, func(left, right UsageBucket) int {
			return cmp.Compare(left.At, right.At)
		})
		if len(buckets) > maxWindowBuckets {
			buckets = buckets[len(buckets)-maxWindowBuckets:]
		}
		window.Buckets = buckets
	}

	if window.USD()+tolerance < before.USD() {
		overlap := window.Overlap
		window.Amount = before.Amount
		window.Overlap = window.Overlap || overlap
		window.Last, window.AtRead, window.Codes = before.Last, before.AtRead, before.Codes
		if !bucketPreserved && len(before.Buckets) > 0 {
			window.Buckets = slices.Clone(before.Buckets)
		}
		if window.Last <= window.Read {
			window.AtRead = window.USD()
		}
		window.Retained = true
	} else {
		if len(window.Buckets) == 0 && len(before.Buckets) > 0 {
			window.Buckets = slices.Clone(before.Buckets)
		}
		if before.Retained && !bucketPreserved {
			complete := !window.Incomplete && !window.Overlap && !window.Conflict && window.Unpriced == 0
			if hasBothBuckets {
				window.Retained = window.Retained || !complete
			} else {
				matches := before.Last > 0 && window.Last == before.Last && window.CoverageFrom == before.CoverageFrom &&
					slices.Equal(window.Codes, before.Codes) && math.Abs(window.Input-before.Input) <= tolerance &&
					math.Abs(window.Output-before.Output) <= tolerance && math.Abs(window.Cache-before.Cache) <= tolerance &&
					sameModels(window.Models, before.Models)
				window.Retained = window.Retained || !matches || !complete
			}
		}
	}
	window.Incomplete = window.Incomplete || window.Retained
}

func sameModels(left, right []ModelAmount) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].Model != right[index].Model ||
			math.Abs(left[index].Input-right[index].Input) > 1e-7 ||
			math.Abs(left[index].Output-right[index].Output) > 1e-7 ||
			math.Abs(left[index].Cache-right[index].Cache) > 1e-7 ||
			left[index].Unpriced != right[index].Unpriced {
			return false
		}
	}
	return true
}

func (cycle *period) put(member string, at int64, window Window) {
	cycle.putDevice(member, defaultDeviceID, at, window)
}

func (cycle *period) putDevice(member, deviceID string, at int64, window Window) bool {
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	if cycle.Entries == nil {
		cycle.Entries = map[string]sample{}
	}
	if cycle.DeviceEntries == nil {
		cycle.DeviceEntries = map[string]map[string]sample{}
	}
	devs := cycle.DeviceEntries[member]
	if devs == nil {
		devs = map[string]sample{}
		if legacy, ok := cycle.Entries[member]; ok {
			devs[defaultDeviceID] = legacy
		}
		cycle.DeviceEntries[member] = devs
	}
	before := devs[deviceID]
	if at <= before.At || window.Read < before.Read {
		return false
	}
	window.retain(before.Window)
	devs[deviceID] = sample{at, window}
	cycle.Entries[member] = mergeDeviceSamples(devs)
	cycle.Recovered = cycle.Recovered || window.Recovered
	if cycle.FirstRead == 0 {
		cycle.FirstRead = window.Read
	}
	switch {
	case window.Read < cycle.Read:
		if *window.Used > cycle.Used && !window.Conflict {
			cycle.Recovered = true
		}
	case window.Read == cycle.Read:
		cycle.Conflict = cycle.Conflict || window.Conflict || cycle.Used != *window.Used
	case window.Conflict:
		cycle.Conflict = true
	default:
		cycle.Recovered = cycle.Recovered || *window.Used < cycle.Used
		cycle.Used = *window.Used
		cycle.Read = window.Read
		cycle.Conflict = false
	}
	return true
}

func cycleClosingEstimate(cycle period) float64 {
	if cycle.Used <= 0 || cycle.Used > 100 || math.IsNaN(cycle.Used) || math.IsInf(cycle.Used, 0) {
		return 0
	}
	if cycle.Recovered && cycle.Used < 1 {
		return 0
	}
	var atReadSum, totalUSD float64
	for _, entry := range cycle.Entries {
		totalUSD += entry.USD()
		switch {
		case cycle.Read > 0 && entry.Read == cycle.Read:
			atReadSum += entry.AtRead
		case cycle.Read > 0 && entry.Last <= cycle.Read:
			atReadSum += entry.USD()
		}
	}
	if atReadSum > 0 {
		return math.Round((atReadSum/(cycle.Used/100.0))*100) / 100
	}
	if totalUSD > 0 {
		return math.Round((totalUSD/(cycle.Used/100.0))*100) / 100
	}
	return 0
}

func (book *ledger) advance(next period) {
	cycle := book.Current
	end := min(cycle.Reset, next.Reset-weekMS)
	past := archive{Start: cycle.Reset - weekMS, End: end, Entries: map[string]sample{}, Estimate: cycleClosingEstimate(cycle)}
	for member := range cycle.Entries {
		for devID, entry := range cycle.memberDevices(member) {
			past.recordDevice(member, devID, entry)
		}
	}
	for member := range next.Entries {
		for devID, entry := range next.memberDevices(member) {
			for _, closed := range entry.Previous {
				if past.Start == closed.Start && past.End == closed.End {
					past.recordDevice(member, devID, sample{At: entry.At, Window: Window{Amount: closed.Amount}})
				}
			}
		}
	}
	book.History = append([]archive{past}, book.History...)
	book.History = book.History[:min(len(book.History), historyLimit)]
	book.Current = next
	book.Pending = nil
}

func (past *archive) record(member string, entry sample) {
	past.recordDevice(member, defaultDeviceID, entry)
}

func (past *archive) recordDevice(member, deviceID string, entry sample) {
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	if past.Entries == nil {
		past.Entries = map[string]sample{}
	}
	if past.DeviceEntries == nil {
		past.DeviceEntries = map[string]map[string]sample{}
	}
	devs := past.DeviceEntries[member]
	if devs == nil {
		devs = map[string]sample{}
		if legacy, ok := past.Entries[member]; ok {
			devs[defaultDeviceID] = legacy
		}
		past.DeviceEntries[member] = devs
	}
	before := devs[deviceID]
	if entry.At <= before.At || entry.Last >= past.End {
		return
	}
	entry.retain(before.Window)
	amount := entry.Amount
	amount.Incomplete = amount.Incomplete || entry.At < past.End
	devs[deviceID] = sample{At: entry.At, Window: Window{Amount: amount}}
	past.Entries[member] = mergeDeviceSamples(devs)
}

func (book *ledger) accept(member string, at int64, window Window) {
	book.acceptDevice(member, defaultDeviceID, at, window)
}

func (book *ledger) acceptDevice(member, deviceID string, at int64, window Window) bool {
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	cycle := &book.Current
	start := window.Reset - weekMS
	if devs := cycle.memberDevices(member); devs != nil {
		if at <= devs[deviceID].At && window.Reset >= cycle.Reset {
			return false
		}
	}
	accepted := false
	switch {
	case window.Reset < cycle.Reset:
		if window.Read > cycle.Read && window.Read >= cycle.Reset-weekMS {
			cycle.Conflict = true
		}
		for index := range book.History {
			past := &book.History[index]
			if past.Start == start && window.Read < past.End && at < past.End {
				past.recordDevice(member, deviceID, sample{at, window})
			}
		}
		return false
	case window.Reset == cycle.Reset:
		if pending := book.Pending; pending != nil && window.Read >= pending.Reset-weekMS {
			if window.Read <= pending.Read || window.Conflict {
				return false
			}
			book.Pending = nil
		}
		accepted = cycle.putDevice(member, deviceID, at, window)
	case window.Conflict || window.Read <= cycle.Read:
		return false
	case start >= cycle.Reset:
		next := newPeriod(window.Reset)
		accepted = next.putDevice(member, deviceID, at, window)
		book.advance(next)
	case start <= cycle.Read || window.Reset-cycle.Reset <= int64(5*time.Minute/time.Millisecond):
		cycle.Conflict = true
		return false
	default:
		pending := book.Pending
		if pending == nil || pending.Reset != window.Reset {
			if pending != nil && pending.Read >= window.Read {
				return false
			}
			next := newPeriod(window.Reset)
			book.Pending = &next
			pending = &next
		}
		pending.putDevice(member, deviceID, at, window)
		if pending.Conflict || pending.Recovered || pending.Used >= cycle.Used {
			return false
		}
		if len(pending.Entries) > 1 || pending.Read-pending.FirstRead >= int64(5*time.Minute/time.Millisecond) {
			book.advance(*pending)
			accepted = true
		}
	}
	for _, closed := range window.Previous {
		for index := range book.History {
			past := &book.History[index]
			if past.Start == closed.Start && past.End == closed.End {
				past.recordDevice(member, deviceID, sample{At: at, Window: Window{Amount: closed.Amount}})
			}
		}
	}
	return accepted
}

func (past archive) summary(group *group) Closed {
	closed := Closed{Start: past.Start, End: past.End, Estimate: past.Estimate}
	for _, member := range group.Members {
		if member.ViewOnly {
			continue
		}
		entry, found := past.Entries[digest(member.Name)]
		if !found || past.Uncertain {
			closed.Incomplete = true
			continue
		}
		closed.add(entry.Amount)
	}
	return closed
}

func (book *ledger) report(name string, group *group, now int64) Pool {
	return book.reportWithFresh(name, group, now, freshMS)
}

func (book *ledger) reportWithFresh(name string, group *group, now int64, fresh int64) Pool {
	cycle := book.Current
	pool := Pool{Name: name, Start: cycle.Reset - weekMS, Reset: cycle.Reset, Read: cycle.Read, History: []Closed{}, Members: []Member{}}
	if now >= cycle.Reset {
		past := archive{Start: pool.Start, End: cycle.Reset, Entries: cycle.Entries, Uncertain: book.Pending != nil, Estimate: cycleClosingEstimate(cycle)}
		closed := past.summary(group)
		pool.History = append(pool.History, closed)
		pool.Start, pool.Reset, pool.Read = 0, 0, 0
		pool.Reason = "expired"
	}
	for _, past := range book.History {
		if len(pool.History) == historyLimit {
			break
		}
		pool.History = append(pool.History, past.summary(group))
	}
	if pool.Reason != "" {
		return pool
	}
	if book.Pending != nil {
		pool.Start = 0
		pool.Reason = "boundary"
		pool.Total.Incomplete = true
		return pool
	}
	var entries []sample
	var maxLastMS int64
	for _, person := range group.Members {
		memberKey := digest(person.Name)
		entry, found := cycle.Entries[memberKey]
		member := Member{Name: person.Name}
		if person.ViewOnly {
			member.Coverage, member.Reasons = "exempt", []string{"exempt"}
			pool.Members = append(pool.Members, member)
			continue
		}
		member.At, member.Codes, member.Amount = entry.At, entry.Codes, entry.Amount
		if len(entry.Buckets) > 0 {
			member.buckets = slices.Clone(entry.Buckets)
		}
		if found {
			if devs := cycle.memberDevices(memberKey); len(devs) > 0 {
				member.DeviceCount = len(devs)
				devList := make([]MemberDeviceUsage, 0, len(devs))
				for devID, devSample := range devs {
					devList = append(devList, MemberDeviceUsage{
						DeviceID:     devID,
						Label:        displayDeviceLabel(devID, ""),
						USD:          math.Round(devSample.USD()*10000) / 10000,
						TotalTokens:  devSample.TotalTokens(),
						LastReportAt: devSample.At,
						amount:       devSample.Amount,
					})
				}
				slices.SortFunc(devList, func(left, right MemberDeviceUsage) int {
					if diff := cmp.Compare(right.USD, left.USD); diff != 0 {
						return diff
					}
					return cmp.Compare(left.DeviceID, right.DeviceID)
				})
				member.Devices = devList
			}
		}
		member.Coverage, member.Reasons = memberCoverage(entry, found, cycle, now, fresh)
		member.Incomplete = member.Coverage != "complete" && member.Coverage != "exempt"
		pool.Total.add(member.Amount)
		pool.Members = append(pool.Members, member)
		entries = append(entries, entry)
		if entry.Last > maxLastMS {
			maxLastMS = entry.Last
		}
	}
	if maxLastMS > 0 {
		pool.LastUsageAt = maxLastMS / 1000
	}
	pool.Coverage, pool.Issues = poolCoverage(pool.Members)
	slices.SortFunc(entries, func(left, right sample) int { return cmp.Compare(right.Read, left.Read) })
	for _, entry := range entries {
		if entry.Conflict {
			cycle.Conflict = true
		}
	}
	switch {
	case cycle.Conflict:
		pool.Reason = "conflict"
	case cycle.Read > now || now-cycle.Read > fresh:
		pool.Reason = "stale"
	default:
		pool.Used = &cycle.Used
		if pool.Read > 0 {
			pool.QuotaReadAt = pool.Read / 1000
			if pool.QuotaSource == "" {
				pool.QuotaSource = "member"
			}
		}
		switch {
		case cycle.Recovered:
			pool.Reason = "recovered"
		case pool.Total.Unpriced > 0:
			pool.Reason = "unpriced"
		case pool.Total.Incomplete || len(entries) != len(group.Members):
			pool.Reason = "coverage"
		case cycle.Used < 5 || pool.Total.USD() == 0:
			pool.Reason = "low"
		default:
			pool.estimate(entries, now, fresh)
		}
		if pool.AtRead == 0 && pool.Read > 0 {
			var atRead float64
			aligned := true
			for _, entry := range entries {
				switch {
				case entry.Read == pool.Read:
					atRead += entry.AtRead
				case entry.Last <= pool.Read:
					atRead += entry.USD()
				default:
					aligned = false
				}
			}
			if aligned && atRead > 0 {
				pool.AtRead = atRead
			}
		}
	}
	return pool
}

func memberCoverage(entry sample, found bool, cycle period, now int64, fresh int64) (string, []string) {
	if !found || entry.At > now {
		return "waiting", []string{"waiting"}
	}
	if now-entry.At > fresh {
		return "stale", []string{"stale"}
	}
	var reasons []string
	if entry.Overlap {
		reasons = append(reasons, "overlap")
	}
	if entry.Retained {
		reasons = append(reasons, "retained")
	}
	if entry.CoverageFrom > 0 && cycle.Reset-weekMS < entry.CoverageFrom {
		reasons = append(reasons, "coverage-start")
	}
	if entry.Unpriced > 0 {
		reasons = append(reasons, "unpriced")
	}
	if entry.Incomplete && len(reasons) == 0 {
		reasons = append(reasons, "coverage")
	}
	if len(reasons) > 0 {
		return "partial", reasons
	}
	return "complete", nil
}

func poolCoverage(members []Member) (string, []string) {
	tracked := 0
	partial := false
	var issues []string
	seen := map[string]bool{}
	for _, member := range members {
		if member.Coverage == "exempt" {
			continue
		}
		tracked++
		if member.Coverage != "complete" {
			partial = true
		}
		for _, reason := range member.Reasons {
			if reason == "exempt" || seen[reason] {
				continue
			}
			seen[reason] = true
			issues = append(issues, reason)
		}
	}
	if tracked == 0 {
		return "exempt", []string{"exempt"}
	}
	if partial || len(issues) > 0 {
		return "partial", issues
	}
	return "complete", nil
}

func (pool *Pool) estimate(entries []sample, now int64, fresh int64) {
	for _, candidate := range entries {
		if candidate.Read > now || now-candidate.Read > fresh || *candidate.Used < 5 {
			continue
		}
		var amount float64
		aligned := true
		for _, entry := range entries {
			switch {
			case entry.Read == candidate.Read:
				if *entry.Used != *candidate.Used {
					aligned = false
				}
				amount += entry.AtRead
			case entry.Last <= candidate.Read && entry.At >= candidate.Read:
				amount += entry.USD()
			default:
				aligned = false
			}
		}
		if aligned && amount > 0 {
			pool.Read, pool.Used = candidate.Read, candidate.Used
			pool.AtRead, pool.Estimate = amount, amount*100 / *candidate.Used
			return
		}
	}
	pool.Reason = "cutoff"
}
