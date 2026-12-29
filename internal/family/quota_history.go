package family

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/yetone/magpie/internal/steady"
)

const (
	quotaHistoryBytes         = 4 << 20
	officialQuotaHistoryBytes = 256 << 10
	officialQuotaMaxLines     = 504

	obsSourceMember             = "member"
	obsSourceLive               = "agy-live"
	obsOfficialDebounceWindowMS = int64(20 * 60 * 1000) // 20m proximity debounce around official track
	memberShortDropWindowMS     = int64(5 * 60 * 1000)  // 5m cross-member cache-skew debounce window
	memberShortDropMax          = 2.0                   // max small cross-member reverse dip (%) to debounce
)

func isOfficialObsSource(src string) bool {
	return src == vpsQuotaSource || src == obsSourceLive
}

type officialQuotaSample struct {
	Pool         string   `json:"pool"`
	Reset        int64    `json:"reset"`
	Read         int64    `json:"read"`
	Used         float64  `json:"used"`
	SessionUsed  *float64 `json:"sessionUsed,omitempty"`
	SessionReset int64    `json:"sessionReset,omitempty"`
	Source       string   `json:"source,omitempty"`
}

func officialQuotaPath(dir, group, pool string) string {
	return filepath.Join(dir, "quota-official-"+digest(group+"\x00"+pool)+".jsonl")
}

var errOfficialQuotaTruncated = errors.New("official quota history exceeded size limit")

func readOfficialQuotaHistoryBounded(path string) ([]byte, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, officialQuotaHistoryBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > officialQuotaHistoryBytes {
		prefix := data[:officialQuotaHistoryBytes]
		cut := bytes.LastIndexByte(prefix, '\n')
		if cut < 0 {
			return nil, true, errOfficialQuotaTruncated
		}
		return prefix[:cut+1], true, nil
	}
	return data, false, nil
}

func readOfficialQuotaHistory(path string) ([]byte, error) {
	data, truncated, err := readOfficialQuotaHistoryBounded(path)
	if err != nil {
		return nil, err
	}
	if truncated {
		return data, errOfficialQuotaTruncated
	}
	return data, nil
}

func readOfficialQuotaHistoryForRead(dir, group, pool, op string) []byte {
	if dir == "" || group == "" || pool == "" {
		return nil
	}
	raw, truncated, err := readOfficialQuotaHistoryBounded(officialQuotaPath(dir, group, pool))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("family-usage: read official quota history (%s) for %s/%s failed: %v", op, group, pool, err)
		}
		return nil
	}
	if truncated {
		log.Printf("family-usage: official quota history (%s) for %s/%s exceeded %d bytes; using bounded newest prefix", op, group, pool, officialQuotaHistoryBytes)
	}
	return raw
}

// recordOfficialQuota appends one bounded official live quota observation per
// (family, pool) to quota-official-<hash>.jsonl, preserving hourly observations
// even when used% is unchanged while deduplicating within the same minute and
// rotating automatically when the weekly cycle resets.
func recordOfficialQuota(dir string, snap QuotaSnapshot) error {
	if dir == "" || snap.Used == nil || snap.Read <= 0 {
		return nil
	}
	if snap.Source != vpsQuotaSource && snap.Source != "agy-live" {
		return nil
	}
	path := officialQuotaPath(dir, snap.Family, snap.Pool)
	history, truncated, err := readOfficialQuotaHistoryBounded(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read official quota history %s/%s: %w", snap.Family, snap.Pool, err)
	}
	if truncated {
		log.Printf("family-usage: official quota history for %s/%s exceeded %d bytes; trimming oldest tail", snap.Family, snap.Pool, officialQuotaHistoryBytes)
	}
	skippedCorrupt := 0
	var firstDecodeErr error
	defer func() {
		if skippedCorrupt > 0 {
			log.Printf("family-usage: skipped %d corrupt leading line(s) in official quota history for %s/%s: %v", skippedCorrupt, snap.Family, snap.Pool, firstDecodeErr)
		}
	}()
	for len(history) > 0 {
		line, rest, _ := bytes.Cut(history, []byte{'\n'})
		var latest officialQuotaSample
		if decodeErr := decodeForwardCompat(line, &latest); decodeErr != nil {
			if truncated && skippedCorrupt == 0 {
				return fmt.Errorf("official quota history %s/%s truncated with invalid first line: %w", snap.Family, snap.Pool, errOfficialQuotaTruncated)
			}
			skippedCorrupt++
			if firstDecodeErr == nil {
				firstDecodeErr = decodeErr
			}
			history = rest
			continue
		}
		if latest.Reset > 0 && snap.Reset > 0 && latest.Reset != snap.Reset {
			history = nil
		} else if snap.Reset > 0 && latest.Read < snap.Reset-weekMS {
			history = nil
		} else if snap.Read < latest.Read {
			return nil
		} else if snap.Read/60000 == latest.Read/60000 {
			history = rest
		}
		break
	}
	entry := officialQuotaSample{
		Pool:         snap.Pool,
		Reset:        snap.Reset,
		Read:         snap.Read,
		Used:         *snap.Used,
		SessionUsed:  cloneFloat(snap.SessionUsed),
		SessionReset: snap.SessionReset,
		Source:       snap.Source,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(history) > 0 {
		history = trimOfficialHistoryLines(history, officialQuotaMaxLines-1)
		if keep := officialQuotaHistoryBytes - len(data); keep < len(history) {
			if keep <= 0 {
				history = nil
			} else if cut := bytes.LastIndexByte(history[:keep], '\n'); cut >= 0 {
				history = history[:cut+1]
			} else {
				history = nil
			}
		}
	}
	return steady.WriteFile(path, append(data, history...), 0600)
}

func trimOfficialHistoryLines(history []byte, maxLines int) []byte {
	if maxLines <= 0 {
		return nil
	}
	lines := 0
	for i, b := range history {
		if b == '\n' {
			lines++
			if lines == maxLines {
				return history[:i+1]
			}
		}
	}
	return history
}

func removeOfficialQuotaFiles(dir, group string) error {
	if dir == "" || group == "" {
		return nil
	}
	var errs []error
	for _, pool := range []string{"Gemini", "Claude & GPT", "Claude", "GPT"} {
		if err := os.Remove(officialQuotaPath(dir, group, pool)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove official quota history %s/%s: %w", group, pool, err))
		}
	}
	return errors.Join(errs...)
}

func mergeOfficialQuotaObservations(dir, group string, pool *Pool, memberObs []QuotaObservation) []QuotaObservation {
	return mergeOfficialQuotaObservationsWithJoin(dir, group, pool, memberObs, nil, "")
}

func mergeOfficialQuotaObservationsWithJoin(dir, group string, pool *Pool, memberObs []QuotaObservation, memberJoinAt map[string]int64, ownerEmail string) []QuotaObservation {
	if pool == nil {
		return memberObs
	}
	taggedMemberObs := make([]QuotaObservation, len(memberObs))
	for i, obs := range memberObs {
		if obs.source == "" {
			obs.source = obsSourceMember
		}
		taggedMemberObs[i] = obs
	}
	pool.memberObservations = taggedMemberObs
	if dir != "" && group != "" {
		annotateActiveReserveFiltered(dir, group, pool, memberJoinAt, ownerEmail)
	}
	var raw []byte
	if dir != "" && group != "" {
		raw = readOfficialQuotaHistoryForRead(dir, group, pool.Name, "merge-observations")
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	naturalStart := cycleStart
	if pool.Reset > 0 {
		naturalStart = pool.Reset - weekMS
	}
	hasEarlyReset := pool.earlyResetFloorMS > 0 || pool.EarlyResetCount > 0 || (pool.Reset > 0 && cycleStart > naturalStart)

	var official []QuotaObservation
	var fullOfficial []QuotaObservation
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry officialQuotaSample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != pool.Name || entry.Read <= 0 {
			continue
		}
		if !(entry.Used >= 0 && entry.Used <= 100) {
			continue
		}
		src := entry.Source
		if src == "" {
			src = vpsQuotaSource
		}
		if pool.Reset > 0 {
			if entry.Reset > 0 && entry.Reset != pool.Reset {
				continue
			}
			if entry.Read >= pool.Reset {
				continue
			}
			if hasEarlyReset && entry.Read >= naturalStart {
				fullOfficial = append(fullOfficial, QuotaObservation{
					At:     entry.Read,
					Used:   entry.Used,
					source: src,
				})
			}
			if entry.Read < cycleStart {
				continue
			}
		} else if entry.Reset != 0 {
			continue
		}
		official = append(official, QuotaObservation{
			At:     entry.Read,
			Used:   entry.Used,
			source: src,
		})
	}

	merged := mergeTaggedQuotaObservations(official, taggedMemberObs)

	// Anchor observations[].usd strictly to full-group cumulative USD across all
	// non-exempt members' 30-min buckets (at >= pool.Start, excluding late
	// joiners' pre-join backfilled buckets) so single-device or Overlap-flagged
	// members (e.g. owner 095) are never omitted from obs.USD while pre-join
	// pollution never corrupts historical baseline observations.
	usdLookup := newPoolUSDLookupFiltered(pool, memberJoinAt, ownerEmail)
	if usdLookup.fromBuckets && len(merged) > 0 {
		for i := range merged {
			if bUSD, ok := usdLookup.at(merged[i].At); ok {
				bVal := roundFloat4(math.Max(0, bUSD))
				if usdLookup.allSpendingHaveBuckets || merged[i].USD == nil || bVal > *merged[i].USD {
					merged[i].USD = &bVal
				}
			}
		}
	}

	// Populate full natural-cycle observations (Reset - weekMS -> now) when an
	// early reset occurred so the frontend full-cycle chart preserves the complete
	// pre-reset + drop + post-reset trajectory.
	if hasEarlyReset && pool.Reset > 0 {
		fullByAt := make(map[int64]QuotaObservation, len(fullOfficial)+len(merged))
		for _, obs := range fullOfficial {
			fullByAt[obs.At] = obs
		}
		for _, obs := range merged {
			if _, exists := fullByAt[obs.At]; !exists {
				fullByAt[obs.At] = obs
			}
		}
		if len(fullByAt) > 0 {
			fullTimes := slices.Sorted(maps.Keys(fullByAt))
			fullMerged := make([]QuotaObservation, 0, len(fullTimes))
			cycleLookup := newPoolCycleUSDLookup(pool)
			for _, at := range fullTimes {
				obs := fullByAt[at]
				if cycleLookup.fromBuckets {
					if bUSD, ok := cycleLookup.at(at); ok {
						v := roundFloat4(math.Max(0, bUSD))
						obs.USD = &v
					}
				}
				fullMerged = append(fullMerged, obs)
			}
			pool.CycleObservations = downsampleObservations(fullMerged, 504)
		}
	}

	return downsampleObservations(merged, 504)
}

func downsampleObservations(merged []QuotaObservation, limit int) []QuotaObservation {
	if len(merged) <= limit || limit < 3 {
		return merged
	}
	step := (len(merged) + (limit - 3)) / (limit - 2)
	out := []QuotaObservation{merged[0]}
	for index := step; index < len(merged)-1; index += step {
		out = append(out, merged[index])
	}
	return append(out, merged[len(merged)-1])
}

func readQuotaHistory(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, quotaHistoryBytes+1))
	if len(data) > quotaHistoryBytes {
		return nil, errUnavailable
	}
	return data, err
}

func mergeTaggedQuotaObservations(official, memberObs []QuotaObservation) []QuotaObservation {
	offByAt := make(map[int64]QuotaObservation, len(official))
	for _, obs := range official {
		if obs.source == "" {
			obs.source = vpsQuotaSource
		}
		offByAt[obs.At] = obs
	}
	if len(offByAt) == 0 {
		memByAt := make(map[int64]QuotaObservation, len(memberObs))
		for _, obs := range memberObs {
			if obs.source == "" {
				obs.source = obsSourceMember
			}
			memByAt[obs.At] = obs
		}
		times := slices.Sorted(maps.Keys(memByAt))
		merged := make([]QuotaObservation, 0, len(times))
		for _, at := range times {
			merged = append(merged, memByAt[at])
		}
		return merged
	}

	offTimes := slices.Sorted(maps.Keys(offByAt))
	offSorted := make([]QuotaObservation, 0, len(offTimes))
	for _, at := range offTimes {
		offSorted = append(offSorted, offByAt[at])
	}

	byAt := make(map[int64]QuotaObservation, len(offSorted)+len(memberObs))
	for _, obs := range offSorted {
		byAt[obs.At] = obs
	}

	for _, m := range memberObs {
		if m.source == "" {
			m.source = obsSourceMember
		}
		if _, exists := byAt[m.At]; exists {
			continue
		}
		// Locate adjacent official observations bracketing m.At.
		pos, _ := slices.BinarySearchFunc(offSorted, m.At, func(obs QuotaObservation, target int64) int {
			return cmp.Compare(obs.At, target)
		})
		var prevOff, nextOff *QuotaObservation
		if pos > 0 {
			prevOff = &offSorted[pos-1]
		}
		if pos < len(offSorted) {
			nextOff = &offSorted[pos]
		}

		// Preserve early-reset drops (>= 10%) unless immediately contradicted by a high next official point.
		isEarlyResetDrop := prevOff != nil && prevOff.Used-m.Used >= earlyResetMinDrop &&
			(nextOff == nil || prevOff.Used-nextOff.Used >= earlyResetMinDrop || nextOff.Used <= m.Used+earlyResetMinDrop/2)
		if !isEarlyResetDrop {
			if prevOff != nil && m.At-prevOff.At <= obsOfficialDebounceWindowMS {
				continue
			}
			if nextOff != nil && nextOff.At-m.At <= obsOfficialDebounceWindowMS {
				continue
			}
			if prevOff != nil && m.Used < prevOff.Used {
				continue
			}
			if nextOff != nil && m.Used > nextOff.Used && m.Used-nextOff.Used < earlyResetMinDrop {
				continue
			}
		}
		byAt[m.At] = m
	}

	times := slices.Sorted(maps.Keys(byAt))
	merged := make([]QuotaObservation, 0, len(times))
	for _, at := range times {
		obs := byAt[at]
		if len(merged) > 0 {
			prev := merged[len(merged)-1]
			crossSource := isOfficialObsSource(prev.source) != isOfficialObsSource(obs.source)
			if crossSource && obs.Used < prev.Used && prev.Used-obs.Used < earlyResetMinDrop {
				if !isOfficialObsSource(obs.source) {
					// Never let a member fallback point dip below the primary official track.
					continue
				}
			}
		}
		merged = append(merged, obs)
	}
	return merged
}

type QuotaObservation struct {
	At     int64    `json:"at"`
	Used   float64  `json:"used"`
	USD    *float64 `json:"usd"`
	source string
}

func quotaObservations(input QuotaInput) []QuotaObservation {
	points := slices.Clone(input.Points)
	slices.SortStableFunc(points, func(left, right QuotaPoint) int {
		return cmp.Compare(left.Window.Read, right.Window.Read)
	})
	var observations []QuotaObservation
	var prevMembers []string
	amounts := make(map[string]float64)
	var total float64
	for index := 0; index < len(points); {
		window := points[index].Window
		conflict := window.Used == nil
		var curMembers []string
		for index < len(points) && points[index].Window.Read == window.Read {
			point := points[index]
			current := point.Window
			index++
			if point.Name != "" && !slices.Contains(curMembers, point.Name) {
				curMembers = append(curMembers, point.Name)
			}
			if current.Conflict || current.Used == nil || window.Used == nil || *current.Used != *window.Used {
				conflict = true
			}
			// Include every member's AtRead (even when Overlap/Retained is set) so
			// observations[].usd reflects full-group spend instead of omitting
			// major spenders and creating artificially tiny baselines.
			if current.AtRead >= amounts[point.Name] {
				total += current.AtRead - amounts[point.Name]
				amounts[point.Name] = current.AtRead
			}
		}
		if conflict {
			continue
		}
		// Short-window cross-member conflict debounce: suppress small reverse dips
		// from a different member within memberShortDropWindowMS (cache skew),
		// while preserving same-member drops and early resets (>= 10%).
		if len(observations) > 0 && len(curMembers) > 0 && len(prevMembers) > 0 {
			prev := observations[len(observations)-1]
			dt := window.Read - prev.At
			drop := prev.Used - *window.Used
			if dt >= 0 && dt <= memberShortDropWindowMS && drop > 0 && drop <= memberShortDropMax && drop < earlyResetMinDrop {
				sameMember := false
				for _, m := range curMembers {
					if slices.Contains(prevMembers, m) {
						sameMember = true
						break
					}
				}
				if !sameMember {
					continue
				}
			}
		}
		observation := QuotaObservation{At: window.Read, Used: *window.Used, source: obsSourceMember}
		if len(amounts) > 0 {
			observation.USD = new(math.Max(0, total))
		}
		observations = append(observations, observation)
		prevMembers = curMembers
	}
	if len(observations) <= 504 {
		return observations
	}
	step := (len(observations) + 501) / 502
	out := []QuotaObservation{observations[0]}
	for index := step; index < len(observations)-1; index += step {
		out = append(out, observations[index])
	}
	return append(out, observations[len(observations)-1])
}

func updatedCapacities(previous map[string]map[string]float64, group, pool string, value float64) map[string]map[string]float64 {
	next := make(map[string]map[string]float64, len(previous)+1)
	maps.Copy(next, previous)
	values := make(map[string]float64, len(previous[group])+1)
	maps.Copy(values, previous[group])
	if value == 0 {
		delete(values, pool)
	} else {
		values[pool] = value
	}
	if len(values) == 0 {
		delete(next, group)
	} else {
		next[group] = values
	}
	return next
}

func (srv *Server) quotaPath(group, member, pool string) string {
	return filepath.Join(srv.dir, "quota-"+digest(group+"\x00"+member+"\x00"+pool)+".jsonl")
}

func (srv *Server) recordQuota(group, member string, entry sample) error {
	path := srv.quotaPath(group, member, entry.Pool)
	history, err := readQuotaHistory(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	skippedCorrupt := 0
	var firstDecodeErr error
	defer func() {
		if skippedCorrupt > 0 {
			log.Printf("family-usage: skipped %d corrupt leading line(s) in quota history for %s/%s: %v", skippedCorrupt, group, entry.Pool, firstDecodeErr)
		}
	}()
	for len(history) > 0 {
		line, rest, _ := bytes.Cut(history, []byte{'\n'})
		var latest sample
		if decodeErr := decodeForwardCompat(line, &latest); decodeErr != nil {
			skippedCorrupt++
			if firstDecodeErr == nil {
				firstDecodeErr = decodeErr
			}
			history = rest
			continue
		}
		if latest.Reset != entry.Reset {
			history = nil
		} else if entry.At < latest.At {
			return nil
		} else if entry.At == latest.At {
			if math.Abs(entry.USD()-latest.USD()) <= 1e-7 && entry.TotalTokens() == latest.TotalTokens() {
				return nil
			}
			history = rest
		} else if entry.At/60000 == latest.At/60000 {
			history = rest
		}
		break
	}
	entry.Previous = nil
	entry.Buckets = nil
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if keep := quotaHistoryBytes - len(data); keep < len(history) {
		if keep < 0 {
			return errUnavailable
		}
		history = history[:bytes.LastIndexByte(history[:keep], '\n')+1]
	}
	return steady.WriteFile(path, append(data, history...), 0600)
}

func (srv *Server) scrubQuotaHistoryUsageSince(group, member, pool string, usageSince, currentReset int64, currentEntry sample, hasCurrent bool) (bool, error) {
	if srv == nil || srv.dir == "" || usageSince <= 0 {
		return false, nil
	}
	path := srv.quotaPath(group, member, pool)
	history, err := readQuotaHistory(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if len(history) == 0 {
		return false, nil
	}
	var kept [][]byte
	changed := false
	hasLatest := false
	maxAllowedUSD := currentEntry.USD() + 0.01
	for line := range bytes.Lines(history) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry sample
		if json.Unmarshal(trimmed, &entry) != nil {
			changed = true
			continue
		}
		sameCycle := currentReset == 0 || entry.Reset == 0 || entry.Reset == currentReset
		polluted := entry.At < usageSince || (entry.Read > 0 && entry.Read < usageSince) ||
			(entry.Last > 0 && entry.Last < usageSince)
		if !polluted && sameCycle && hasCurrent {
			if entry.USD() > maxAllowedUSD || entry.AtRead > maxAllowedUSD || (currentEntry.Unpriced == 0 && entry.Unpriced > 0) {
				polluted = true
			}
		}
		if polluted {
			changed = true
			continue
		}
		if hasCurrent && entry.At == currentEntry.At {
			hasLatest = true
		}
		copied := make([]byte, len(trimmed)+1)
		copy(copied, trimmed)
		copied[len(trimmed)] = '\n'
		kept = append(kept, copied)
	}
	if !changed {
		return false, nil
	}
	var out bytes.Buffer
	if hasCurrent && !hasLatest && currentEntry.At >= usageSince && currentEntry.Used != nil {
		cleanLatest := cloneSample(currentEntry)
		cleanLatest.Previous = nil
		cleanLatest.Buckets = nil
		if encoded, mErr := json.Marshal(cleanLatest); mErr == nil {
			out.Write(encoded)
			out.WriteByte('\n')
		}
	}
	for _, line := range kept {
		out.Write(line)
	}
	if err := steady.WriteFile(path, out.Bytes(), 0600); err != nil {
		return false, err
	}
	return true, nil
}

// quotaSampleFilter describes the common filtering criteria for scanning a
// member's raw quota-*.jsonl audit log while enforcing memberUsageSince.
type quotaSampleFilter struct {
	Group       string
	Member      string
	Pool        string
	CycleStart  int64
	Reset       int64
	MaxAt       int64
	MaxUSD      float64
	HasMaxUSD   bool
	RequireUsed bool
}

// quotaEntryExcludedByUsageSince reports whether a raw quota-*.jsonl entry must
// be excluded because it predates usageSince or carries unclipped pre-join spend
// above the allowed cap.
func quotaEntryExcludedByUsageSince(entry sample, usageSince int64, maxUSD float64, hasMaxUSD bool) bool {
	if usageSince <= 0 {
		return false
	}
	if entry.At < usageSince || (entry.Read > 0 && entry.Read < usageSince) {
		return true
	}
	if entry.Last > 0 && entry.Last < usageSince {
		return true
	}
	if hasMaxUSD {
		limit := maxUSD + 0.01
		if entry.USD() > limit || entry.AtRead > limit {
			return true
		}
	}
	return false
}

// readFilteredQuotaSamples scans a member's raw quota-*.jsonl file and returns
// only entries matching the pool/cycle window and passing the authoritative
// memberUsageSince cutoff.
func (srv *Server) readFilteredQuotaSamples(filter quotaSampleFilter) ([]sample, error) {
	if srv == nil || srv.dir == "" || filter.Group == "" || filter.Member == "" || filter.Pool == "" {
		return nil, nil
	}
	raw, err := readQuotaHistory(srv.quotaPath(filter.Group, filter.Member, filter.Pool))
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	usageSince := int64(0)
	if srv.groups != nil {
		usageSince = memberUsageSince(srv.groups[filter.Group], filter.Member)
	}
	var out []sample
	for line := range bytes.Lines(raw) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var entry sample
		if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != filter.Pool {
			continue
		}
		if filter.RequireUsed && entry.Used == nil {
			continue
		}
		if filter.Reset > 0 && entry.Reset != 0 && entry.Reset != filter.Reset {
			continue
		}
		ts := entry.Read
		if ts <= 0 {
			ts = entry.At
		}
		if filter.CycleStart > 0 && ts < filter.CycleStart {
			continue
		}
		if filter.Reset > 0 && ts >= filter.Reset {
			continue
		}
		if filter.MaxAt > 0 && entry.At > filter.MaxAt {
			continue
		}
		if quotaEntryExcludedByUsageSince(entry, usageSince, filter.MaxUSD, filter.HasMaxUSD) {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

func (srv *Server) quotaInput(group string, pool *Pool, capacity float64, interval int) QuotaInput {
	tracked := make([]Member, 0, len(pool.Members))
	for _, member := range pool.Members {
		if member.Coverage == "exempt" {
			continue
		}
		tracked = append(tracked, member)
	}
	input := QuotaInput{
		Group:            group,
		Pool:             pool.Name,
		Start:            pool.Start,
		Reset:            pool.Reset,
		Read:             pool.Read,
		QuotaBehindUsage: pool.QuotaBehindUsage,
		CapacityX:        capacity,
		Used:             cloneFloat(pool.Used),
		AtRead:           pool.AtRead,
		Estimate:         pool.Estimate,
		Total:            pool.Total,
		Reason:           pool.Reason,
		History:          pool.History,
		Members:          tracked,
		IntervalSeconds:  interval,
		Limited:          pool.Used == nil || pool.Start == 0 || interval <= 0 || len(tracked) == 0,
	}
	if pool.Start == 0 {
		return input
	}
	exclude := func(name, reason string) {
		if input.Excluded == nil {
			input.Excluded = make(map[string]string)
		}
		if _, exists := input.Excluded[name]; !exists {
			input.Excluded[name] = reason
		}
	}
	for _, member := range tracked {
		if member.At == 0 {
			exclude(member.Name, "waiting")
			continue
		}
		if member.Coverage == "stale" || member.Coverage == "waiting" {
			exclude(member.Name, member.Coverage)
		}
		usageSince := int64(0)
		if srv != nil && srv.groups != nil {
			usageSince = memberUsageSince(srv.groups[group], member.Name)
		}
		var preResetUSD float64
		if member.PreReset != nil {
			preResetUSD = member.PreReset.USD()
		}
		history, err := readQuotaHistory(srv.quotaPath(group, member.Name, pool.Name))
		if err != nil {
			exclude(member.Name, "history_missing")
			continue
		}
		first := len(input.Points)
		memberValid := true
		for line := range bytes.Lines(history) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var entry sample
			if json.Unmarshal(trimmed, &entry) != nil || entry.Used == nil || entry.Pool != pool.Name ||
				entry.Reset != pool.Reset || entry.Read <= 0 ||
				entry.Read >= pool.Reset || entry.Read > entry.At {
				exclude(member.Name, "history_invalid")
				memberValid = false
				break
			}
			if entry.Read < pool.Start {
				if pool.earlyResetFloorMS > 0 && entry.Reset == pool.Reset {
					// Pre-reset readings in the same natural Reset are expected after an early reset;
					// skip them instead of breaking because multi-device writes may arrive out of order.
					continue
				}
				exclude(member.Name, "history_invalid")
				memberValid = false
				break
			}
			if entry.At > member.At {
				continue
			}
			if quotaEntryExcludedByUsageSince(entry, usageSince, member.USD()+preResetUSD, true) {
				continue
			}
			if entry.At-entry.Read > int64(2*input.IntervalSeconds)*1000 {
				entry.Incomplete = true
			}
			input.Points = append(input.Points, QuotaPoint{Name: member.Name, At: entry.At, Window: entry.Window})
		}
		if memberValid && (len(input.Points) == first || input.Points[first].At != member.At) {
			exclude(member.Name, "history_mismatch")
		}
		slices.Reverse(input.Points[first:])
	}
	if len(tracked) == 0 || len(input.Excluded) >= len(tracked) {
		input.Limited = true
	}
	slices.SortStableFunc(input.Points, func(left, right QuotaPoint) int {
		return cmp.Compare(left.At, right.At)
	})
	return input
}
