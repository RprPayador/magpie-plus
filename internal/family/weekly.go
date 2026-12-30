package family

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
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
	RevokedAt       int64 `json:"revokedAt,omitempty"`
	BackfillFrom    int64 `json:"backfillFrom,omitempty"`
	frozen          bool
	atReadGrace     bool
	atReadUnaligned bool
	overlapDeduped  bool
}

type period struct {
	Reset           int64
	CycleFloorMS    int64 `json:"cycleFloorMs,omitempty"`
	Entries         map[string]sample
	DeviceEntries   map[string]map[string]sample `json:",omitempty"`
	FirstRead       int64
	Read            int64
	Used            float64
	Conflict        bool
	Recovered       bool
	PendingLowAt    int64   `json:"pendingLowAt,omitempty"`
	PendingLowMin   float64 `json:"pendingLowMin,omitempty"`
	PendingHighRead int64   `json:"pendingHighRead,omitempty"`
	PendingHighUsed float64 `json:"pendingHighUsed,omitempty"`
}

func (cycle *period) clearPendingEarlyReset() {
	cycle.PendingLowAt = 0
	cycle.PendingLowMin = 0
	cycle.PendingHighRead = 0
	cycle.PendingHighUsed = 0
}

func (cycle period) hasValidPendingEarlyReset() bool {
	return cycle.PendingLowAt > 0 && cycle.PendingHighRead > 0 && cycle.PendingHighUsed > 0
}

type archive struct {
	Start, End    int64
	Reset         int64   `json:"reset,omitempty"`
	Reason        string  `json:"reason,omitempty"`
	PrevUsed      float64 `json:"prevUsed,omitempty"`
	Entries       map[string]sample
	DeviceEntries map[string]map[string]sample `json:",omitempty"`
	Uncertain     bool
	Estimate      float64          `json:"estimate,omitempty"`
	Members       []ArchivedMember `json:"members,omitempty"`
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
	return mergeDeviceSamplesWithFresh(devices, freshMS)
}

func mergeDeviceSamplesWithFresh(devices map[string]sample, fresh int64) sample {
	if fresh <= 0 {
		fresh = freshMS
	}
	if len(devices) == 0 {
		return sample{}
	}
	if len(devices) == 1 {
		for _, only := range devices {
			return cloneSample(only)
		}
	}
	devices = dedupRevokedOverlapDevices(devices)
	devices = bridgeRevokedCoverage(devices, fresh)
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

	// Compute aligned AtRead across all contributing devices.
	// Every device must cover the target timestamp (or be within the fresh sync
	// window) so an offline secondary device cannot pollute merged.AtRead even
	// when merged.Read <= 0.
	devList := make([]MemberDeviceUsage, 0, len(devIDs))
	for _, devID := range devIDs {
		devList = append(devList, memberDeviceUsageFromSample(devID, devices[devID]))
	}
	if merged.Read > 0 {
		sumAtRead, aligned, usedGrace := alignDevicesAtRead(devList, merged.Read, fresh)
		if !aligned {
			merged.AtRead = 0
			merged.atReadUnaligned = true
			merged.atReadGrace = false
			return merged
		}
		if sumAtRead > merged.USD() {
			sumAtRead = merged.USD()
		}
		merged.AtRead = sumAtRead
		merged.atReadGrace = usedGrace
		return merged
	}
	if merged.At <= 0 {
		merged.AtRead = 0
		merged.atReadUnaligned = true
		merged.atReadGrace = false
		return merged
	}
	_, aligned, usedGrace := alignDevicesAtRead(devList, merged.At, fresh)
	if !aligned {
		merged.AtRead = 0
		merged.atReadUnaligned = true
		merged.atReadGrace = false
		return merged
	}
	merged.AtRead = 0
	merged.atReadGrace = usedGrace
	return merged
}

func memberDeviceUsageFromSample(devID string, devSample sample) MemberDeviceUsage {
	var buckets []UsageBucket
	if len(devSample.Buckets) > 0 {
		buckets = slices.Clone(devSample.Buckets)
	}
	return MemberDeviceUsage{
		DeviceID:       devID,
		Label:          displayDeviceLabel(devID, ""),
		USD:            math.Round(devSample.USD()*10000) / 10000,
		TotalTokens:    devSample.TotalTokens(),
		Unpriced:       devSample.Unpriced,
		UnpricedModels: UnpricedModelCounts(devSample.Models),
		LastReportAt:   devSample.At,
		RevokedAt:      devSample.RevokedAt,
		amount:         cloneAmount(devSample.Amount),
		read:           devSample.Read,
		atRead:         devSample.AtRead,
		lastUsageAt:    devSample.Last,
		buckets:        buckets,
		frozen:         devSample.frozen || devSample.RevokedAt > 0,
		backfillFrom:   devSample.BackfillFrom,
	}
}

// alignDevicesAtRead dynamically computes per-device aligned USD at target
// readMS using the policy freshness window. Every active device must either
// cover readMS or be within fresh of readMS (marking grace). Revoked/frozen
// devices are exempt from real-time freshness checks because they can no
// longer produce new spend.
func alignDevicesAtRead(devices []MemberDeviceUsage, readMS int64, fresh int64) (float64, bool, bool) {
	if len(devices) == 0 || readMS <= 0 {
		return 0, false, false
	}
	if fresh <= 0 {
		fresh = freshMS
	}
	var sum float64
	usedGrace := false
	alignedCount := 0
	for _, d := range devices {
		if d.presenceOnly {
			continue
		}
		alignedCount++
		if d.LastReportAt <= 0 {
			return 0, false, false
		}
		devUSD := d.effectiveUSD()
		isFrozen := d.frozen || d.RevokedAt > 0
		if d.LastReportAt < readMS {
			if !isFrozen {
				if readMS-d.LastReportAt > fresh {
					return 0, false, false
				}
				usedGrace = true
			}
			if d.read == readMS && d.atRead >= 0 && d.atRead <= devUSD+1e-6 {
				sum += d.atRead
			} else if d.lastUsageAt <= readMS {
				sum += devUSD
			} else if len(d.buckets) > 0 {
				var bSum float64
				for _, b := range d.buckets {
					if b.At*1000 <= readMS {
						bSum += b.USD()
					}
				}
				if bSum > devUSD {
					bSum = devUSD
				}
				sum += bSum
			} else {
				return 0, false, false
			}
			continue
		}
		// d.LastReportAt >= readMS: device reported at or after readMS.
		switch {
		case d.read == readMS && d.atRead >= 0 && d.atRead <= devUSD+1e-6:
			sum += d.atRead
		case d.LastReportAt == readMS:
			sum += devUSD
		case devUSD == 0:
			// No spend on this device.
		case d.lastUsageAt > 0 && d.lastUsageAt <= readMS:
			sum += devUSD
		case len(d.buckets) > 0:
			var bSum float64
			for _, b := range d.buckets {
				if b.At*1000 <= readMS {
					bSum += b.USD()
				}
			}
			if bSum > devUSD {
				bSum = devUSD
			}
			sum += bSum
		default:
			return 0, false, false
		}
	}
	if alignedCount == 0 {
		return 0, false, false
	}
	return math.Round(sum*10000) / 10000, true, usedGrace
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
			// Preserve per-model breakdown deficits from before.Models when earlier
			// buckets were retained, capping additions to the USD gap so renamed
			// models can never be double-counted.
			if len(before.Models) > 0 {
				gap := window.USD() - modelsUSD(window.Models)
				if gap > 0.005 {
					curByKey := make(map[string]ModelAmount, len(window.Models))
					for _, wm := range window.Models {
						key := strings.ToLower(strings.TrimSpace(wm.Model))
						if key != "" {
							curByKey[key] = wm
						}
					}
					type modelDeficit struct {
						model string
						part  Amount
					}
					var deficits []modelDeficit
					var deficitSum float64
					for _, bm := range before.Models {
						key := strings.ToLower(strings.TrimSpace(bm.Model))
						if key == "" {
							continue
						}
						wm := curByKey[key]
						inD := max(0.0, bm.Input-wm.Input)
						outD := max(0.0, bm.Output-wm.Output)
						cacheD := max(0.0, bm.Cache-wm.Cache)
						dUSD := inD + outD + cacheD
						if dUSD <= tolerance {
							continue
						}
						deficits = append(deficits, modelDeficit{
							model: bm.Model,
							part: Amount{
								Input:        inD,
								Output:       outD,
								Cache:        cacheD,
								InputTokens:  max(int64(0), bm.InputTokens-wm.InputTokens),
								OutputTokens: max(int64(0), bm.OutputTokens-wm.OutputTokens),
								CacheTokens:  max(int64(0), bm.CacheTokens-wm.CacheTokens),
								Retained:     true,
							},
						})
						deficitSum += dUSD
					}
					if len(deficits) > 0 && deficitSum > tolerance {
						scale := 1.0
						if deficitSum > gap {
							scale = gap / deficitSum
						}
						window.Models = slices.Clone(window.Models)
						for _, d := range deficits {
							part := d.part
							if scale < 1.0 {
								part.Input *= scale
								part.Output *= scale
								part.Cache *= scale
								part.InputTokens = int64(math.Round(float64(part.InputTokens) * scale))
								part.OutputTokens = int64(math.Round(float64(part.OutputTokens) * scale))
								part.CacheTokens = int64(math.Round(float64(part.CacheTokens) * scale))
							}
							window.Amount.addModel(d.model, part)
						}
					}
				}
			}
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
		window.Amount = cloneAmount(before.Amount)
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
		if len(window.Models) == 0 && len(before.Models) > 0 {
			window.Models = slices.Clone(before.Models)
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

func clipWindowUsageSince(w Window, usageSince int64) (Window, bool) {
	return clipWindowUsageSinceWithFloor(w, usageSince, 0)
}

func clipWindowUsageSinceWithFloor(w Window, usageSince, poolFloorMS int64) (Window, bool) {
	effSince := max(usageSince, poolFloorMS)
	if effSince <= 0 {
		return w, false
	}
	const tolerance = 1e-7
	clipped := false
	if len(w.Previous) > 0 {
		keptPrev := make([]Closed, 0, len(w.Previous))
		for _, prev := range w.Previous {
			if prev.End <= effSince {
				clipped = true
				continue
			}
			keptPrev = append(keptPrev, prev)
		}
		w.Previous = keptPrev
	}
	if len(w.Buckets) > 0 {
		bucketDurMS := int64(BucketSeconds) * 1000
		kept := make([]UsageBucket, 0, len(w.Buckets))
		var droppedUSD float64
		droppedCount := 0
		for _, b := range w.Buckets {
			if isBucketBeforeEarlyResetFloor(b.At, poolFloorMS) || (usageSince > 0 && b.At*1000+bucketDurMS <= usageSince) {
				droppedUSD += b.USD()
				droppedCount++
				continue
			}
			kept = append(kept, b)
		}
		if droppedCount > 0 || droppedUSD > 0.005 {
			clipped = true
			var inUSD, outUSD, cacheUSD, atReadUSD float64
			var inTok, outTok, cacheTok int64
			for _, b := range kept {
				inUSD += b.Input
				outUSD += b.Output
				cacheUSD += b.Cache
				inTok += b.InputTokens
				outTok += b.OutputTokens
				cacheTok += b.CacheTokens
				if w.Read > 0 && b.At*1000 <= w.Read {
					atReadUSD += b.USD()
				}
			}
			w.Input = inUSD
			w.Output = outUSD
			w.Cache = cacheUSD
			w.InputTokens = inTok
			w.OutputTokens = outTok
			w.CacheTokens = cacheTok
			clippedTotal := w.USD()
			if atReadUSD > clippedTotal {
				atReadUSD = clippedTotal
			}
			if w.Read > 0 {
				w.AtRead = atReadUSD
			} else {
				w.AtRead = 0
			}
			w.Unpriced = 0
			if len(w.Models) > 0 {
				var modelSum float64
				hasModelUnpriced := false
				for _, m := range w.Models {
					modelSum += m.USD()
					if m.Unpriced > 0 {
						hasModelUnpriced = true
					}
				}
				if clippedTotal <= tolerance || modelSum > clippedTotal*1.05+0.01 {
					w.Models = nil
				} else if hasModelUnpriced {
					cleaned := make([]ModelAmount, len(w.Models))
					copy(cleaned, w.Models)
					for i := range cleaned {
						cleaned[i].Unpriced = 0
					}
					w.Models = cleaned
				}
			}
			w.Buckets = kept
			if len(kept) == 0 {
				w.Last = 0
			}
			w.Retained = false
			if w.CoverageFrom < effSince {
				w.CoverageFrom = effSince
			}
			effWeekFloor := w.Reset - weekMS
			if poolFloorMS > effWeekFloor {
				effWeekFloor = poolFloorMS
			}
			w.Incomplete = (w.Reset > 0 && effWeekFloor < w.CoverageFrom) || w.Overlap || w.Retained
		}
		return w, clipped
	}
	if w.Last > 0 && w.Last < effSince {
		clipped = true
		w.Amount = Amount{}
		w.AtRead = 0
		w.Last = 0
		if w.CoverageFrom < effSince {
			w.CoverageFrom = effSince
		}
		effWeekFloor := w.Reset - weekMS
		if poolFloorMS > effWeekFloor {
			effWeekFloor = poolFloorMS
		}
		w.Incomplete = (w.Reset > 0 && effWeekFloor < w.CoverageFrom) || w.Overlap
	}
	return w, clipped
}

func clipSampleUsageSinceWithFloor(s sample, usageSince, poolFloorMS int64) (sample, bool) {
	if usageSince <= 0 && poolFloorMS <= 0 {
		return s, false
	}
	copied := cloneSample(s)
	w, clipped := clipWindowUsageSinceWithFloor(copied.Window, usageSince, poolFloorMS)
	copied.Window = w
	return copied, clipped
}

func clipSampleUsageSince(s sample, usageSince int64) (sample, bool) {
	if usageSince <= 0 {
		return s, false
	}
	copied := cloneSample(s)
	w, clipped := clipWindowUsageSince(copied.Window, usageSince)
	copied.Window = w
	return copied, clipped
}

func hasResidualBucketFrom(buckets []UsageBucket, fromMS int64) bool {
	const tolerance = 1e-7
	for _, b := range buckets {
		if b.At*1000 >= fromMS && (b.USD() > tolerance || b.TotalTokens() > 0) {
			return true
		}
	}
	return false
}

func deductOverlappingBuckets(s sample, contrib map[int64]UsageBucket) (sample, bool) {
	if len(s.Buckets) == 0 || len(contrib) == 0 {
		return s, false
	}
	const tolerance = 1e-7
	copied := cloneSample(s)
	kept := make([]UsageBucket, 0, len(copied.Buckets))
	deducted := false
	for _, b := range copied.Buckets {
		c, hasContrib := contrib[b.At]
		if !hasContrib || (b.USD() <= tolerance && b.TotalTokens() == 0) {
			kept = append(kept, b)
			continue
		}
		rem := b
		rem.Input = max(0.0, b.Input-c.Input)
		rem.Output = max(0.0, b.Output-c.Output)
		rem.Cache = max(0.0, b.Cache-c.Cache)
		rem.InputTokens = max(int64(0), b.InputTokens-c.InputTokens)
		rem.OutputTokens = max(int64(0), b.OutputTokens-c.OutputTokens)
		rem.CacheTokens = max(int64(0), b.CacheTokens-c.CacheTokens)
		if rem.Input < b.Input || rem.Output < b.Output || rem.Cache < b.Cache ||
			rem.InputTokens < b.InputTokens || rem.OutputTokens < b.OutputTokens || rem.CacheTokens < b.CacheTokens {
			deducted = true
		}
		if rem.USD() <= tolerance && rem.TotalTokens() == 0 {
			continue
		}
		kept = append(kept, rem)
	}
	if !deducted {
		return s, false
	}
	var inUSD, outUSD, cacheUSD, atReadUSD float64
	var inTok, outTok, cacheTok int64
	var maxBucketAt int64
	for _, b := range kept {
		inUSD += b.Input
		outUSD += b.Output
		cacheUSD += b.Cache
		inTok += b.InputTokens
		outTok += b.OutputTokens
		cacheTok += b.CacheTokens
		if copied.Read > 0 && b.At*1000 <= copied.Read {
			atReadUSD += b.USD()
		}
		if b.At > maxBucketAt {
			maxBucketAt = b.At
		}
	}
	copied.Input = inUSD
	copied.Output = outUSD
	copied.Cache = cacheUSD
	copied.InputTokens = inTok
	copied.OutputTokens = outTok
	copied.CacheTokens = cacheTok
	clippedTotal := copied.USD()
	if atReadUSD > clippedTotal {
		atReadUSD = clippedTotal
	}
	if copied.Read > 0 {
		copied.AtRead = atReadUSD
	} else {
		copied.AtRead = 0
	}
	copied.Unpriced = 0
	if len(copied.Models) > 0 {
		var modelSum float64
		hasModelUnpriced := false
		for _, m := range copied.Models {
			modelSum += m.USD()
			if m.Unpriced > 0 {
				hasModelUnpriced = true
			}
		}
		if clippedTotal <= tolerance || modelSum > clippedTotal*1.05+0.01 {
			copied.Models = nil
		} else if hasModelUnpriced {
			cleaned := make([]ModelAmount, len(copied.Models))
			copy(cleaned, copied.Models)
			for i := range cleaned {
				cleaned[i].Unpriced = 0
			}
			copied.Models = cleaned
		}
	}
	copied.Buckets = kept
	copied.Retained = false
	if len(kept) == 0 {
		copied.Last = 0
		copied.CoverageFrom = 0
		copied.Incomplete = false
		copied.Overlap = false
		copied.Models = nil
	} else {
		bucketEnd := maxBucketAt*1000 + int64(BucketSeconds)*1000 - 1
		if copied.Last <= 0 || copied.Last > bucketEnd {
			copied.Last = bucketEnd
		}
	}
	copied.overlapDeduped = true
	return copied, true
}

// dedupRevokedOverlapDevices deducts overlapping 30-minute buckets from
// revoked/frozen transition devices using the actual amounts and tokens
// reported by matching active backfill devices within [BackfillFrom, ∞).
// Uncovered buckets on revoked devices are preserved in full, active devices
// are never deduplicated against each other, and raw DeviceEntries on disk are
// never mutated.
func dedupRevokedOverlapDevices(devs map[string]sample) map[string]sample {
	if len(devs) < 2 {
		return devs
	}
	const tolerance = 1e-7
	type backfillEntry struct {
		devID string
		s     sample
	}
	devIDs := slices.Sorted(maps.Keys(devs))
	var backfillDevs []backfillEntry
	for _, devID := range devIDs {
		s := devs[devID]
		if s.RevokedAt == 0 && !s.frozen && s.BackfillFrom > 0 && s.At > 0 && len(s.Buckets) > 0 {
			backfillDevs = append(backfillDevs, backfillEntry{devID: devID, s: s})
		}
	}
	if len(backfillDevs) == 0 {
		return devs
	}
	var out map[string]sample
	ensureOut := func() {
		if out != nil {
			return
		}
		out = make(map[string]sample, len(devs))
		for k, v := range devs {
			out[k] = v
		}
	}
	for _, devID := range devIDs {
		oldDev := devs[devID]
		if (oldDev.RevokedAt == 0 && !oldDev.frozen) || oldDev.overlapDeduped || len(oldDev.Buckets) == 0 {
			continue
		}
		oldBucketSet := make(map[int64]bool, len(oldDev.Buckets))
		for _, b := range oldDev.Buckets {
			if b.USD() > tolerance || b.TotalTokens() > 0 {
				oldBucketSet[b.At] = true
			}
		}
		if len(oldBucketSet) == 0 {
			continue
		}
		newContrib := make(map[int64]UsageBucket)
		var matchedBackfills []backfillEntry
		for _, bd := range backfillDevs {
			newDev := bd.s
			if oldDev.RevokedAt > 0 && newDev.At < oldDev.RevokedAt {
				continue
			}
			overlapped := false
			for _, b := range newDev.Buckets {
				if b.At*1000 < newDev.BackfillFrom || (b.USD() <= 0 && b.TotalTokens() <= 0) {
					continue
				}
				c := newContrib[b.At]
				c.At = b.At
				c.Input += b.Input
				c.Output += b.Output
				c.Cache += b.Cache
				c.InputTokens += b.InputTokens
				c.OutputTokens += b.OutputTokens
				c.CacheTokens += b.CacheTokens
				newContrib[b.At] = c
				if oldBucketSet[b.At] {
					overlapped = true
				}
			}
			if overlapped {
				matchedBackfills = append(matchedBackfills, bd)
			}
		}
		if len(matchedBackfills) == 0 {
			continue
		}
		deducted, didDeduct := deductOverlappingBuckets(oldDev, newContrib)
		if !didDeduct {
			continue
		}
		ensureOut()
		out[devID] = deducted
		// Bridge coverage continuity from the revoked device into a matching
		// backfill device only when the backfill fully covered every non-zero
		// historical bucket of the revoked device in [BackfillFrom, ∞).
		for _, bd := range matchedBackfills {
			if hasResidualBucketFrom(deducted.Buckets, bd.s.BackfillFrom) {
				continue
			}
			nd := out[bd.devID]
			if nd.CoverageFrom > 0 && (oldDev.CoverageFrom == 0 && !oldDev.Incomplete || (oldDev.CoverageFrom > 0 && oldDev.CoverageFrom < nd.CoverageFrom)) {
				nd = cloneSample(nd)
				nd.CoverageFrom = oldDev.CoverageFrom
				nd.Incomplete = (nd.Reset > 0 && nd.CoverageFrom > 0 && nd.Reset-weekMS < nd.CoverageFrom) || nd.Overlap || nd.Retained
				out[bd.devID] = nd
			}
		}
	}
	if out != nil {
		return out
	}
	return devs
}

// bridgeRevokedCoverage extends continuous coverage from a revoked/frozen
// predecessor device to an active successor device whose CoverageFrom begins
// within fresh of the predecessor's final activity/revocation timestamp.
func bridgeRevokedCoverage(devs map[string]sample, fresh int64) map[string]sample {
	if len(devs) < 2 {
		return devs
	}
	if fresh <= 0 {
		fresh = freshMS
	}
	var revoked []sample
	for _, s := range devs {
		if s.RevokedAt > 0 || s.frozen {
			revoked = append(revoked, s)
		}
	}
	if len(revoked) == 0 {
		return devs
	}
	var out map[string]sample
	for devID, s := range devs {
		if s.RevokedAt > 0 || s.frozen || s.CoverageFrom <= 0 {
			continue
		}
		bestCov := s.CoverageFrom
		bridged := false
		for _, oldDev := range revoked {
			oldEnd := max(oldDev.RevokedAt, oldDev.At)
			if oldEnd <= 0 || s.CoverageFrom > oldEnd+fresh {
				continue
			}
			if s.BackfillFrom > 0 && hasResidualBucketFrom(oldDev.Buckets, s.BackfillFrom) {
				continue
			}
			if oldDev.CoverageFrom == 0 && !oldDev.Incomplete {
				bestCov = 0
				bridged = true
				break
			}
			if oldDev.CoverageFrom > 0 && oldDev.CoverageFrom < bestCov {
				bestCov = oldDev.CoverageFrom
				bridged = true
			}
		}
		if !bridged {
			continue
		}
		if out == nil {
			out = make(map[string]sample, len(devs))
			for k, v := range devs {
				out[k] = v
			}
		}
		cp := cloneSample(s)
		cp.CoverageFrom = bestCov
		cp.Incomplete = (cp.Reset > 0 && cp.CoverageFrom > 0 && cp.Reset-weekMS < cp.CoverageFrom) || cp.Overlap || cp.Retained
		out[devID] = cp
	}
	if out != nil {
		return out
	}
	return devs
}

func mergeDeviceSamplesWithSince(devices map[string]sample, usageSince int64) sample {
	if len(devices) == 0 {
		return sample{}
	}
	devices = dedupRevokedOverlapDevices(devices)
	if usageSince <= 0 {
		return mergeDeviceSamples(devices)
	}
	cleaned := make(map[string]sample, len(devices))
	for devID, s := range devices {
		cs, _ := clipSampleUsageSince(s, usageSince)
		cleaned[devID] = cs
	}
	return mergeDeviceSamples(cleaned)
}

func (cycle *period) put(member string, at int64, window Window) {
	cycle.putDevice(member, defaultDeviceID, at, window)
}

func (cycle *period) putDevice(member, deviceID string, at int64, window Window) bool {
	return cycle.putDeviceWithSince(member, deviceID, at, window, 0)
}

func (cycle *period) putDeviceWithSince(member, deviceID string, at int64, window Window, usageSince int64) bool {
	return cycle.putDeviceWithSinceHoldWatermark(member, deviceID, at, window, usageSince, false)
}

func (cycle *period) putDeviceWithSinceHoldWatermark(member, deviceID string, at int64, window Window, usageSince int64, holdWatermark bool) bool {
	return cycle.putDeviceWithSinceHoldWatermarkAndBackfill(member, deviceID, at, window, usageSince, holdWatermark, 0)
}

func (cycle *period) putDeviceWithSinceHoldWatermarkAndBackfill(member, deviceID string, at int64, window Window, usageSince int64, holdWatermark bool, backfillFrom int64) bool {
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
	// Persist the full natural cycle inside book.Current without erasing pre-reset
	// buckets or models[]; only clip by the member's own join/order usageSince.
	// Early-reset boundaries (CycleFloorMS) are applied logically at read time.
	if usageSince > 0 {
		window, _ = clipWindowUsageSince(window, usageSince)
		before, _ = clipSampleUsageSince(before, usageSince)
		for devID, other := range devs {
			if devID == deviceID {
				continue
			}
			if cleaned, changed := clipSampleUsageSince(other, usageSince); changed {
				devs[devID] = cleaned
			}
		}
	}
	window.retain(before.Window)
	effBackfillFrom := backfillFrom
	if effBackfillFrom == 0 {
		effBackfillFrom = before.BackfillFrom
	}
	devs[deviceID] = sample{
		At:           at,
		Window:       window,
		RevokedAt:    before.RevokedAt,
		BackfillFrom: effBackfillFrom,
	}
	cycle.Entries[member] = mergeDeviceSamplesWithSince(devs, usageSince)
	if holdWatermark && !window.Conflict {
		return true
	}
	readFloor := earlyResetReadFloor(*cycle)
	if readFloor == 0 || window.Read >= readFloor {
		cycle.Recovered = cycle.Recovered || window.Recovered
	}
	if cycle.FirstRead == 0 {
		cycle.FirstRead = window.Read
	}
	switch {
	case window.Read < cycle.Read:
		if *window.Used > cycle.Used && !window.Conflict && (readFloor == 0 || window.Read >= readFloor) {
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

func (cycle period) clippedEntries() map[string]sample {
	return cycle.clippedEntriesWithGroup(nil)
}

func (cycle period) hasMultiDeviceEntries() bool {
	for _, devs := range cycle.DeviceEntries {
		if len(devs) > 1 {
			return true
		}
	}
	return false
}

func (cycle period) clippedEntriesWithGroup(groupSpec *group) map[string]sample {
	sinceByKey := memberSinceMap(groupSpec)
	if cycle.CycleFloorMS <= 0 && len(sinceByKey) == 0 && !cycle.hasMultiDeviceEntries() {
		return cycle.Entries
	}
	entries := make(map[string]sample, len(cycle.Entries))
	for memberKey, entry := range cycle.Entries {
		effSince := sinceByKey[memberKey]
		devs := cycle.memberDevices(memberKey)
		if len(devs) > 0 {
			deduped := dedupRevokedOverlapDevices(devs)
			if effSince <= 0 && cycle.CycleFloorMS <= 0 {
				entries[memberKey] = mergeDeviceSamples(deduped)
				continue
			}
			clipped := make(map[string]sample, len(deduped))
			for devID, s := range deduped {
				cs, _ := clipSampleUsageSinceWithFloor(s, effSince, cycle.CycleFloorMS)
				clipped[devID] = cs
			}
			entries[memberKey] = mergeDeviceSamples(clipped)
		} else if effSince > 0 || cycle.CycleFloorMS > 0 {
			entry, _ = clipSampleUsageSinceWithFloor(entry, effSince, cycle.CycleFloorMS)
			entries[memberKey] = entry
		} else {
			entries[memberKey] = entry
		}
	}
	return entries
}

func cycleClosingEstimate(cycle period) float64 {
	return cycleClosingEstimateWithGroup(cycle, nil)
}

func memberSinceMap(groupSpec *group) map[string]int64 {
	if groupSpec == nil {
		return nil
	}
	out := make(map[string]int64, len(groupSpec.Members))
	for _, m := range groupSpec.Members {
		if effSince := memberEffectiveUsageSince(groupSpec, m); effSince > 0 {
			out[digest(m.Name)] = effSince
		}
	}
	return out
}

func validArchivePrevUsed(used float64) bool {
	return used > 0 && used <= 100 && !math.IsNaN(used) && !math.IsInf(used, 0)
}

func cycleArchivePrevUsed(cycle period) float64 {
	if !validArchivePrevUsed(cycle.Used) {
		return 0
	}
	if cycle.Recovered && cycle.Used < 1 {
		return 0
	}
	return cycle.Used
}

func cycleClosingEstimateWithGroup(cycle period, groupSpec *group) float64 {
	prevUsed := cycleArchivePrevUsed(cycle)
	if prevUsed <= 0 {
		return 0
	}
	var atReadSum, totalUSD float64
	aligned := cycle.Read > 0
	for _, entry := range cycle.clippedEntriesWithGroup(groupSpec) {
		totalUSD += entry.USD()
		switch {
		case cycle.Read > 0 && entry.Read == cycle.Read:
			atReadSum += entry.AtRead
		case cycle.Read > 0 && entry.Last <= cycle.Read:
			atReadSum += entry.USD()
		default:
			aligned = false
		}
	}
	var est float64
	switch {
	case aligned && atReadSum > 0:
		est = roundMoney2(atReadSum / (prevUsed / 100.0))
	case totalUSD > 0:
		est = roundMoney2(totalUSD / (prevUsed / 100.0))
	default:
		return 0
	}
	if floorUSD := roundMoney2(totalUSD); est < floorUSD {
		est = floorUSD
	}
	return est
}

func sampleHasUsage(s sample) bool {
	return s.USD() > 0 || s.TotalTokens() > 0 || s.Unpriced > 0
}

func clipArchivedSampleUsageSince(s sample, usageSince int64) (sample, bool, bool, bool) {
	if usageSince <= 0 {
		return s, true, false, false
	}
	if len(s.Buckets) > 0 {
		cs, clipped := clipSampleUsageSince(s, usageSince)
		if sampleHasUsage(cs) {
			return cs, true, clipped, false
		}
		return sample{}, false, clipped, false
	}
	if !sampleHasUsage(s) {
		return sample{}, false, false, false
	}
	if s.Last > 0 && s.Last < usageSince {
		// Entire bucketless sample occurred before usageSince.
		return sample{}, false, true, false
	}
	if s.CoverageFrom > 0 && s.CoverageFrom < usageSince {
		// Explicit evidence that this bucketless sample started before
		// usageSince without per-bucket detail to split it: safely drop
		// the unproven cross-boundary total and mark incomplete.
		return sample{}, false, true, true
	}
	// Either CoverageFrom >= usageSince or a legacy bucketless archive
	// with omitted CoverageFrom == 0: preserve conservatively so
	// legitimate already-clipped archived spend is never wiped.
	return cloneSample(s), true, false, false
}

func clipArchivedMemberDevicesSince(devs map[string]sample, usageSince int64) (map[string]sample, sample, bool, bool) {
	if usageSince <= 0 || len(devs) == 0 {
		return devs, mergeDeviceSamples(devs), false, false
	}
	nextDevs := make(map[string]sample, len(devs))
	changed := false
	droppedUnproven := false
	for devID, s := range devs {
		cs, keep, devChanged, devDroppedUnproven := clipArchivedSampleUsageSince(s, usageSince)
		if devChanged {
			changed = true
		}
		if devDroppedUnproven {
			droppedUnproven = true
		}
		if keep {
			nextDevs[devID] = cs
		}
	}
	if !changed {
		return devs, mergeDeviceSamples(devs), false, false
	}
	var merged sample
	if len(nextDevs) > 0 {
		merged = mergeDeviceSamples(nextDevs)
	}
	if droppedUnproven {
		merged.Incomplete = true
	}
	return nextDevs, merged, true, droppedUnproven
}

func recomputeArchiveEstimateAfterClip(prevEstimate, prevUsed, beforeUSD, afterUSD float64, droppedUnproven bool) float64 {
	if math.IsNaN(prevEstimate) || math.IsInf(prevEstimate, 0) || prevEstimate < 0 {
		prevEstimate = 0
	}
	if validArchivePrevUsed(prevUsed) {
		if afterUSD > 0 {
			return roundMoney2(afterUSD / (prevUsed / 100.0))
		}
		return 0
	}
	if prevEstimate <= 0 {
		return 0
	}
	if afterUSD < beforeUSD-1e-6 {
		if afterUSD <= 0 || droppedUnproven || beforeUSD <= 0 || prevEstimate < beforeUSD-1e-6 {
			return 0
		}
		scaled := roundMoney2(prevEstimate * (afterUSD / beforeUSD))
		if floorUSD := roundMoney2(afterUSD); scaled < floorUSD {
			scaled = floorUSD
		}
		return scaled
	}
	return prevEstimate
}

func (past *archive) rawTotalUSD(groupSpec *group) float64 {
	var totalUSD float64
	if groupSpec != nil {
		for _, m := range groupSpec.Members {
			if m.ViewOnly {
				continue
			}
			if entry, ok := past.Entries[digest(m.Name)]; ok {
				totalUSD += entry.USD()
			}
		}
		return totalUSD
	}
	for _, entry := range past.Entries {
		totalUSD += entry.USD()
	}
	return totalUSD
}

func (past *archive) totalUSDWithGroup(groupSpec *group) float64 {
	var totalUSD float64
	if groupSpec != nil {
		for _, m := range groupSpec.Members {
			if m.ViewOnly {
				continue
			}
			effSince := memberEffectiveUsageSince(groupSpec, m)
			if effSince > 0 && past.End <= effSince {
				continue
			}
			memberKey := digest(m.Name)
			entry, ok := past.Entries[memberKey]
			if !ok {
				continue
			}
			if effSince > 0 && past.Start < effSince && effSince < past.End {
				if devs := past.memberDevices(memberKey); len(devs) > 0 {
					_, clippedEntry, clippedAny, _ := clipArchivedMemberDevicesSince(devs, effSince)
					if clippedAny {
						entry = clippedEntry
					}
				}
			}
			totalUSD += entry.USD()
		}
		return totalUSD
	}
	for _, entry := range past.Entries {
		totalUSD += entry.USD()
	}
	return totalUSD
}

func (past *archive) refreshEstimateFloor(groupSpec *group) {
	totalUSD := past.totalUSDWithGroup(groupSpec)
	floorUSD := roundMoney2(totalUSD)
	if floorUSD <= 0 {
		return
	}
	if math.IsNaN(past.Estimate) || math.IsInf(past.Estimate, 0) || past.Estimate < 0 {
		past.Estimate = 0
	}
	if past.Estimate >= floorUSD {
		return
	}
	var updated float64
	switch {
	case validArchivePrevUsed(past.PrevUsed):
		updated = max(roundMoney2(totalUSD/(past.PrevUsed/100.0)), floorUSD)
	case past.Estimate > 0:
		updated = floorUSD
	default:
		return
	}
	if updated != past.Estimate {
		past.Estimate = updated
		if len(past.Members) > 0 {
			recomputeArchivedMemberPcts(past.Members, totalUSD, past.Estimate)
		}
	}
}

func (book *ledger) advance(next period) {
	book.advanceWithGroup(next, nil)
}

func (book *ledger) advanceWithGroup(next period, groupSpec *group) {
	cycle := book.Current
	start := cycle.Reset - weekMS
	if cycle.CycleFloorMS > start {
		start = cycle.CycleFloorMS
	}
	end := min(cycle.Reset, next.Reset-weekMS)
	sinceByKey := memberSinceMap(groupSpec)
	past := archive{
		Start:    start,
		End:      end,
		Reset:    cycle.Reset,
		PrevUsed: cycleArchivePrevUsed(cycle),
		Entries:  map[string]sample{},
		Estimate: cycleClosingEstimateWithGroup(cycle, groupSpec),
	}
	for member := range cycle.Entries {
		effSince := sinceByKey[member]
		devs := cycle.memberDevices(member)
		for devID, entry := range devs {
			if effSince > 0 || cycle.CycleFloorMS > 0 {
				entry, _ = clipSampleUsageSinceWithFloor(entry, effSince, cycle.CycleFloorMS)
			}
			past.recordDeviceWithSince(member, devID, entry, effSince)
		}
	}
	for member := range next.Entries {
		effSince := sinceByKey[member]
		for devID, entry := range next.memberDevices(member) {
			for _, closed := range entry.Previous {
				if effSince > 0 && (closed.End <= effSince || effSince > closed.Start) {
					continue
				}
				if past.Start == closed.Start && past.End == closed.End {
					past.recordDeviceWithSince(member, devID, sample{At: entry.At, Window: Window{Amount: closed.Amount}}, effSince)
				}
			}
		}
	}
	past.refreshEstimateFloor(groupSpec)
	book.History = append([]archive{past}, book.History...)
	book.History = book.History[:min(len(book.History), historyLimit)]
	book.Current = next
	book.Pending = nil
}

func (past *archive) record(member string, entry sample) {
	past.recordDevice(member, defaultDeviceID, entry)
}

func (past *archive) recordDevice(member, deviceID string, entry sample) {
	past.recordDeviceWithSince(member, deviceID, entry, 0)
}

func (past *archive) recordDeviceWithSince(member, deviceID string, entry sample, usageSince int64) {
	if usageSince > 0 && past.End <= usageSince {
		return
	}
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
	if usageSince > 0 {
		entry, _ = clipSampleUsageSince(entry, usageSince)
		before, _ = clipSampleUsageSince(before, usageSince)
	}
	entry.retain(before.Window)
	amount := entry.Amount
	amount.Incomplete = amount.Incomplete || entry.At < past.End
	coverageFrom := max(entry.CoverageFrom, usageSince)
	if coverageFrom == 0 {
		coverageFrom = before.CoverageFrom
	}
	var buckets []UsageBucket
	if len(entry.Buckets) > 0 {
		buckets = slices.Clone(entry.Buckets)
	}
	revokedAt := entry.RevokedAt
	if revokedAt == 0 {
		revokedAt = before.RevokedAt
	}
	backfillFrom := entry.BackfillFrom
	if backfillFrom == 0 {
		backfillFrom = before.BackfillFrom
	}
	devs[deviceID] = sample{
		At:           entry.At,
		RevokedAt:    revokedAt,
		BackfillFrom: backfillFrom,
		Window: Window{
			CoverageFrom: coverageFrom,
			Amount:       amount,
			Buckets:      buckets,
		},
	}
	past.Entries[member] = mergeDeviceSamplesWithSince(devs, usageSince)
}

func (book *ledger) accept(member string, at int64, window Window) {
	book.acceptDevice(member, defaultDeviceID, at, window)
}

func (book *ledger) acceptDevice(member, deviceID string, at int64, window Window) bool {
	return book.acceptDeviceWithSince(member, deviceID, at, window, 0)
}

func (book *ledger) acceptDeviceWithSince(member, deviceID string, at int64, window Window, usageSince int64) bool {
	return book.acceptDeviceWithGroup(member, deviceID, at, window, usageSince, nil)
}

func (book *ledger) acceptDeviceWithGroup(member, deviceID string, at int64, window Window, usageSince int64, groupSpec *group) bool {
	return book.acceptDeviceWithGroupAndBackfill(member, deviceID, at, window, usageSince, groupSpec, 0)
}

func (book *ledger) acceptDeviceWithGroupAndBackfill(member, deviceID string, at int64, window Window, usageSince int64, groupSpec *group, backfillFrom int64) bool {
	if deviceID == "" {
		deviceID = defaultDeviceID
	}
	if usageSince > 0 {
		window, _ = clipWindowUsageSince(window, usageSince)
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
				past.recordDeviceWithSince(member, deviceID, sample{At: at, Window: window}, usageSince)
				past.refreshEstimateFloor(groupSpec)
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
		// Member-side fallback early-reset detector (when official quota JSONL is
		// absent): require >= 2 consecutive verified low reads (<= 5%) after a
		// high reading (>= 10%) under the same Reset with drop >= 10%.
		if window.Used != nil && !window.Conflict {
			if cycle.PendingLowAt > 0 {
				if *window.Used <= earlyResetMaxCurUsed && window.Read > cycle.PendingLowAt &&
					cycle.PendingHighUsed >= earlyResetMinPrevUsed &&
					cycle.PendingHighUsed-*window.Used >= earlyResetMinDrop {
					floorMS := computeEarlyResetFloorMS(cycle.PendingHighRead, cycle.PendingLowAt)
					ev := earlyResetEvent{
						FloorMS:        floorMS,
						PrevReadMS:     cycle.PendingHighRead,
						FirstLowReadMS: cycle.PendingLowAt,
						PrevUsed:       cycle.PendingHighUsed,
						FirstLowUsed:   cycle.PendingLowMin,
					}
					book.applyEarlyResetToLedger(nil, "", "", groupSpec, 0, ev)
					cycle = &book.Current
					cycle.clearPendingEarlyReset()
				} else if *window.Used > earlyResetMaxCurUsed && window.Read > cycle.PendingLowAt {
					cycle.clearPendingEarlyReset()
				}
			} else if readFloor := earlyResetReadFloor(*cycle); (readFloor == 0 || cycle.Read > readFloor) &&
				cycle.Used >= earlyResetMinPrevUsed &&
				*window.Used <= earlyResetMaxCurUsed && cycle.Used-*window.Used >= earlyResetMinDrop &&
				window.Read > cycle.Read {
				cycle.PendingHighRead = cycle.Read
				cycle.PendingHighUsed = cycle.Used
				cycle.PendingLowAt = window.Read
				cycle.PendingLowMin = *window.Used
			}
		}
		holdWatermark := cycle.hasValidPendingEarlyReset()
		accepted = cycle.putDeviceWithSinceHoldWatermarkAndBackfill(member, deviceID, at, window, usageSince, holdWatermark, backfillFrom)
	case window.Conflict || window.Read <= cycle.Read:
		return false
	case start >= cycle.Reset:
		next := newPeriod(window.Reset)
		accepted = next.putDeviceWithSinceHoldWatermarkAndBackfill(member, deviceID, at, window, usageSince, false, backfillFrom)
		book.advanceWithGroup(next, groupSpec)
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
		pending.putDeviceWithSinceHoldWatermarkAndBackfill(member, deviceID, at, window, usageSince, false, backfillFrom)
		if pending.Conflict || pending.Recovered || pending.Used >= cycle.Used {
			return false
		}
		if len(pending.Entries) > 1 || pending.Read-pending.FirstRead >= int64(5*time.Minute/time.Millisecond) {
			book.advanceWithGroup(*pending, groupSpec)
			accepted = true
		}
	}
	for _, closed := range window.Previous {
		if usageSince > 0 && (closed.End <= usageSince || usageSince > closed.Start) {
			// Closed windows in window.Previous lack per-bucket detail; never
			// backfill an unclipped whole-window total across a usageSince boundary.
			continue
		}
		for index := range book.History {
			past := &book.History[index]
			if past.Start == closed.Start && past.End == closed.End {
				past.recordDeviceWithSince(member, deviceID, sample{At: at, Window: Window{Amount: closed.Amount}}, usageSince)
				past.refreshEstimateFloor(groupSpec)
			}
		}
	}
	return accepted
}

func (cycle *period) scrubMemberUsageSince(memberKey string, usageSince int64) bool {
	if usageSince <= 0 {
		return false
	}
	changed := false
	if devs := cycle.memberDevices(memberKey); len(devs) > 0 {
		nextDevs := make(map[string]sample, len(devs))
		for devID, s := range devs {
			cs, clipped := clipSampleUsageSince(s, usageSince)
			if clipped {
				changed = true
			}
			nextDevs[devID] = cs
		}
		if changed {
			if cycle.DeviceEntries == nil {
				cycle.DeviceEntries = map[string]map[string]sample{}
			}
			cycle.DeviceEntries[memberKey] = nextDevs
			if cycle.Entries == nil {
				cycle.Entries = map[string]sample{}
			}
			cycle.Entries[memberKey] = mergeDeviceSamples(nextDevs)
		}
	}
	return changed
}

func (book *ledger) scrubMemberUsageSince(memberKey string, usageSince int64) bool {
	return book.scrubMemberUsageSinceWithGroup(memberKey, usageSince, nil, 0)
}

func recomputeArchivedMemberPcts(members []ArchivedMember, totalUSD, archiveEst float64) {
	for i := range members {
		mUSD := members[i].USD()
		if totalUSD > 0 {
			sp := clampPercent(mUSD / totalUSD * 100.0)
			members[i].SharePct = &sp
		} else {
			members[i].SharePct = nil
		}
		if archiveEst > 0 {
			wp := clampPercent(mUSD / archiveEst * 100.0)
			members[i].WindowPct = &wp
		} else {
			members[i].WindowPct = nil
		}
		if members[i].QuotaLimitPct > 0 && members[i].WindowPct != nil {
			usedLim := math.Round((*members[i].WindowPct/members[i].QuotaLimitPct)*10000) / 100
			members[i].QuotaLimitUsedPct = &usedLim
			members[i].OverQuotaLimit = *members[i].WindowPct > members[i].QuotaLimitPct+1e-6
		} else {
			members[i].QuotaLimitUsedPct = nil
			members[i].OverQuotaLimit = false
		}
	}
}

func (book *ledger) scrubMemberUsageSinceWithGroup(memberKey string, usageSince int64, groupSpec *group, capX float64) bool {
	if usageSince <= 0 {
		return false
	}
	changed := book.Current.scrubMemberUsageSince(memberKey, usageSince)
	if book.Pending != nil && book.Pending.scrubMemberUsageSince(memberKey, usageSince) {
		changed = true
	}
	for index := range book.History {
		past := &book.History[index]
		beforeUSD := past.rawTotalUSD(groupSpec)
		pastChanged := false
		droppedUnproven := false
		if past.End <= usageSince {
			if _, ok := past.Entries[memberKey]; ok {
				delete(past.Entries, memberKey)
				pastChanged = true
			}
			if past.DeviceEntries != nil {
				if _, ok := past.DeviceEntries[memberKey]; ok {
					delete(past.DeviceEntries, memberKey)
					pastChanged = true
				}
			}
			for _, am := range past.Members {
				if digest(am.Name) == memberKey {
					pastChanged = true
					break
				}
			}
		} else if past.Start < usageSince && usageSince < past.End {
			if devs := past.memberDevices(memberKey); len(devs) > 0 {
				nextDevs, merged, memberChanged, memberDroppedUnproven := clipArchivedMemberDevicesSince(devs, usageSince)
				if memberChanged {
					pastChanged = true
					if memberDroppedUnproven {
						droppedUnproven = true
					}
					if len(nextDevs) == 0 {
						delete(past.Entries, memberKey)
						if past.DeviceEntries != nil {
							delete(past.DeviceEntries, memberKey)
						}
					} else {
						if past.DeviceEntries == nil {
							past.DeviceEntries = map[string]map[string]sample{}
						}
						past.DeviceEntries[memberKey] = nextDevs
						if past.Entries == nil {
							past.Entries = map[string]sample{}
						}
						past.Entries[memberKey] = merged
					}
				}
			}
		}
		if pastChanged {
			changed = true
			totalUSD := past.rawTotalUSD(groupSpec)
			past.Estimate = recomputeArchiveEstimateAfterClip(past.Estimate, past.PrevUsed, beforeUSD, totalUSD, droppedUnproven)
			if groupSpec != nil {
				if len(past.Members) > 0 || past.Reason == earlyResetReason {
					past.Members = buildArchiveMembers(*past, groupSpec, capX, past.Estimate)
				}
			} else if len(past.Members) > 0 {
				kept := make([]ArchivedMember, 0, len(past.Members))
				for _, am := range past.Members {
					key := digest(am.Name)
					if key == memberKey {
						entry, ok := past.Entries[key]
						if !ok || !sampleHasUsage(entry) {
							continue
						}
						am.Amount = cloneAmount(entry.Amount)
						_, _, _, totalTok, estimated := resolveAmountTokens(entry.Amount, "")
						am.TotalTokens = totalTok
						am.EstimatedTokens = estimated
					}
					kept = append(kept, am)
				}
				recomputeArchivedMemberPcts(kept, totalUSD, past.Estimate)
				past.Members = kept
			}
		}
	}
	return changed
}

func (past archive) summary(group *group) Closed {
	closed := Closed{
		Start:    past.Start,
		End:      past.End,
		Reset:    past.Reset,
		Reason:   past.Reason,
		PrevUsed: past.PrevUsed,
		Estimate: past.Estimate,
	}
	specByName := make(map[string]memberSpec, len(group.Members))
	clippedEntries := map[string]sample{}
	anyFilteredOrClipped := false
	anyDroppedUnproven := false
	var beforeUSD float64
	for _, member := range group.Members {
		specByName[member.Name] = member
		memberKey := digest(member.Name)
		if member.ViewOnly {
			if !past.Uncertain {
				if entry, ok := past.Entries[memberKey]; ok && sampleHasUsage(entry) {
					beforeUSD += entry.USD()
					anyFilteredOrClipped = true
				}
			}
			continue
		}
		effSince := memberEffectiveUsageSince(group, member)
		if effSince > 0 && past.End <= effSince {
			if entry, existed := past.Entries[memberKey]; existed {
				if !past.Uncertain {
					beforeUSD += entry.USD()
				}
				anyFilteredOrClipped = true
			}
			continue
		}
		entry, found := past.Entries[memberKey]
		if !found || past.Uncertain {
			closed.Incomplete = true
			continue
		}
		beforeUSD += entry.USD()
		if devs := past.memberDevices(memberKey); len(devs) > 0 {
			deduped := dedupRevokedOverlapDevices(devs)
			if effSince > 0 && past.Start < effSince && effSince < past.End {
				_, clippedEntry, clippedAny, memberDroppedUnproven := clipArchivedMemberDevicesSince(deduped, effSince)
				if clippedAny {
					entry = clippedEntry
					clippedEntries[memberKey] = entry
					anyFilteredOrClipped = true
				} else if len(devs) > 1 {
					remerged := mergeDeviceSamples(deduped)
					if math.Abs(remerged.USD()-entry.USD()) > 1e-6 {
						entry = remerged
						clippedEntries[memberKey] = entry
						anyFilteredOrClipped = true
					}
				}
				if memberDroppedUnproven {
					anyDroppedUnproven = true
					closed.Incomplete = true
				}
			} else if len(devs) > 1 {
				remerged := mergeDeviceSamples(deduped)
				if math.Abs(remerged.USD()-entry.USD()) > 1e-6 {
					entry = remerged
					clippedEntries[memberKey] = entry
					anyFilteredOrClipped = true
				}
			}
		}
		closed.add(entry.Amount)
	}
	if len(past.Members) > 0 {
		filtered := make([]ArchivedMember, 0, len(past.Members))
		for _, am := range past.Members {
			if spec, ok := specByName[am.Name]; ok {
				if spec.ViewOnly {
					anyFilteredOrClipped = true
					continue
				}
				if effSince := memberEffectiveUsageSince(group, spec); effSince > 0 && past.End <= effSince {
					anyFilteredOrClipped = true
					continue
				}
			}
			key := digest(am.Name)
			if ce, ok := clippedEntries[key]; ok {
				if !sampleHasUsage(ce) {
					continue
				}
				am.Amount = cloneAmount(ce.Amount)
				_, _, _, totalTok, estimated := resolveAmountTokens(ce.Amount, "")
				am.TotalTokens = totalTok
				am.EstimatedTokens = estimated
			}
			filtered = append(filtered, am)
		}
		if anyFilteredOrClipped {
			closed.Estimate = recomputeArchiveEstimateAfterClip(closed.Estimate, past.PrevUsed, beforeUSD, closed.USD(), anyDroppedUnproven)
			recomputeArchivedMemberPcts(filtered, closed.USD(), closed.Estimate)
		}
		if len(filtered) > 0 {
			closed.Members = filtered
		}
	} else if anyFilteredOrClipped {
		closed.Estimate = recomputeArchiveEstimateAfterClip(closed.Estimate, past.PrevUsed, beforeUSD, closed.USD(), anyDroppedUnproven)
	}
	if math.IsNaN(closed.Estimate) || math.IsInf(closed.Estimate, 0) || closed.Estimate < 0 {
		closed.Estimate = 0
	}
	if closed.Estimate > 0 {
		actualUSD := closed.USD()
		floorUSD := roundMoney2(actualUSD)
		if floorUSD > 0 && closed.Estimate < floorUSD {
			if validArchivePrevUsed(past.PrevUsed) {
				closed.Estimate = max(roundMoney2(actualUSD/(past.PrevUsed/100.0)), floorUSD)
			} else {
				closed.Estimate = floorUSD
			}
			if len(closed.Members) > 0 {
				recomputeArchivedMemberPcts(closed.Members, actualUSD, closed.Estimate)
			}
		}
	}
	return closed
}

func (book *ledger) report(name string, group *group, now int64) Pool {
	return book.reportWithFresh(name, group, now, freshMS)
}

func (book *ledger) reportWithFresh(name string, group *group, now int64, fresh int64) Pool {
	return book.reportWithFreshAndActive(name, group, now, fresh, nil)
}

func (book *ledger) reportWithFreshAndActive(name string, group *group, now int64, fresh int64, activeByMember map[string]map[string]bool) Pool {
	cycle := book.Current
	naturalStart := cycle.Reset - weekMS
	cycleStart := naturalStart
	if cycle.CycleFloorMS > cycleStart {
		cycleStart = cycle.CycleFloorMS
	}
	pool := Pool{
		Name:              name,
		Start:             cycleStart,
		Reset:             cycle.Reset,
		Read:              cycle.Read,
		History:           []Closed{},
		Members:           []Member{},
		earlyResetFloorMS: cycle.CycleFloorMS,
		ownerEmail:        group.Owner,
	}
	if cycle.CycleFloorMS > 0 {
		pool.CycleStart = naturalStart
		pool.EarlyResets = book.earlyResetFloorsForReset(cycle.Reset)
	}
	if now >= cycle.Reset {
		past := archive{
			Start:     pool.Start,
			End:       cycle.Reset,
			Reset:     cycle.Reset,
			PrevUsed:  cycleArchivePrevUsed(cycle),
			Entries:   cycle.clippedEntriesWithGroup(group),
			Uncertain: book.Pending != nil,
			Estimate:  cycleClosingEstimateWithGroup(cycle, group),
		}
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
	var tracked []trackedEntry
	var maxLastMS int64
	var cycleTotal Amount
	hasCycleTotal := false
	for _, person := range group.Members {
		memberKey := digest(person.Name)
		entry, found := cycle.Entries[memberKey]
		member := Member{Name: person.Name}
		if person.ViewOnly {
			member.Coverage, member.Reasons = "exempt", []string{"exempt"}
			pool.Members = append(pool.Members, member)
			continue
		}
		var devs map[string]sample
		effSince := memberEffectiveUsageSince(group, person)
		poolFloor := cycle.CycleFloorMS
		var fullEntry sample
		var preAmt Amount
		var hasPre bool
		if found {
			rawDevs := cycle.memberDevices(memberKey)
			fullDevs := rawDevs
			if activeByMember != nil && len(rawDevs) > 0 {
				if activeSet, hasMember := activeByMember[memberKey]; hasMember {
					var cloned map[string]sample
					for devID, devSample := range rawDevs {
						if !activeSet[devID] && devSample.RevokedAt == 0 {
							if cloned == nil {
								cloned = make(map[string]sample, len(rawDevs))
								for k, v := range rawDevs {
									cloned[k] = v
								}
							}
							devSample.frozen = true
							cloned[devID] = devSample
						}
					}
					if cloned != nil {
						fullDevs = cloned
					}
				}
			}
			if len(fullDevs) > 1 {
				fullDevs = dedupRevokedOverlapDevices(fullDevs)
			}
			if effSince > 0 && len(fullDevs) > 0 {
				clippedDevs := make(map[string]sample, len(fullDevs))
				for devID, devSample := range fullDevs {
					cs, _ := clipSampleUsageSince(devSample, effSince)
					clippedDevs[devID] = cs
				}
				fullDevs = clippedDevs
				fullEntry = mergeDeviceSamplesWithFresh(fullDevs, fresh)
			} else if len(fullDevs) > 1 {
				fullEntry = mergeDeviceSamplesWithFresh(fullDevs, fresh)
			} else if effSince > 0 {
				fullEntry, _ = clipSampleUsageSince(entry, effSince)
			} else {
				fullEntry = entry
			}
			if len(fullEntry.Buckets) > 0 {
				member.fullBuckets = slices.Clone(fullEntry.Buckets)
			}

			if poolFloor > 0 {
				devs, entry, preAmt, hasPre = book.buildMemberPostResetView(memberKey, fullDevs, fullEntry, effSince, fresh)
			} else {
				entry = fullEntry
				devs = fullDevs
			}
		} else if poolFloor > 0 {
			preAmt, hasPre = book.archivedPreResetForMember(cycle.Reset, memberKey)
		}

		// When an early reset occurred inside this natural cycle, preserve pre-reset
		// archived totals + full-cycle models alongside post-reset isolated math.
		if poolFloor > 0 {
			if hasPre && (preAmt.USD() > 0 || preAmt.TotalTokens() > 0 || preAmt.Unpriced > 0) {
				preCopy := cloneAmount(preAmt)
				inTok, outTok, cacheTok, totalTok, estTok := resolveAmountTokens(preCopy, name)
				if totalTok > 0 {
					member.PreResetTokens = totalTok
					member.PreResetEstimatedTokens = estTok
					if estTok && preCopy.TotalTokens() == 0 {
						preCopy.InputTokens = inTok
						preCopy.OutputTokens = outTok
						preCopy.CacheTokens = cacheTok
					}
				}
				member.PreReset = &preCopy
			}
			// Build full-cycle merged models (pre + post) for uninterrupted model breakdown.
			if found && len(fullEntry.Models) > 0 {
				member.CycleModels = slices.Clone(fullEntry.Models)
			} else if hasPre || len(entry.Models) > 0 {
				var combined Amount
				if hasPre {
					combined.add(preAmt)
				}
				combined.add(entry.Amount)
				if len(combined.Models) > 0 {
					member.CycleModels = combined.Models
				}
			}
			// Accumulate full natural-cycle pool total (pre + post).
			if hasPre {
				cycleTotal.add(preAmt)
				hasCycleTotal = true
			}
			if found && (entry.USD() > 0 || entry.TotalTokens() > 0 || entry.Unpriced > 0) {
				cycleTotal.add(entry.Amount)
				hasCycleTotal = true
			}
			// Also ensure fullBuckets includes pre-reset buckets from archive if Current missed any.
			if len(member.fullBuckets) == 0 && hasPre {
				var archBuckets []UsageBucket
				for _, h := range book.History {
					if h.Reason == earlyResetReason && h.Reset == cycle.Reset {
						if ae, ok := h.Entries[memberKey]; ok && len(ae.Buckets) > 0 {
							archBuckets = append(archBuckets, ae.Buckets...)
						}
					}
				}
				if len(archBuckets) > 0 {
					slices.SortFunc(archBuckets, func(a, b UsageBucket) int { return cmp.Compare(a.At, b.At) })
					member.fullBuckets = archBuckets
				}
			}
		}

		member.At, member.Codes, member.Amount = entry.At, slices.Clone(entry.Codes), cloneAmount(entry.Amount)
		member.AtRead = entry.AtRead
		member.read = entry.Read
		member.atReadGrace = entry.atReadGrace
		member.atReadUnaligned = entry.atReadUnaligned
		if len(entry.Buckets) > 0 {
			member.buckets = slices.Clone(entry.Buckets)
		}
		if found {
			if len(devs) > 0 {
				member.DeviceCount = len(devs)
				devList := make([]MemberDeviceUsage, 0, len(devs))
				for devID, devSample := range devs {
					devList = append(devList, memberDeviceUsageFromSample(devID, devSample))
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
		member.Coverage, member.Reasons = memberCoverage(entry, member.Devices, found, cycle, now, fresh)
		member.Incomplete = member.Coverage != "complete" && member.Coverage != "exempt"
		pool.Total.add(member.Amount)
		pool.Members = append(pool.Members, member)
		entries = append(entries, entry)
		tracked = append(tracked, trackedEntry{entry: entry, coverage: member.Coverage, devices: member.Devices})
		if entry.Last > maxLastMS {
			maxLastMS = entry.Last
		}
	}
	if hasCycleTotal {
		ct := cloneAmount(cycleTotal)
		pool.CycleTotal = &ct
	}
	if maxLastMS > 0 {
		pool.LastUsageAt = maxLastMS / 1000
	}
	pool.Coverage, pool.Issues = poolCoverage(pool.Members)
	slices.SortFunc(entries, func(left, right sample) int { return cmp.Compare(right.Read, left.Read) })
	slices.SortFunc(tracked, func(left, right trackedEntry) int { return cmp.Compare(right.entry.Read, left.entry.Read) })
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
			pool.estimate(tracked, now, fresh)
		}
		if pool.AtRead == 0 && pool.Read > 0 {
			var atRead float64
			aligned := true
			usedGrace := false
			for _, item := range tracked {
				entry := item.entry
				if len(item.devices) > 1 {
					if item.coverage == "waiting" || (entry.At < pool.Read && item.coverage == "stale") {
						aligned = false
						break
					}
					v, ok, grace := alignDevicesAtRead(item.devices, pool.Read, fresh)
					if !ok {
						aligned = false
						break
					}
					if v > entry.USD() {
						v = entry.USD()
					}
					atRead += v
					if grace {
						usedGrace = true
					}
					continue
				}
				switch {
				case entry.atReadUnaligned:
					aligned = false
				case entry.Read == pool.Read:
					atRead += entry.AtRead
					if entry.atReadGrace {
						usedGrace = true
					}
				case entry.Last <= pool.Read && entry.At >= pool.Read:
					atRead += entry.USD()
				case entry.At > 0 && entry.Last <= pool.Read && pool.Read-entry.At <= fresh && item.coverage != "stale" && item.coverage != "waiting":
					atRead += entry.USD()
					usedGrace = true
				default:
					aligned = false
				}
			}
			if aligned && atRead > 0 {
				pool.AtRead = math.Round(atRead*10000) / 10000
				pool.atReadGrace = usedGrace
			}
		}
	}
	return pool
}

type trackedEntry struct {
	entry    sample
	coverage string
	devices  []MemberDeviceUsage
}

func memberCoverage(entry sample, devices []MemberDeviceUsage, found bool, cycle period, now int64, fresh int64) (string, []string) {
	if !found || entry.At > now {
		return "waiting", []string{"waiting"}
	}
	if fresh <= 0 {
		fresh = freshMS
	}
	if now-entry.At > fresh {
		return "stale", []string{"stale"}
	}
	var reasons []string
	if len(devices) > 1 {
		for _, dev := range devices {
			if dev.frozen || dev.RevokedAt > 0 {
				continue
			}
			if dev.LastReportAt <= 0 || dev.LastReportAt > now || now-dev.LastReportAt > fresh {
				reasons = append(reasons, "stale")
				break
			}
		}
	}
	if entry.Overlap {
		reasons = append(reasons, "overlap")
	}
	if entry.Retained {
		reasons = append(reasons, "retained")
	}
	if entry.CoverageFrom > 0 && max(cycle.Reset-weekMS, cycle.CycleFloorMS) < entry.CoverageFrom {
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

func (pool *Pool) estimate(tracked []trackedEntry, now int64, fresh int64) {
	for _, candidate := range tracked {
		cand := candidate.entry
		if cand.Used == nil || cand.Read <= 0 || cand.Read > now || now-cand.Read > fresh || *cand.Used < 5 {
			continue
		}
		var amount float64
		aligned := true
		for _, item := range tracked {
			entry := item.entry
			if entry.Read == cand.Read && entry.Used != nil && *entry.Used != *cand.Used {
				aligned = false
				break
			}
			if len(item.devices) > 1 {
				v, ok, grace := alignDevicesAtRead(item.devices, cand.Read, fresh)
				if !ok || grace {
					aligned = false
					break
				}
				if v > entry.USD() {
					v = entry.USD()
				}
				amount += v
				continue
			}
			switch {
			case entry.atReadUnaligned || entry.atReadGrace:
				aligned = false
			case entry.Read == cand.Read:
				if entry.Used != nil && *entry.Used != *cand.Used {
					aligned = false
				}
				amount += entry.AtRead
			case entry.Last <= cand.Read && entry.At >= cand.Read:
				amount += entry.USD()
			default:
				aligned = false
			}
		}
		if aligned && amount > 0 {
			pool.Read, pool.Used = cand.Read, cand.Used
			pool.AtRead, pool.Estimate = amount, amount*100 / *cand.Used
			return
		}
	}
	pool.Reason = "cutoff"
}
