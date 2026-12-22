package family

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

const (
	maxMemberTimelinePoints = 96
	maxBucketTimelinePoints = 180
)

type tokenRate struct {
	input     float64
	output    float64
	cacheRead float64
}

var publicTokenRates = map[string]tokenRate{
	"gemini-4-neon":                      {3.0, 15.0, 0.15},
	"gemini-4-helium":                    {1.5, 7.5, 0.075},
	"gemini-helium":                      {1.5, 7.5, 0.075},
	"gemini-4-hydrogen":                  {1.5, 7.5, 0.075},
	"gemini-4-carbon":                    {4.0, 20.0, 0.20},
	"gemini-4-argon":                     {4.0, 20.0, 0.20},
	"gemini-3.1-pro-preview":             {2.0, 12.0, 0.20},
	"gemini-3.1-pro-preview-customtools": {2.0, 12.0, 0.20},
	"gemini-pro-latest":                  {2.0, 12.0, 0.20},
	"gemini-3.5-flash":                   {1.5, 9.0, 0.15},
	"gemini-3.6-flash":                   {0.75, 3.75, 0.075},
	"gemini-3.7-flash":                   {0.75, 3.75, 0.075},
	"gemini-3.8-flash":                   {0.75, 3.75, 0.075},
	"gemini-flash-latest":                {0.75, 3.75, 0.075},
	"gemini-2.5-pro":                     {0.75, 3.75, 0.075},
	"gemini-3-flash-preview":             {0.5, 3.0, 0.05},
	"gemini-2.5-flash":                   {0.3, 2.5, 0.03},
	"gemini-3.5-flash-lite":              {0.3, 2.5, 0.03},
	"gemini-flash-lite-latest":           {0.3, 2.5, 0.03},
	"gemini-3.1-flash-lite":              {0.25, 1.5, 0.025},
	"gemini-2.5-flash-lite":              {0.1, 0.4, 0.01},
	"claude-opus-4-5":                    {5.0, 25.0, 0.50},
	"claude-opus-4-6":                    {5.0, 25.0, 0.50},
	"claude-opus-4-7":                    {5.0, 25.0, 0.50},
	"claude-opus-4-8":                    {5.0, 25.0, 0.50},
	"claude-opus-5":                      {5.0, 25.0, 0.50},
	"claude-opus-5-5":                    {4.0, 20.0, 0.20},
	"claude-sonnet-4-6":                  {3.0, 15.0, 0.30},
	"claude-sonnet-5":                    {2.0, 10.0, 0.20},
	"claude-sonnet-5-5":                  {2.0, 10.0, 0.10},
	"claude-haiku-4-5":                   {1.0, 5.0, 0.10},
	"claude-haiku-5-5":                   {0.1, 0.5, 0.01},
	"claude-fable-5":                     {10.0, 50.0, 1.0},
	"claude-fable-5-1":                   {10.0, 50.0, 0.25},
	"claude-fable-5-2":                   {8.0, 40.0, 0.20},
	"gpt-6-astra":                        {10.0, 50.0, 1.0},
	"gpt-6.2-astra":                      {8.0, 40.0, 0.40},
	"gpt-6.3-astra":                      {8.0, 40.0, 0.40},
	"gpt-6-sol":                          {2.0, 10.0, 0.20},
	"gpt-6.1-sol":                        {2.0, 10.0, 0.10},
	"gpt-6.2-sol":                        {2.0, 10.0, 0.10},
	"gpt-6.1-terra":                      {1.0, 5.0, 0.05},
	"gpt-6-luna":                         {0.1, 0.5, 0.01},
	"gpt-5.6":                            {5.0, 30.0, 0.50},
	"gpt-5.5":                            {5.0, 30.0, 0.50},
	"gpt-5.4":                            {2.5, 15.0, 0.25},
	"gpt-5.3-codex":                      {1.75, 14.0, 0.175},
	"gpt-5.2":                            {1.75, 14.0, 0.175},
	"gpt-5.1":                            {1.25, 10.0, 0.125},
	"gpt-4.1":                            {2.0, 8.0, 0.50},
	"gpt-4o":                             {2.5, 10.0, 1.25},
}

func lookupTokenRate(model, poolName string) tokenRate {
	key := strings.ToLower(strings.TrimSpace(model))
	if r, ok := publicTokenRates[key]; ok {
		return r
	}
	for name, r := range publicTokenRates {
		if strings.HasPrefix(key, name) {
			return r
		}
	}
	switch {
	case strings.Contains(key, "neon"):
		return tokenRate{3.0, 15.0, 0.15}
	case strings.Contains(key, "helium"), strings.Contains(key, "hydrogen"):
		return tokenRate{1.5, 7.5, 0.075}
	case strings.Contains(key, "carbon"), strings.Contains(key, "argon"):
		return tokenRate{4.0, 20.0, 0.20}
	case strings.Contains(key, "opus"):
		return tokenRate{5.0, 25.0, 0.50}
	case strings.Contains(key, "sonnet"):
		return tokenRate{3.0, 15.0, 0.30}
	case strings.Contains(key, "haiku"):
		return tokenRate{1.0, 5.0, 0.10}
	case strings.Contains(key, "astra"):
		return tokenRate{8.0, 40.0, 0.40}
	case strings.Contains(key, "flash"):
		return tokenRate{0.75, 3.75, 0.075}
	case strings.Contains(key, "gemini"):
		return tokenRate{2.0, 12.0, 0.20}
	case strings.Contains(key, "claude"):
		return tokenRate{3.0, 15.0, 0.30}
	case strings.Contains(key, "gpt"):
		return tokenRate{2.5, 15.0, 0.25}
	}
	if strings.EqualFold(poolName, "Gemini") {
		return tokenRate{3.0, 15.0, 0.15}
	}
	return tokenRate{3.0, 15.0, 0.30}
}

func estimateTokensFromUSD(inUSD, outUSD, cacheUSD float64, r tokenRate) (int64, int64, int64) {
	var inTok, outTok, cacheTok int64
	if inUSD > 0 && r.input > 0 {
		inTok = int64(math.Round(inUSD / r.input * 1e6))
	}
	if outUSD > 0 && r.output > 0 {
		outTok = int64(math.Round(outUSD / r.output * 1e6))
	}
	if cacheUSD > 0 && r.cacheRead > 0 {
		cacheTok = int64(math.Round(cacheUSD / r.cacheRead * 1e6))
	}
	return max(int64(0), inTok), max(int64(0), outTok), max(int64(0), cacheTok)
}

func resolveAmountTokens(amount Amount, poolName string) (inTok, outTok, cacheTok, totalTok int64, estimated bool) {
	if total := amount.TotalTokens(); total > 0 {
		return amount.InputTokens, amount.OutputTokens, amount.CacheTokens, total, false
	}
	if amount.USD() <= 0 {
		return 0, 0, 0, 0, false
	}
	if len(amount.Models) > 0 {
		var remIn, remOut, remCache float64
		remIn, remOut, remCache = amount.Input, amount.Output, amount.Cache
		for _, m := range amount.Models {
			if m.TotalTokens() > 0 {
				inTok += m.InputTokens
				outTok += m.OutputTokens
				cacheTok += m.CacheTokens
			} else if m.USD() > 0 {
				r := lookupTokenRate(m.Model, poolName)
				mi, mo, mc := estimateTokensFromUSD(m.Input, m.Output, m.Cache, r)
				inTok += mi
				outTok += mo
				cacheTok += mc
			}
			remIn -= m.Input
			remOut -= m.Output
			remCache -= m.Cache
		}
		if remIn > 1e-6 || remOut > 1e-6 || remCache > 1e-6 {
			r := lookupTokenRate("", poolName)
			ei, eo, ec := estimateTokensFromUSD(max(0, remIn), max(0, remOut), max(0, remCache), r)
			inTok += ei
			outTok += eo
			cacheTok += ec
		}
		return inTok, outTok, cacheTok, inTok + outTok + cacheTok, true
	}
	r := lookupTokenRate("", poolName)
	inTok, outTok, cacheTok = estimateTokensFromUSD(amount.Input, amount.Output, amount.Cache, r)
	return inTok, outTok, cacheTok, inTok + outTok + cacheTok, true
}

func stripAmountTokens(amount Amount) Amount {
	amount.InputTokens = 0
	amount.OutputTokens = 0
	amount.CacheTokens = 0
	if len(amount.Models) > 0 {
		models := make([]ModelAmount, len(amount.Models))
		for i, m := range amount.Models {
			m.InputTokens = 0
			m.OutputTokens = 0
			m.CacheTokens = 0
			models[i] = m
		}
		amount.Models = models
	}
	return amount
}

func clampPercent(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return math.Round(value*100) / 100
}

func (srv *Server) alignedMemberUSDAtRead(group string, pool *Pool, member Member, readMS int64) (float64, bool) {
	if member.Coverage == "exempt" {
		return 0, true
	}
	if member.USD() == 0 && member.At == 0 {
		return 0, true
	}
	// If the member's latest upload itself is at or before readMS, its full
	// cumulative USD is already aligned to readMS.
	if member.At > 0 && member.At <= readMS {
		return member.USD(), true
	}
	// If the member uploaded 30-min buckets, sum exact buckets up to readMS.
	if len(member.buckets) > 0 && readMS > 0 {
		var sum float64
		for _, b := range member.buckets {
			if b.At*1000 <= readMS {
				sum += b.USD()
			}
		}
		if sum > member.USD() {
			sum = member.USD()
		}
		return math.Round(sum*10000) / 10000, true
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	var bestTS int64
	var bestUSD float64
	found := false
	if srv != nil && srv.dir != "" && cycleStart > 0 && pool.Reset > cycleStart {
		if history, err := readQuotaHistory(srv.quotaPath(group, member.Name, pool.Name)); err == nil && len(history) > 0 {
			for line := range bytes.Lines(history) {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) == 0 {
					continue
				}
				var entry sample
				if json.Unmarshal(trimmed, &entry) != nil || entry.Pool != pool.Name {
					continue
				}
				if pool.Reset > 0 && entry.Reset != 0 && entry.Reset != pool.Reset {
					continue
				}
				ts := entry.Read
				if ts <= 0 {
					ts = entry.At
				}
				if ts < cycleStart || ts >= pool.Reset {
					continue
				}
				if ts <= readMS && ts >= bestTS {
					usdVal := entry.Amount.USD()
					if entry.Read == ts && entry.AtRead > 0 && entry.AtRead <= usdVal+1e-6 {
						usdVal = entry.AtRead
					}
					bestTS = ts
					bestUSD = usdVal
					found = true
				}
			}
		}
	}
	if !found && len(member.Timeline) > 0 {
		for _, pt := range member.Timeline {
			if pt.At > 0 && pt.At <= readMS && pt.At >= bestTS {
				bestTS = pt.At
				bestUSD = pt.USD
				found = true
			}
		}
	}
	return bestUSD, found
}

func (srv *Server) populatePoolAlignment(group string, pool *Pool) {
	if pool == nil {
		return
	}
	if pool.Used != nil && pool.Read > 0 {
		pool.QuotaReadAt = pool.Read / 1000
		if pool.QuotaSource == "" {
			pool.QuotaSource = "member"
		}
	}
	if pool.LastUsageAt == 0 {
		var maxUsageMS int64
		for _, m := range pool.Members {
			if m.Coverage == "exempt" {
				continue
			}
			if m.At > maxUsageMS && m.USD() > 0 {
				maxUsageMS = m.At
			}
		}
		if maxUsageMS > 0 {
			pool.LastUsageAt = maxUsageMS / 1000
		}
	}
	if pool.QuotaReadAt > 0 && pool.LastUsageAt > pool.QuotaReadAt+60 {
		pool.QuotaBehindUsage = true
		pool.QuotaLagSeconds = pool.LastUsageAt - pool.QuotaReadAt
	} else {
		pool.QuotaBehindUsage = false
		pool.QuotaLagSeconds = 0
	}
	if pool.QuotaBehindUsage && pool.AtRead <= 0 && pool.Used != nil && *pool.Used > 0 && pool.Read > 0 {
		var alignedSum float64
		allAligned := true
		hasActive := false
		for _, m := range pool.Members {
			if m.Coverage == "exempt" {
				continue
			}
			if m.USD() > 0 || m.At > 0 {
				hasActive = true
			}
			v, ok := srv.alignedMemberUSDAtRead(group, pool, m, pool.Read)
			if !ok {
				allAligned = false
				break
			}
			alignedSum += v
		}
		if hasActive && allAligned && alignedSum > 0 && alignedSum <= pool.Total.USD()+1e-6 {
			pool.AtRead = math.Round(alignedSum*10000) / 10000
		}
	}
}

func resolveFullWindowUSD(pool *Pool) (float64, string) {
	if pool.Estimate > 0 {
		return pool.Estimate, "estimate"
	}
	if pool.Reason == "recovered" && (pool.Used == nil || *pool.Used < 1) {
		return 0, ""
	}
	if pool.QuotaBehindUsage {
		if pool.Used != nil && *pool.Used > 0 && pool.AtRead > 0 {
			return pool.AtRead / (*pool.Used / 100.0), "pool_share"
		}
		return 0, ""
	}
	if pool.Used != nil && *pool.Used > 0 && pool.Total.USD() > 0 {
		return pool.Total.USD() / (*pool.Used / 100.0), "pool_share"
	}
	return 0, ""
}

func (srv *Server) enrichMemberMetrics(group string, pool *Pool) {
	if pool == nil {
		return
	}
	srv.populatePoolAlignment(group, pool)
	if len(pool.Members) == 0 {
		return
	}
	fullWindowUSD, basis := resolveFullWindowUSD(pool)
	poolTotalUSD := pool.Total.USD()
	var calibratedCap float64
	auditMembers := map[string]float64{}
	if pool.Audit != nil && pool.Audit.CapacityX != nil && *pool.Audit.CapacityX > 0 {
		calibratedCap = *pool.Audit.CapacityX
		for _, am := range pool.Audit.Members {
			if am.EstimatedX != nil {
				auditMembers[am.Name] = *am.EstimatedX
			}
		}
	}
	poolCapX := calibratedCap
	if poolCapX <= 0 && srv != nil && srv.capacities != nil {
		poolCapX = srv.capacities[group][pool.Name]
	}

	mergedBuckets := map[int64]UsageBucket{}
	var mergedTailAt int64
	hasAnyBuckets := false
	allReportedHaveBuckets := true

	for index := range pool.Members {
		member := &pool.Members[index]
		// Resolve effective soft-limit percentage for every member (including exempt).
		var limitPct float64
		if member.QuotaLimitX > 0 && poolCapX > 0 {
			limitPct = clampPercent(member.QuotaLimitX / poolCapX * 100.0)
			member.QuotaLimitPct = limitPct
		} else if member.QuotaLimitPct > 0 {
			limitPct = clampPercent(member.QuotaLimitPct)
			member.QuotaLimitPct = limitPct
		}
		if member.Coverage == "exempt" {
			continue
		}
		rawAmount := member.Amount
		inTok, outTok, cacheTok, totalTok, estimated := resolveAmountTokens(rawAmount, pool.Name)
		if len(member.Devices) > 0 {
			var devInSum, devOutSum, devCacheSum, devTotalSum int64
			anyDevEstimated := false
			for dIdx := range member.Devices {
				dev := &member.Devices[dIdx]
				di, do, dc, dt, dest := resolveAmountTokens(dev.amount, pool.Name)
				dev.TotalTokens = dt
				dev.EstimatedTokens = dest
				devInSum += di
				devOutSum += do
				devCacheSum += dc
				devTotalSum += dt
				if dest {
					anyDevEstimated = true
				}
			}
			if len(member.Devices) > 1 && anyDevEstimated {
				inTok, outTok, cacheTok, totalTok, estimated = devInSum, devOutSum, devCacheSum, devTotalSum, true
			}
		}
		memberUSD := rawAmount.USD()
		if len(member.buckets) > 0 {
			hasAnyBuckets = true
			for _, b := range member.buckets {
				cur := mergedBuckets[b.At]
				cur.At = b.At
				cur.Input += b.Input
				cur.Output += b.Output
				cur.Cache += b.Cache
				cur.InputTokens += b.InputTokens
				cur.OutputTokens += b.OutputTokens
				cur.CacheTokens += b.CacheTokens
				mergedBuckets[b.At] = cur
			}
			if member.At > mergedTailAt {
				mergedTailAt = member.At
			}
		} else if memberUSD > 0 {
			allReportedHaveBuckets = false
		}
		if member.At > 0 || memberUSD > 0 || len(member.buckets) > 0 {
			if len(member.buckets) > 0 {
				if tl := bucketTimeline(member.buckets, pool, member.At, rawAmount, fullWindowUSD); len(tl) > 0 {
					member.Timeline = tl
					member.TimelineSource = "buckets"
				}
			}
			if len(member.Timeline) == 0 {
				member.Timeline = srv.memberTimeline(group, pool, *member, rawAmount, fullWindowUSD)
				if len(member.Timeline) > 0 {
					member.TimelineSource = "samples"
				}
			}
		}
		if totalTok > 0 {
			member.TotalTokens = totalTok
			member.EstimatedTokens = estimated
			if estimated {
				member.InputTokens = inTok
				member.OutputTokens = outTok
				member.CacheTokens = cacheTok
			}
		}
		if poolTotalUSD > 0 && (member.At > 0 || memberUSD > 0) {
			share := clampPercent(memberUSD / poolTotalUSD * 100.0)
			member.SharePct = &share
		}
		if fullWindowUSD > 0 && (member.At > 0 || memberUSD > 0) {
			pct := clampPercent(memberUSD / fullWindowUSD * 100.0)
			member.WindowPct = &pct
			member.WindowPctBasis = basis
		} else if calibratedCap > 0 {
			if estX, ok := auditMembers[member.Name]; ok && estX >= 0 {
				pct := clampPercent(estX / calibratedCap * 100.0)
				member.WindowPct = &pct
				member.WindowPctBasis = "calibrated"
			}
		}
		if limitPct > 0 && member.WindowPct != nil {
			usedOfLimit := math.Round((*member.WindowPct/limitPct)*10000) / 100
			member.QuotaLimitUsedPct = &usedOfLimit
			member.OverQuotaLimit = *member.WindowPct > limitPct+1e-6
		} else if member.QuotaLimitX > 0 {
			if estX, ok := auditMembers[member.Name]; ok && estX >= 0 {
				usedOfLimit := math.Round((estX/member.QuotaLimitX)*10000) / 100
				member.QuotaLimitUsedPct = &usedOfLimit
				member.OverQuotaLimit = estX > member.QuotaLimitX+1e-6
			}
		}
	}

	if hasAnyBuckets && len(mergedBuckets) > 0 {
		list := make([]UsageBucket, 0, len(mergedBuckets))
		var sumAmt Amount
		for _, b := range mergedBuckets {
			list = append(list, b)
			sumAmt.Input += b.Input
			sumAmt.Output += b.Output
			sumAmt.Cache += b.Cache
			sumAmt.InputTokens += b.InputTokens
			sumAmt.OutputTokens += b.OutputTokens
			sumAmt.CacheTokens += b.CacheTokens
		}
		slices.SortFunc(list, func(left, right UsageBucket) int {
			return cmp.Compare(left.At, right.At)
		})
		targetAmt := sumAmt
		if allReportedHaveBuckets {
			targetAmt = pool.Total
		}
		if mergedTailAt < pool.Read {
			mergedTailAt = pool.Read
		}
		pool.UsageTimeline = bucketTimeline(list, pool, mergedTailAt, targetAmt, fullWindowUSD)
	}
}

func bucketTimeline(rawBuckets []UsageBucket, pool *Pool, tailAt int64, rawAmount Amount, fullWindowUSD float64) []MemberPoint {
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	if cycleStart <= 0 || pool.Reset <= cycleStart {
		return nil
	}
	minAt := cycleStart/1000 - BucketSeconds
	filtered := make([]UsageBucket, 0, len(rawBuckets))
	for _, b := range rawBuckets {
		if b.At <= 0 || b.At < minAt || b.At*1000 >= pool.Reset {
			continue
		}
		if b.USD() <= 0 && b.TotalTokens() <= 0 {
			continue
		}
		filtered = append(filtered, b)
	}
	if len(filtered) == 0 {
		return nil
	}
	slices.SortFunc(filtered, func(left, right UsageBucket) int {
		return cmp.Compare(left.At, right.At)
	})

	// Estimate token ratio fallback if buckets carry USD without tokens.
	finalIn, finalOut, finalCache, finalTotal, finalEstimated := resolveAmountTokens(rawAmount, pool.Name)
	rawUSD := rawAmount.USD()

	points := make([]MemberPoint, 0, len(filtered)*2+2)
	zeroPct := 0.0
	anchor := MemberPoint{At: cycleStart, USD: 0, DeltaUSD: 0}
	if fullWindowUSD > 0 {
		anchor.WindowPct = &zeroPct
	}
	points = append(points, anchor)

	var cumUSD float64
	var cumIn, cumOut, cumCache int64
	anyEstimated := false
	for _, b := range filtered {
		bStartMS := max(cycleStart, b.At*1000)
		bEndMS := min(pool.Reset, (b.At+BucketSeconds)*1000)
		if tailAt > 0 && bEndMS > tailAt && bStartMS <= tailAt {
			bEndMS = max(bStartMS, tailAt)
		}
		if bEndMS <= bStartMS {
			bEndMS = min(pool.Reset, bStartMS+1000)
		}
		// Insert flat plateau hold corner at bucket start if idle gap > 1 minute.
		last := points[len(points)-1]
		if bStartMS > last.At+60000 {
			hold := MemberPoint{
				At:              bStartMS,
				USD:             last.USD,
				DeltaUSD:        0,
				InputTokens:     last.InputTokens,
				OutputTokens:    last.OutputTokens,
				CacheTokens:     last.CacheTokens,
				TotalTokens:     last.TotalTokens,
				EstimatedTokens: last.EstimatedTokens,
				WindowPct:       cloneFloat(last.WindowPct),
			}
			points = append(points, hold)
		}

		bUSD := b.USD()
		cumUSD += bUSD
		if b.TotalTokens() > 0 {
			cumIn += b.InputTokens
			cumOut += b.OutputTokens
			cumCache += b.CacheTokens
		} else if bUSD > 0 {
			anyEstimated = true
			if rawUSD > 0 && finalTotal > 0 {
				frac := bUSD / rawUSD
				cumIn += int64(math.Round(float64(finalIn) * frac))
				cumOut += int64(math.Round(float64(finalOut) * frac))
				cumCache += int64(math.Round(float64(finalCache) * frac))
			} else {
				r := lookupTokenRate("", pool.Name)
				ei, eo, ec := estimateTokensFromUSD(b.Input, b.Output, b.Cache, r)
				cumIn += ei
				cumOut += eo
				cumCache += ec
			}
		}

		pt := MemberPoint{
			At:              bEndMS,
			USD:             math.Round(cumUSD*10000) / 10000,
			DeltaUSD:        math.Round(bUSD*10000) / 10000,
			InputTokens:     cumIn,
			OutputTokens:    cumOut,
			CacheTokens:     cumCache,
			TotalTokens:     cumIn + cumOut + cumCache,
			EstimatedTokens: anyEstimated,
		}
		if fullWindowUSD > 0 {
			wp := clampPercent(cumUSD / fullWindowUSD * 100.0)
			pt.WindowPct = &wp
		}
		points = append(points, pt)
	}

	// Hold flat from last active bucket to latest upload/read time within cycle.
	endAt := tailAt
	if endAt >= pool.Reset {
		endAt = pool.Reset - 1000
	}
	last := points[len(points)-1]
	if rawUSD > cumUSD+0.005 {
		finalAt := max(last.At, endAt)
		if finalAt >= pool.Reset {
			finalAt = last.At
		}
		delta := math.Max(0, rawUSD-cumUSD)
		pt := MemberPoint{
			At:              finalAt,
			USD:             math.Round(rawUSD*10000) / 10000,
			DeltaUSD:        math.Round(delta*10000) / 10000,
			InputTokens:     max(cumIn, finalIn),
			OutputTokens:    max(cumOut, finalOut),
			CacheTokens:     max(cumCache, finalCache),
			TotalTokens:     max(cumIn+cumOut+cumCache, finalTotal),
			EstimatedTokens: anyEstimated || finalEstimated,
		}
		if fullWindowUSD > 0 {
			wp := clampPercent(rawUSD / fullWindowUSD * 100.0)
			pt.WindowPct = &wp
		}
		if finalAt == last.At {
			pt.DeltaUSD = math.Round((last.DeltaUSD+delta)*10000) / 10000
			points[len(points)-1] = pt
		} else {
			points = append(points, pt)
		}
	} else if endAt > last.At+60000 {
		hold := MemberPoint{
			At:              endAt,
			USD:             last.USD,
			DeltaUSD:        0,
			InputTokens:     last.InputTokens,
			OutputTokens:    last.OutputTokens,
			CacheTokens:     last.CacheTokens,
			TotalTokens:     last.TotalTokens,
			EstimatedTokens: last.EstimatedTokens,
			WindowPct:       cloneFloat(last.WindowPct),
		}
		points = append(points, hold)
	}

	return downsampleMemberTimeline(points, maxBucketTimelinePoints)
}

func (srv *Server) memberTimeline(group string, pool *Pool, member Member, rawAmount Amount, fullWindowUSD float64) []MemberPoint {
	type rawSample struct {
		at     int64
		read   int64
		amount Amount
		used   *float64
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	var samples []rawSample
	if srv != nil && srv.dir != "" && cycleStart > 0 && pool.Reset > cycleStart {
		if history, err := readQuotaHistory(srv.quotaPath(group, member.Name, pool.Name)); err == nil && len(history) > 0 {
			for line := range bytes.Lines(history) {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) == 0 {
					continue
				}
				var entry sample
				if json.Unmarshal(trimmed, &entry) != nil {
					continue
				}
				if entry.Pool != pool.Name {
					continue
				}
				if pool.Reset > 0 && entry.Reset != 0 && entry.Reset != pool.Reset {
					continue
				}
				ts := entry.Read
				if ts <= 0 {
					ts = entry.At
				}
				if ts < cycleStart || ts >= pool.Reset {
					continue
				}
				if member.At > 0 && entry.At > member.At {
					continue
				}
				samples = append(samples, rawSample{
					at:     entry.At,
					read:   ts,
					amount: entry.Amount,
					used:   cloneFloat(entry.Used),
				})
			}
		}
	}
	slices.SortStableFunc(samples, func(left, right rawSample) int {
		if diff := cmp.Compare(left.read, right.read); diff != 0 {
			return diff
		}
		return cmp.Compare(left.at, right.at)
	})

	// Deduplicate by read timestamp, keeping latest At.
	dedup := make([]rawSample, 0, len(samples)+1)
	for _, s := range samples {
		if n := len(dedup); n > 0 && dedup[n-1].read == s.read {
			dedup[n-1] = s
		} else {
			dedup = append(dedup, s)
		}
	}

	// Ensure latest member state is reflected at the end of the series.
	currentTS := member.At
	if currentTS <= 0 {
		currentTS = pool.Read
	}
	if currentTS > 0 && (cycleStart == 0 || currentTS >= cycleStart) && (pool.Reset == 0 || currentTS < pool.Reset) {
		if len(dedup) == 0 || currentTS > dedup[len(dedup)-1].read+60000 || math.Abs(rawAmount.USD()-dedup[len(dedup)-1].amount.USD()) > 1e-4 {
			if len(dedup) > 0 && currentTS <= dedup[len(dedup)-1].read {
				dedup[len(dedup)-1].amount = rawAmount
				if pool.Used != nil {
					dedup[len(dedup)-1].used = cloneFloat(pool.Used)
				}
			} else {
				dedup = append(dedup, rawSample{
					at:     currentTS,
					read:   currentTS,
					amount: rawAmount,
					used:   cloneFloat(pool.Used),
				})
			}
		}
	}

	if len(dedup) == 0 {
		return nil
	}

	points := make([]MemberPoint, 0, len(dedup)+1)
	if len(dedup) == 1 && cycleStart > 0 && dedup[0].read > cycleStart {
		zeroPct := 0.0
		anchor := MemberPoint{At: cycleStart, USD: 0}
		if fullWindowUSD > 0 {
			anchor.WindowPct = &zeroPct
		}
		points = append(points, anchor)
	}

	var prevUSD float64
	for i, s := range dedup {
		cumUSD := s.amount.USD()
		if cumUSD < prevUSD {
			cumUSD = prevUSD
		}
		var delta float64
		if len(points) > 0 {
			delta = math.Max(0, cumUSD-prevUSD)
		} else if i == 0 {
			delta = 0
		}
		prevUSD = cumUSD
		inTok, outTok, cacheTok, totalTok, estimated := resolveAmountTokens(s.amount, pool.Name)
		pt := MemberPoint{
			At:              s.read,
			USD:             math.Round(cumUSD*10000) / 10000,
			DeltaUSD:        math.Round(delta*10000) / 10000,
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheTokens:     cacheTok,
			TotalTokens:     totalTok,
			EstimatedTokens: estimated,
			PoolUsed:        s.used,
		}
		if fullWindowUSD > 0 {
			wp := clampPercent(cumUSD / fullWindowUSD * 100.0)
			pt.WindowPct = &wp
		}
		points = append(points, pt)
	}

	return downsampleMemberTimeline(points, maxMemberTimelinePoints)
}

func downsampleMemberTimeline(points []MemberPoint, limit int) []MemberPoint {
	n := len(points)
	if n <= limit || limit < 2 {
		return points
	}
	keep := make([]bool, n)
	keep[0] = true
	keep[n-1] = true
	kept := 2
	for i := 1; i < n-1; i++ {
		if points[i].DeltaUSD > 0.005 {
			if !keep[i] {
				keep[i] = true
				kept++
			}
			if i-1 > 0 && !keep[i-1] {
				keep[i-1] = true
				kept++
			}
		}
	}
	var out []MemberPoint
	if kept <= limit {
		need := limit - kept
		if need > 0 {
			var candidates []int
			for i := 1; i < n-1; i++ {
				if !keep[i] {
					candidates = append(candidates, i)
				}
			}
			if len(candidates) <= need {
				for _, idx := range candidates {
					keep[idx] = true
				}
			} else {
				for k := 0; k < need; k++ {
					pos := int(math.Round(float64(k) * float64(len(candidates)-1) / float64(max(1, need-1))))
					keep[candidates[pos]] = true
				}
			}
		}
		out = make([]MemberPoint, 0, limit)
		for i, pt := range points {
			if keep[i] {
				out = append(out, pt)
			}
		}
	} else {
		// Too many active inflection points: bucket interior into (limit-2) uniform slices keeping last point in each bucket.
		out = make([]MemberPoint, 0, limit)
		out = append(out, points[0])
		buckets := limit - 2
		interior := n - 2
		for b := 0; b < buckets; b++ {
			endIdx := 1 + ((b+1)*interior)/buckets - 1
			if endIdx < 1 {
				endIdx = 1
			}
			if endIdx > n-2 {
				endIdx = n - 2
			}
			if out[len(out)-1].At != points[endIdx].At {
				out = append(out, points[endIdx])
			}
		}
		out = append(out, points[n-1])
	}

	// Recompute DeltaUSD across retained points so cumulative deltas match retained steps.
	for i := range out {
		if i == 0 {
			out[i].DeltaUSD = 0
		} else {
			d := math.Max(0, out[i].USD-out[i-1].USD)
			out[i].DeltaUSD = math.Round(d*10000) / 10000
		}
	}
	return out
}
