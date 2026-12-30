package family

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	EstimateBasisAligned      = "aligned"
	EstimateBasisLiveAtRead   = "live_at_read"
	EstimateBasisLiveTotal    = "live_total"
	EstimateBasisCycleHistory = "cycle_history"
	EstimateBasisPriorCycle   = "prior_cycle"
	EstimateBasisPlanHistory  = "plan_history"

	EstimateBiasNormal    = "normal"
	EstimateBiasLow       = "low"
	EstimateBiasHigh      = "high"
	EstimateBiasUncertain = "uncertain"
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
	"gemini-4-carbon":                    {10.0, 50.0, 0.50},
	"gemini-4-argon":                     {4.0, 20.0, 0.20},
	"gemini-pro-orchestrator":            {10.0, 50.0, 0.50},
	"gemini-pro-orchestrator-carbon":     {10.0, 50.0, 0.50},
	"gemini-pro-orchestrator-argon":      {4.0, 20.0, 0.20},
	"gemini-pro-orchestrator-g1-pro":     {4.0, 20.0, 0.20},
	"gemini-pro-orchestrator-neon":       {3.0, 15.0, 0.15},
	"gemini-pro-orchestrator-helium":     {1.5, 7.5, 0.075},
	"gemini-flash-worker-agy":            {1.5, 7.5, 0.075},
	"gemini-3.1-pro-preview":             {2.0, 12.0, 0.20},
	"gemini-3.1-pro-preview-customtools": {2.0, 12.0, 0.20},
	"gemini-3.1-pro":                     {2.0, 12.0, 0.20},
	"gemini-3-pro":                       {2.0, 12.0, 0.20},
	"gemini-pro-latest":                  {2.0, 12.0, 0.20},
	"gemini-3.5-flash":                   {1.5, 7.5, 0.15},
	"gemini-3.6-flash":                   {1.5, 7.5, 0.15},
	"gemini-3.7-flash":                   {1.5, 7.5, 0.15},
	"gemini-3.8-flash":                   {1.5, 7.5, 0.15},
	"gemini-flash-latest":                {1.5, 7.5, 0.15},
	"gemini-2.5-pro":                     {1.5, 7.5, 0.15},
	"gemini-3-flash-preview":             {0.5, 3.0, 0.05},
	"gemini-3-flash":                     {0.5, 3.0, 0.05},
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
	"claude-opus-5-6":                    {4.0, 20.0, 0.20},
	"claude-sonnet-4-6":                  {3.0, 15.0, 0.30},
	"claude-sonnet-5":                    {2.0, 10.0, 0.20},
	"claude-sonnet-5-5":                  {2.0, 10.0, 0.10},
	"claude-sonnet-5-6":                  {2.0, 10.0, 0.10},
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
	"gpt-5":                              {1.25, 10.0, 0.125},
	"gpt-5-mini":                         {0.25, 2.0, 0.025},
	"gpt-5-nano":                         {0.05, 0.4, 0.005},
	"gpt-4.1":                            {2.0, 8.0, 0.50},
	"gpt-4o":                             {2.5, 10.0, 1.25},
	"gpt-oss-120b":                       {0.15, 0.60, 0.015},
	"gpt-oss-20b":                        {0.05, 0.20, 0.005},
}

func lookupTokenRate(model, poolName string) tokenRate {
	key := strings.ToLower(strings.TrimSpace(model))
	if r, ok := publicTokenRates[key]; ok {
		return r
	}
	for _, suffix := range []string{"-extra-high", "-extra-low", "-minimal", "-low", "-medium", "-high", "-xhigh", "-thinking", "-tiered", "-trial"} {
		if strings.HasSuffix(key, suffix) {
			trimmed := strings.TrimSuffix(key, suffix)
			if r, ok := publicTokenRates[trimmed]; ok {
				return r
			}
			key = trimmed
		}
	}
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
	case strings.Contains(key, "helium"), strings.Contains(key, "hydrogen"), strings.Contains(key, "worker-agy"):
		return tokenRate{1.5, 7.5, 0.075}
	case strings.Contains(key, "carbon"):
		return tokenRate{10.0, 50.0, 0.50}
	case strings.Contains(key, "argon"), strings.Contains(key, "orchestrator"):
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
		return tokenRate{1.5, 7.5, 0.15}
	case strings.Contains(key, "gemini"):
		return tokenRate{2.0, 12.0, 0.20}
	case strings.Contains(key, "claude"):
		return tokenRate{3.0, 15.0, 0.30}
	case strings.Contains(key, "gpt-oss"):
		return tokenRate{0.15, 0.60, 0.015}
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

func (srv *Server) freshWindowMS() int64 {
	if srv != nil && srv.dir != "" {
		if policy, err := srv.readPolicy(); err == nil {
			return freshWindow(policy.IntervalSeconds)
		}
	}
	return freshMS
}

func (srv *Server) alignedMemberUSDAtRead(group string, pool *Pool, member Member, readMS int64) (float64, bool) {
	usd, ok, _ := srv.alignedMemberUSDAtReadWithGrace(group, pool, member, readMS, srv.freshWindowMS())
	return usd, ok
}

func (srv *Server) alignedMemberUSDAtReadWithGrace(group string, pool *Pool, member Member, readMS int64, fresh int64) (float64, bool, bool) {
	if member.Coverage == "exempt" {
		return 0, true, false
	}
	if member.At <= 0 || member.Coverage == "waiting" {
		return 0, false, false
	}
	var cycleStart int64
	if pool != nil {
		cycleStart = pool.Start
		if cycleStart == 0 && pool.Reset > 0 {
			cycleStart = pool.Reset - weekMS
		}
	}
	if cycleStart > 0 && member.At < cycleStart {
		return 0, true, false
	}
	if fresh <= 0 {
		fresh = freshMS
	}
	usageDevices := 0
	for _, d := range member.Devices {
		if !d.presenceOnly {
			usageDevices++
		}
	}
	if usageDevices > 1 {
		if readMS <= 0 {
			return 0, false, false
		}
		if member.At < readMS && member.Coverage == "stale" {
			return 0, false, false
		}
		usd, ok, grace := alignDevicesAtRead(member.Devices, readMS, fresh)
		if !ok {
			return 0, false, false
		}
		if usd > member.USD() {
			usd = member.USD()
		}
		return math.Round(usd*10000) / 10000, true, grace
	}
	if member.atReadUnaligned {
		return 0, false, false
	}
	// When the member's latest upload is strictly before readMS, only allow
	// fresh-sync grace if the member is not stale/waiting and the gap is within
	// the policy freshness window.
	if readMS > 0 && member.At < readMS {
		if member.Coverage == "stale" {
			return 0, false, false
		}
		if readMS-member.At > fresh {
			return 0, false, false
		}
		return member.USD(), true, true
	}
	// member.At >= readMS: the member reported at or after readMS, so historical
	// alignment at readMS remains valid even if the member later became stale at now.
	if readMS > 0 && member.At == readMS {
		return member.USD(), true, member.atReadGrace
	}
	if readMS > 0 && member.read == readMS && member.AtRead >= 0 && member.AtRead <= member.USD()+1e-6 {
		return math.Round(member.AtRead*10000) / 10000, true, member.atReadGrace
	}
	if member.USD() == 0 {
		return 0, true, false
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
		return math.Round(sum*10000) / 10000, true, false
	}
	var preResetUSD float64
	if member.PreReset != nil {
		preResetUSD = member.PreReset.USD()
	}
	var bestTS int64
	var bestUSD float64
	found := false
	if srv != nil && srv.dir != "" && pool != nil && cycleStart > 0 && pool.Reset > cycleStart {
		if entries, err := srv.readFilteredQuotaSamples(quotaSampleFilter{
			Group:      group,
			Member:     member.Name,
			Pool:       pool.Name,
			CycleStart: cycleStart,
			Reset:      pool.Reset,
			MaxUSD:     member.USD() + preResetUSD,
			HasMaxUSD:  true,
		}); err == nil && len(entries) > 0 {
			for _, entry := range entries {
				ts := entry.Read
				if ts <= 0 {
					ts = entry.At
				}
				if ts <= readMS && ts >= bestTS {
					usdVal := entry.Amount.USD()
					if entry.Read == ts && entry.AtRead > 0 && entry.AtRead <= usdVal+1e-6 {
						usdVal = entry.AtRead
					}
					if preResetUSD > 0.01 && usdVal > member.USD()+0.01 {
						usdVal = max(0.0, usdVal-preResetUSD)
						if usdVal > member.USD() {
							usdVal = member.USD()
						}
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
	return bestUSD, found, false
}

func (srv *Server) populatePoolAlignment(group string, pool *Pool) {
	if pool == nil {
		return
	}
	if srv != nil && srv.dir != "" {
		annotateActiveReserve(srv.dir, group, pool)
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
	if pool.QuotaBehindUsage && pool.Read > 0 {
		fresh := srv.freshWindowMS()
		var alignedSum float64
		allAligned := true
		hasActive := false
		usedGrace := false
		for i := range pool.Members {
			m := pool.Members[i]
			if m.Coverage == "exempt" {
				continue
			}
			if m.USD() > 0 || m.At > 0 {
				hasActive = true
			}
			v, ok, grace := srv.alignedMemberUSDAtReadWithGrace(group, pool, m, pool.Read, fresh)
			if !ok {
				pool.Members[i].AtRead = 0
				pool.Members[i].atReadGrace = false
				pool.Members[i].read = 0
				allAligned = false
				continue
			}
			if grace {
				usedGrace = true
			}
			if pool.Members[i].AtRead <= 0 || m.At > pool.Read || (m.read > 0 && m.read != pool.Read) {
				pool.Members[i].AtRead = v
				pool.Members[i].atReadGrace = grace
				pool.Members[i].read = pool.Read
			}
			alignedSum += v
		}
		if pool.AtRead <= 0 && pool.Used != nil && *pool.Used > 0 && hasActive && allAligned && alignedSum > 0 && alignedSum <= pool.Total.USD()+1e-6 {
			pool.AtRead = math.Round(alignedSum*10000) / 10000
			pool.atReadGrace = usedGrace
		}
	}
}

type estimateResult struct {
	Value float64
	Basis string
	Bias  string
	Note  string
}

func poolHasIncompleteOrMissing(pool *Pool) bool {
	if pool == nil {
		return false
	}
	if pool.Coverage != "" && pool.Coverage != "complete" {
		return true
	}
	if pool.Total.Incomplete || pool.Total.Retained || pool.Total.Overlap || pool.Total.Unpriced > 0 {
		return true
	}
	switch pool.Reason {
	case "coverage", "unpriced", "stale", "conflict":
		return true
	}
	for _, issue := range pool.Issues {
		switch issue {
		case "stale", "waiting", "retained", "evidence", "incomplete", "coverage", "coverage-start", "overlap", "unpriced":
			return true
		}
	}
	return false
}

func classifyEstimateBiasWithBaseline(pool *Pool, basis string, currentEst, baselineEst float64, hasPrejoinSuspect bool) (string, string) {
	behind := pool != nil && pool.QuotaBehindUsage
	recovered := pool != nil && pool.Reason == "recovered"
	incomplete := poolHasIncompleteOrMissing(pool)
	unpriced := 0
	used := 0.0
	totalUSD := 0.0
	if pool != nil {
		unpriced = pool.Total.Unpriced
		totalUSD = pool.Total.USD()
		if pool.Used != nil && !math.IsNaN(*pool.Used) && !math.IsInf(*pool.Used, 0) {
			used = *pool.Used
		}
	}

	// 1. Hard over-reported / spike-high detection (overrides static recovered/stale flags).
	// When an active reserve was deducted against a non-rest baseline (fRest <= 0),
	// require the raw un-deducted estimate to also exceed 1.30x baseline so
	// low-used% reserve subtraction never falsely flags normal spend as high.
	spikeByBaseline := baselineEst > 0 && currentEst > baselineEst*1.30
	if spikeByBaseline && pool != nil {
		resMeta := pool.reserve
		if r := pool.activeReserve; r > 0 && resMeta.total == 0 {
			resMeta.total = r
		}
		reserveDeduct := 0.0
		if !resMeta.leakSuspect && resMeta.total > 0 {
			reserveDeduct = capEffectiveReserve(used, resMeta.total)
		}
		hasCleanRestBaseline := resMeta.fRest > 0 && resMeta.restCount >= 1
		if reserveDeduct > 0 && !hasCleanRestBaseline && used > 0 {
			spend := pool.AtRead
			if spend <= 0 {
				spend = totalUSD
			}
			if spend > 0 {
				rawEst := roundMoney2(spend / (used / 100.0))
				if rawEst <= baselineEst*1.30 {
					spikeByBaseline = false
				}
			}
		}
	}
	spikeByPoolShare := baselineEst > 0 && used > 0 && (totalUSD/baselineEst)*100.0 > used*1.30
	if spikeByBaseline || spikeByPoolShare || hasPrejoinSuspect {
		if hasPrejoinSuspect {
			return EstimateBiasHigh, "异常偏高 · 疑似含入组前/组外旧账"
		}
		if behind {
			return EstimateBiasHigh, "可能偏高 · 额度读数落后于用量"
		}
		return EstimateBiasHigh, "明显偏高 · 显著高于本周期历史均值"
	}

	// 2. Hard under-reported / drop-low detection against steady baseline.
	if baselineEst > 0 && currentEst > 0 && currentEst < baselineEst*0.85 {
		if unpriced > 0 {
			return EstimateBiasLow, "可能偏低 · 含未定价调用或成员缺口"
		}
		if incomplete && recovered {
			return EstimateBiasLow, "可能偏低 · 低于稳态均值且有成员缺口"
		}
		if incomplete {
			return EstimateBiasLow, "可能偏低 · 有成员未上报/久未同步"
		}
		if recovered {
			return EstimateBiasLow, "可能偏低 · 低于本周期稳态均值"
		}
		return EstimateBiasLow, "明显偏低 · 显著低于本周期历史均值"
	}

	// 3. Within normal steady band [0.85 * baseline, 1.30 * baseline].
	if baselineEst > 0 && currentEst > 0 {
		if basis == EstimateBasisAligned && !recovered && !behind && !incomplete && unpriced == 0 {
			return EstimateBiasNormal, ""
		}
		relDiff := (currentEst - baselineEst) / baselineEst
		if math.Abs(relDiff) <= 0.05 {
			return EstimateBiasUncertain, "参考估值 · 接近周期稳态"
		}
		if relDiff > 0.05 {
			if behind {
				return EstimateBiasHigh, "可能偏高 · 额度读数落后于用量"
			}
			if recovered {
				return EstimateBiasHigh, "可能偏高 · 额度回升且高于稳态均值"
			}
			return EstimateBiasUncertain, "参考估值 · 略高于周期稳态"
		}
		if unpriced > 0 {
			return EstimateBiasLow, "可能偏低 · 含未定价调用或成员缺口"
		}
		if incomplete {
			return EstimateBiasLow, "可能偏低 · 低于稳态均值且有成员缺口"
		}
		if recovered {
			return EstimateBiasLow, "可能偏低 · 低于本周期稳态均值"
		}
		return EstimateBiasUncertain, "参考估值 · 略低于周期稳态"
	}

	// 4. Fallback when no steady baseline is available yet.
	// Note: recovered alone has ambiguous sign (smaller denominator can push ratio UP),
	// so never blindly classify recovered without baseline as EstimateBiasLow.
	if basis == EstimateBasisAligned {
		return EstimateBiasNormal, ""
	}
	if basis == EstimateBasisLiveTotal && behind {
		if incomplete || recovered {
			return EstimateBiasUncertain, "偏差待校 · 额度落后且记录不全"
		}
		return EstimateBiasHigh, "可能偏高 · 额度落后于用量"
	}
	if recovered && incomplete {
		return EstimateBiasUncertain, "偏差待校 · 额度回升且有成员未同步"
	}
	if recovered {
		return EstimateBiasUncertain, "偏差待校 · 周期内额度曾回升"
	}
	if unpriced > 0 {
		return EstimateBiasLow, "可能偏低 · 含未定价调用或成员缺口"
	}
	if incomplete {
		return EstimateBiasLow, "可能偏低 · 有成员未上报/久未同步"
	}
	if behind {
		return EstimateBiasUncertain, "按上次读数折算 · 额度待追平"
	}
	if basis == EstimateBasisLiveAtRead {
		return EstimateBiasUncertain, "按上次读数折算 · 待对齐"
	}
	if pool != nil && pool.Reason == "cutoff" {
		return EstimateBiasUncertain, "偏差待校 · 成员上报时间未对齐"
	}
	return EstimateBiasNormal, ""
}

func (srv *Server) cycleHistoryEstimate(group string, pool *Pool) float64 {
	if pool == nil {
		return 0
	}
	// First check pool.Observations (already merged with official snapshots when available),
	// preferring used >= 1% to avoid noisy division near 0%.
	for _, minUsed := range []float64{1.0, 0.0} {
		for i := len(pool.Observations) - 1; i >= 0; i-- {
			obs := pool.Observations[i]
			if obs.Used > minUsed && obs.Used <= 100 && obs.USD != nil && *obs.USD > 0 {
				if v := roundMoney2(*obs.USD / (obs.Used / 100.0)); v > 0 {
					return v
				}
			}
		}
	}
	if srv == nil || srv.dir == "" || group == "" {
		return 0
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	if cycleStart <= 0 || pool.Reset <= cycleStart {
		return 0
	}
	type memberPointRaw struct {
		member string
		at     int64
		read   int64
		used   float64
		usd    float64
	}
	var pts []memberPointRaw
	for _, m := range pool.Members {
		if m.Coverage == "exempt" {
			continue
		}
		isEarlyReset := pool.earlyResetFloorMS > 0 || m.PreReset != nil
		rawUSD := m.USD()
		if isEarlyReset && rawUSD <= 1e-6 {
			continue
		}
		var preResetUSD float64
		if m.PreReset != nil {
			preResetUSD = m.PreReset.USD()
		}
		entries, err := srv.readFilteredQuotaSamples(quotaSampleFilter{
			Group:       group,
			Member:      m.Name,
			Pool:        pool.Name,
			CycleStart:  cycleStart,
			Reset:       pool.Reset,
			MaxUSD:      rawUSD + preResetUSD,
			HasMaxUSD:   true,
			RequireUsed: true,
		})
		if err != nil || len(entries) == 0 {
			continue
		}
		var mPts []memberPointRaw
		for _, entry := range entries {
			if !(*entry.Used > 0 && *entry.Used <= 100) {
				continue
			}
			ts := entry.Read
			if ts <= 0 {
				ts = entry.At
			}
			u := entry.AtRead
			if u <= 0 {
				u = entry.Amount.USD()
			}
			if u <= 0 {
				continue
			}
			mPts = append(mPts, memberPointRaw{member: m.Name, at: entry.At, read: ts, used: *entry.Used, usd: u})
		}
		if len(mPts) == 0 {
			continue
		}
		if isEarlyReset {
			slices.SortStableFunc(mPts, func(a, b memberPointRaw) int {
				if diff := cmp.Compare(a.read, b.read); diff != 0 {
					return diff
				}
				return cmp.Compare(a.at, b.at)
			})
			dedup := make([]memberPointRaw, 0, len(mPts))
			for _, p := range mPts {
				if n := len(dedup); n > 0 && dedup[n-1].read == p.read {
					dedup[n-1] = p
				} else {
					dedup = append(dedup, p)
				}
			}
			splitIdx := -1
			if preResetUSD > 0.01 {
				for i := 1; i < len(dedup); i++ {
					prevU := dedup[i-1].usd
					curU := dedup[i].usd
					if prevU >= preResetUSD-0.05 && curU < prevU-preResetUSD*0.5 {
						splitIdx = i
						break
					}
				}
			}
			if splitIdx > 0 {
				for i := 0; i < splitIdx; i++ {
					dedup[i].usd = min(rawUSD, max(0.0, dedup[i].usd-preResetUSD))
				}
				for i := splitIdx; i < len(dedup); i++ {
					if dedup[i].usd > rawUSD+1e-6 {
						dedup[i].usd = rawUSD
					}
				}
			} else {
				allUnclipped := preResetUSD > 0.01 &&
					(dedup[len(dedup)-1].usd > rawUSD+0.01 ||
						(dedup[0].usd >= preResetUSD-0.01 && dedup[len(dedup)-1].usd >= preResetUSD+rawUSD-0.05))
				for i := range dedup {
					u := dedup[i].usd
					if allUnclipped || (preResetUSD > 0.01 && u > rawUSD+0.01) {
						dedup[i].usd = min(rawUSD, max(0.0, u-preResetUSD))
					} else if u > rawUSD+1e-6 {
						dedup[i].usd = rawUSD
					}
				}
			}
			for _, p := range dedup {
				if p.usd > 0 {
					pts = append(pts, p)
				}
			}
			continue
		}
		pts = append(pts, mPts...)
	}
	if len(pts) == 0 {
		return 0
	}
	slices.SortStableFunc(pts, func(a, b memberPointRaw) int {
		return cmp.Compare(a.read, b.read)
	})
	latestByMember := make(map[string]float64, len(pool.Members))
	type aggPoint struct {
		used float64
		usd  float64
	}
	var agg []aggPoint
	for i := 0; i < len(pts); {
		readTS := pts[i].read
		usedVal := pts[i].used
		for i < len(pts) && pts[i].read == readTS {
			if pts[i].usd > latestByMember[pts[i].member] {
				latestByMember[pts[i].member] = pts[i].usd
			}
			usedVal = pts[i].used
			i++
		}
		var sum float64
		for _, v := range latestByMember {
			sum += v
		}
		if sum > 0 && usedVal > 0 {
			agg = append(agg, aggPoint{used: usedVal, usd: sum})
		}
	}
	for _, minUsed := range []float64{1.0, 0.0} {
		for i := len(agg) - 1; i >= 0; i-- {
			if agg[i].used > minUsed && agg[i].used <= 100 && agg[i].usd > 0 {
				if v := roundMoney2(agg[i].usd / (agg[i].used / 100.0)); v > 0 {
					return v
				}
			}
		}
	}
	return 0
}

func isValidArchiveEstimate(h Closed) bool {
	if h.Estimate <= 0 || math.IsNaN(h.Estimate) || math.IsInf(h.Estimate, 0) {
		return false
	}
	return roundMoney2(h.Estimate) >= roundMoney2(h.USD())-1e-6
}

func isUnclampedNonOverlapArchiveEstimate(h Closed) bool {
	if !isValidArchiveEstimate(h) {
		return false
	}
	if h.Overlap {
		return false
	}
	return roundMoney2(h.Estimate) > roundMoney2(h.USD())+1e-6
}

func isReliableArchiveEstimate(h Closed) bool {
	return !h.Incomplete && isUnclampedNonOverlapArchiveEstimate(h)
}

func selectReliableHistoryEstimate(history []Closed) (float64, int64, bool) {
	// Pass 1: complete, non-overlapping, strictly above actual spend floor.
	for _, h := range history {
		if isReliableArchiveEstimate(h) {
			return roundMoney2(h.Estimate), h.End, true
		}
	}
	// Pass 2: valid, non-overlapping, strictly above actual spend floor (allowing
	// Incomplete=true archives such as early_reset with a missing member). Prefer
	// entries carrying a valid PrevUsed reading over ones without it.
	var fallbackPass2 *Closed
	for i := range history {
		h := history[i]
		if isUnclampedNonOverlapArchiveEstimate(h) {
			if validArchivePrevUsed(h.PrevUsed) {
				return roundMoney2(h.Estimate), h.End, true
			}
			if fallbackPass2 == nil {
				fallbackPass2 = &history[i]
			}
		}
	}
	if fallbackPass2 != nil {
		return roundMoney2(fallbackPass2.Estimate), fallbackPass2.End, true
	}
	// Pass 3: last-resort fallback to any valid non-inverted archive estimate.
	for _, h := range history {
		if isValidArchiveEstimate(h) {
			return roundMoney2(h.Estimate), h.End, true
		}
	}
	return 0, 0, false
}

func priorCycleEstimate(pool *Pool, allowLegacyTotal bool) float64 {
	if pool == nil || len(pool.History) == 0 {
		return 0
	}
	if est, _, ok := selectReliableHistoryEstimate(pool.History); ok {
		return est
	}
	if allowLegacyTotal {
		for _, h := range pool.History {
			if u := h.USD(); u > 0 {
				return roundMoney2(u)
			}
		}
	}
	return 0
}

// resolvePoolEstimateLocal implements Tiers 1-5a of full-window USD estimation:
// 1. aligned, 2. live_at_read, 3. live_total, 4. cycle_history, 5a. prior_cycle.
// Tier 5b (plan_history across families) is applied by applyCrossFamilyPlanEstimates
// or applyPlanHistoryEstimateForPool when Tiers 1-5a yield no basis.
func (srv *Server) resolvePoolEstimateLocal(group string, pool *Pool) estimateResult {
	if pool == nil {
		return estimateResult{}
	}
	used := 0.0
	if pool.Used != nil && !math.IsNaN(*pool.Used) && !math.IsInf(*pool.Used, 0) {
		used = *pool.Used
	}
	// Open active-window reservations inflate used% for a while and are
	// handed back later; the estimate divides by the used% without them.
	rawUsed, reserve := used, 0.0
	resMeta := pool.reserve
	if r := pool.activeReserve; r > 0 && resMeta.total == 0 {
		resMeta.total = r
		resMeta.same = r
	}
	if !resMeta.leakSuspect && resMeta.total > 0 {
		capped := capEffectiveReserve(used, resMeta.total)
		if capped > 0 {
			if capped+1e-6 < min(resMeta.total, maxActiveReserve) {
				resMeta.capped = true
				resMeta.same = math.Round(min(resMeta.same, capped)*100) / 100
				resMeta.carry = math.Round(max(0, capped-resMeta.same)*100) / 100
			}
			reserve = capped
			used -= reserve
		}
	}
	withReserve := func(res estimateResult, spend float64) estimateResult {
		if resMeta.leakSuspect && resMeta.leakGapUSD > 0 {
			res.Bias = EstimateBiasLow
			res.Note = fmt.Sprintf("可能偏低 · 疑似漏报/未上报（缺口约 $%.0f）", resMeta.leakGapUSD)
			return res
		}
		if reserve > 0 && res.Value > 0 && rawUsed > 0 {
			meta := resMeta
			meta.total = reserve
			res.Note = reservedNote(res.Note, meta, roundMoney2(spend/(rawUsed/100.0)))
		}
		return res
	}
	atRead := pool.AtRead
	totalUSD := pool.Total.USD()
	isRecovered := pool.Reason == "recovered"
	isCutoff := pool.Reason == "cutoff"
	incomplete := poolHasIncompleteOrMissing(pool)
	behind := pool.QuotaBehindUsage
	ownerEmail := pool.ownerEmail
	if ownerEmail == "" && srv != nil && srv.groups != nil && srv.groups[group] != nil {
		ownerEmail = srv.groups[group].Owner
	}
	baselineEst, _ := resolveSteadyBaselineEstimate(
		pool.Observations,
		pool.History,
		pool.Members,
		nil,
		pool.Start,
		pool.Reset,
		pool.Used,
		pool.memberJoinAt,
		ownerEmail,
		resMeta,
		used,
	)
	hasPrejoin := poolHasPrejoinSuspect(pool, baselineEst, ownerEmail)

	// Tier 1: aligned (exact real-time aligned reading, complete coverage, no recovery/lag/cutoff/grace).
	if used > 0 && used <= 100 && atRead > 0 && !behind && !isRecovered && !incomplete && !isCutoff && !pool.atReadGrace {
		val := pool.Estimate
		if val <= 0 || pool.EstimateBasis != "" || reserve > 0 || resMeta.leakSuspect {
			val = roundMoney2(atRead / (used / 100.0))
		}
		if val > 0 {
			bias, note := classifyEstimateBiasWithBaseline(pool, EstimateBasisAligned, val, baselineEst, hasPrejoin)
			return withReserve(estimateResult{
				Value: val,
				Basis: EstimateBasisAligned,
				Bias:  bias,
				Note:  note,
			}, atRead)
		}
	}

	// Tier 2: live_at_read (aligned reading snapshot even under recovered / lag / partial coverage).
	if used > 0 && used <= 100 && atRead > 0 && !(isRecovered && used < 1) {
		if val := roundMoney2(atRead / (used / 100.0)); val > 0 {
			bias, note := classifyEstimateBiasWithBaseline(pool, EstimateBasisLiveAtRead, val, baselineEst, hasPrejoin)
			return withReserve(estimateResult{
				Value: val,
				Basis: EstimateBasisLiveAtRead,
				Bias:  bias,
				Note:  note,
			}, atRead)
		}
	}

	// Tier 3: live_total (cumulative USD when atRead is unavailable).
	if used > 0 && used <= 100 && atRead <= 0 && totalUSD > 0 && !(isRecovered && used < 1) {
		if val := roundMoney2(totalUSD / (used / 100.0)); val > 0 {
			bias, note := classifyEstimateBiasWithBaseline(pool, EstimateBasisLiveTotal, val, baselineEst, hasPrejoin)
			return withReserve(estimateResult{
				Value: val,
				Basis: EstimateBasisLiveTotal,
				Bias:  bias,
				Note:  note,
			}, totalUSD)
		}
	}

	// Tier 4: cycle_history (latest valid observation / quota history point in current cycle).
	if val := srv.cycleHistoryEstimate(group, pool); val > 0 {
		return estimateResult{
			Value: val,
			Basis: EstimateBasisCycleHistory,
			Bias:  EstimateBiasUncertain,
			Note:  "参考估值 · 沿用本周期历史",
		}
	}

	// Tier 5a: prior_cycle (most recent closed cycle of the same family & pool with explicit estimate).
	if val := priorCycleEstimate(pool, false); val > 0 {
		return estimateResult{
			Value: val,
			Basis: EstimateBasisPriorCycle,
			Bias:  EstimateBiasUncertain,
			Note:  "历史参考 · 沿用上周期",
		}
	}

	// Preserve an explicitly pre-populated estimate (e.g. from unit test fixtures without Used/AtRead).
	if pool.Estimate > 0 {
		basis := pool.EstimateBasis
		if basis == "" {
			basis = EstimateBasisAligned
		}
		bias, note := pool.EstimateBias, pool.EstimateNote
		if bias == "" {
			bias, note = classifyEstimateBiasWithBaseline(pool, basis, pool.Estimate, baselineEst, hasPrejoin)
		}
		return estimateResult{
			Value: pool.Estimate,
			Basis: basis,
			Bias:  bias,
			Note:  note,
		}
	}

	return estimateResult{}
}

func applyEstimateToPool(pool *Pool, res estimateResult) {
	if pool == nil {
		return
	}
	if res.Value > 0 {
		pool.Estimate = res.Value
		pool.EstimateBasis = res.Basis
		pool.EstimateBias = res.Bias
		pool.EstimateNote = res.Note
		return
	}
	pool.Estimate = 0
	pool.EstimateBasis = ""
	pool.EstimateBias = ""
	pool.EstimateNote = ""
}

func estimateBasisRank(basis string) int {
	switch basis {
	case EstimateBasisAligned:
		return 5
	case EstimateBasisLiveAtRead:
		return 4
	case EstimateBasisLiveTotal:
		return 3
	case EstimateBasisCycleHistory:
		return 2
	case EstimateBasisPriorCycle:
		return 1
	default:
		return 0
	}
}

func capacityForPool(group string, pool *Pool, capacities map[string]map[string]float64) float64 {
	if capacities != nil {
		if c := capacities[group][pool.Name]; c > 0 {
			return c
		}
	}
	if pool != nil && pool.Audit != nil && pool.Audit.CapacityX != nil && *pool.Audit.CapacityX > 0 {
		return *pool.Audit.CapacityX
	}
	return 0
}

type planEstimateCandidate struct {
	group string
	pool  string
	capX  float64
	est   float64
	rank  int
	read  int64
}

// applyCrossFamilyPlanEstimates applies Tier 5b (plan_history) across families
// for pools still lacking an estimate after Tiers 1-5a, and falls back to
// legacy prior-cycle spend totals only when no cross-family estimate exists.
// It does not recompute member derived metrics; callers that already ran
// enrichMemberMetrics should call applyCrossFamilyPlanEstimatesWithMetrics(..., true).
func applyCrossFamilyPlanEstimates(reports []Report, capacities map[string]map[string]float64) {
	applyCrossFamilyPlanEstimatesWithMetrics(reports, capacities, false)
}

func applyCrossFamilyPlanEstimatesWithMetrics(reports []Report, capacities map[string]map[string]float64, recomputeMetrics bool) {
	var candidates []planEstimateCandidate
	for rIdx := range reports {
		rep := &reports[rIdx]
		for pIdx := range rep.Pools {
			p := &rep.Pools[pIdx]
			capX := capacityForPool(rep.Group, p, capacities)
			if p.Estimate > 0 && p.EstimateBasis != EstimateBasisPlanHistory {
				rank := estimateBasisRank(p.EstimateBasis)
				if rank == 0 {
					rank = 3
				}
				candEst := p.Estimate
				if p.SinglePoolEstimate > 0 {
					candEst = p.SinglePoolEstimate
				}
				candidates = append(candidates, planEstimateCandidate{
					group: rep.Group,
					pool:  p.Name,
					capX:  capX,
					est:   candEst,
					rank:  rank,
					read:  p.Read,
				})
			} else if prior, endTS, ok := selectReliableHistoryEstimate(p.History); ok {
				candidates = append(candidates, planEstimateCandidate{
					group: rep.Group,
					pool:  p.Name,
					capX:  capX,
					est:   prior,
					rank:  estimateBasisRank(EstimateBasisPriorCycle),
					read:  endTS,
				})
			}
		}
	}

	pickCandidate := func(targetGroup, poolName string, targetCap float64) (float64, bool) {
		var bestExact, bestScaled, bestUncapped *planEstimateCandidate
		better := func(cur, prev *planEstimateCandidate) bool {
			if prev == nil {
				return true
			}
			if cur.rank != prev.rank {
				return cur.rank > prev.rank
			}
			return cur.read > prev.read
		}
		for i := range candidates {
			c := &candidates[i]
			if c.group == targetGroup || c.pool != poolName || c.est <= 0 {
				continue
			}
			if targetCap > 0 && c.capX > 0 {
				if math.Abs(targetCap-c.capX) < 1e-6 {
					if better(c, bestExact) {
						bestExact = c
					}
				} else if better(c, bestScaled) {
					bestScaled = c
				}
			} else if targetCap == 0 && c.capX == 0 {
				if better(c, bestUncapped) {
					bestUncapped = c
				}
			}
		}
		if bestExact != nil {
			return roundMoney2(bestExact.est), true
		}
		if bestScaled != nil && bestScaled.capX > 0 && targetCap > 0 {
			if scaled := roundMoney2(bestScaled.est * (targetCap / bestScaled.capX)); scaled > 0 {
				return scaled, true
			}
		}
		if bestUncapped != nil {
			return roundMoney2(bestUncapped.est), true
		}
		return 0, false
	}

	for rIdx := range reports {
		rep := &reports[rIdx]
		for pIdx := range rep.Pools {
			p := &rep.Pools[pIdx]
			if p.Estimate > 0 {
				continue
			}
			targetCap := capacityForPool(rep.Group, p, capacities)
			if val, ok := pickCandidate(rep.Group, p.Name, targetCap); ok && val > 0 {
				applyEstimateToPool(p, estimateResult{
					Value: val,
					Basis: EstimateBasisPlanHistory,
					Bias:  EstimateBiasUncertain,
					Note:  "参考估值 · 沿用同档位历史",
				})
				if recomputeMetrics {
					recomputePoolMemberEstimateMetrics(p, targetCap)
				}
				continue
			}
			// Final legacy fallback: closed cycle spend when no Estimate was stored and no plan_history exists.
			if legacyVal := priorCycleEstimate(p, true); legacyVal > 0 {
				applyEstimateToPool(p, estimateResult{
					Value: legacyVal,
					Basis: EstimateBasisPriorCycle,
					Bias:  EstimateBiasUncertain,
					Note:  "历史参考 · 沿用上周期",
				})
				if recomputeMetrics {
					recomputePoolMemberEstimateMetrics(p, targetCap)
				}
			}
		}
	}
}

func (srv *Server) applyPlanHistoryEstimateForPool(group string, pool *Pool, now time.Time, recomputeMetrics bool) {
	if pool == nil || pool.Estimate > 0 {
		return
	}
	if srv == nil || len(srv.groups) <= 1 {
		if legacyVal := priorCycleEstimate(pool, true); legacyVal > 0 {
			applyEstimateToPool(pool, estimateResult{
				Value: legacyVal,
				Basis: EstimateBasisPriorCycle,
				Bias:  EstimateBiasUncertain,
				Note:  "历史参考 · 沿用上周期",
			})
			if recomputeMetrics {
				var caps map[string]map[string]float64
				if srv != nil {
					caps = srv.capacities
				}
				recomputePoolMemberEstimateMetrics(pool, capacityForPool(group, pool, caps))
			}
		}
		return
	}
	snaps, _ := readQuotaSnapshots(srv.dir)
	synthetic := make([]Report, 0, len(srv.groups))
	synthetic = append(synthetic, Report{
		Group: group,
		Pools: []Pool{*pool},
	})
	for _, otherName := range slices.Sorted(maps.Keys(srv.groups)) {
		if otherName == group {
			continue
		}
		otherGroup := srv.groups[otherName]
		otherRep, err := srv.report(otherGroup, now)
		if err != nil {
			continue
		}
		if len(snaps[otherName]) > 0 {
			otherBook := directory{Name: otherName, Families: []string{otherName}}
			for _, person := range otherGroup.Members {
				otherBook.Customers = append(otherBook.Customers, Customer{
					Email:    person.Name,
					Family:   otherName,
					ViewOnly: person.ViewOnly,
				})
			}
			fuseQuotaSnapshots(&otherRep, otherBook, snaps[otherName])
		}
		var matching []Pool
		for i := range otherRep.Pools {
			p := otherRep.Pools[i]
			if p.Name != pool.Name {
				continue
			}
			srv.populatePoolAlignment(otherName, &p)
			applyEstimateToPool(&p, srv.resolvePoolEstimateLocal(otherName, &p))
			matching = append(matching, p)
		}
		if len(matching) > 0 {
			synthetic = append(synthetic, Report{Group: otherName, Pools: matching})
		}
	}
	applyCrossFamilyPlanEstimatesWithMetrics(synthetic, srv.capacities, false)
	if synthetic[0].Pools[0].Estimate > 0 {
		*pool = synthetic[0].Pools[0]
		if recomputeMetrics {
			recomputePoolMemberEstimateMetrics(pool, capacityForPool(group, pool, srv.capacities))
		}
	}
}

func backfillTimelineWindowPct(points []MemberPoint, fullWindowUSD float64) {
	if fullWindowUSD <= 0 {
		return
	}
	for i := range points {
		wp := clampPercent(points[i].USD / fullWindowUSD * 100.0)
		points[i].WindowPct = &wp
	}
}

// recomputePoolMemberEstimateMetrics backfills estimate-dependent member and
// timeline derived metrics purely in memory after a fallback (plan_history or
// legacy prior_cycle) fills pool.Estimate from <= 0 to > 0.
func recomputePoolMemberEstimateMetrics(pool *Pool, capX float64) {
	if pool == nil || pool.Estimate <= 0 {
		return
	}
	singleEst := pool.Estimate
	fullWindowUSD := singleEst
	_, latestArchEst, earlyCount, _, _ := sameCycleEarlyResetStats(pool)
	if earlyCount > 0 {
		effSingle, _, _, _ := resolveEarlyResetSinglePoolEstimate(pool, singleEst, latestArchEst)
		if effSingle > 0 {
			fullWindowUSD = effSingle
		}
	}
	if fullWindowUSD <= 0 {
		applyEarlyResetCycleSummary(pool, singleEst)
		return
	}

	basis := "pool_share"
	if pool.EstimateBasis == EstimateBasisAligned {
		basis = "estimate"
	}

	var poolCapX float64
	if pool.Audit != nil && pool.Audit.CapacityX != nil && *pool.Audit.CapacityX > 0 {
		poolCapX = *pool.Audit.CapacityX
	}
	if poolCapX <= 0 && capX > 0 {
		poolCapX = capX
	}

	for index := range pool.Members {
		member := &pool.Members[index]
		var limitPct float64
		if member.QuotaLimitPct > 0 {
			limitPct = clampPercent(member.QuotaLimitPct)
			member.QuotaLimitPct = limitPct
		} else if member.QuotaLimitX > 0 && poolCapX > 0 {
			limitPct = clampPercent(member.QuotaLimitX / poolCapX * 100.0)
			member.QuotaLimitPct = limitPct
		}
		if member.Coverage == "exempt" {
			continue
		}
		memberUSD := member.Amount.USD()
		if member.At > 0 || memberUSD > 0 {
			pct := clampPercent(memberUSD / fullWindowUSD * 100.0)
			member.WindowPct = &pct
			member.WindowPctBasis = basis
		}
		if limitPct > 0 && member.WindowPct != nil {
			usedOfLimit := math.Round((*member.WindowPct/limitPct)*10000) / 100
			member.QuotaLimitUsedPct = &usedOfLimit
			member.OverQuotaLimit = *member.WindowPct > limitPct+1e-6
		}
		backfillTimelineWindowPct(member.Timeline, fullWindowUSD)
		backfillTimelineWindowPct(member.CycleTimeline, fullWindowUSD)
	}

	backfillTimelineWindowPct(pool.UsageTimeline, fullWindowUSD)
	backfillTimelineWindowPct(pool.CycleUsageTimeline, fullWindowUSD)

	// Overlay early-reset cycle total ONLY after all single-pool math finishes.
	applyEarlyResetCycleSummary(pool, singleEst)
}

func resolveFullWindowUSD(pool *Pool) (float64, string) {
	res := (*Server)(nil).resolvePoolEstimateLocal("", pool)
	if res.Value <= 0 {
		return 0, ""
	}
	if res.Basis == EstimateBasisAligned {
		return res.Value, "estimate"
	}
	return res.Value, "pool_share"
}

func (srv *Server) enrichMemberMetrics(group string, pool *Pool) {
	if pool == nil {
		return
	}
	srv.populatePoolAlignment(group, pool)
	estRes := srv.resolvePoolEstimateLocal(group, pool)
	applyEstimateToPool(pool, estRes)
	// Strictly compute all member shares, soft-limit ratios, and timelines
	// against the SINGLE-POOL estimate (never the combined cycleEstimate), using
	// the reserve-free cleanUsed anchor / smooth convergence rule after early reset.
	fullWindowUSD := estRes.Value
	_, latestArchEst, earlyCount, _, _ := sameCycleEarlyResetStats(pool)
	hasEarlyReset := earlyCount > 0 || pool.earlyResetFloorMS > 0
	if earlyCount > 0 {
		effSingle, _, _, _ := resolveEarlyResetSinglePoolEstimate(pool, estRes.Value, latestArchEst)
		if effSingle > 0 {
			fullWindowUSD = effSingle
		}
	}
	if len(pool.Members) == 0 {
		applyEarlyResetCycleSummary(pool, estRes.Value)
		return
	}
	basis := "pool_share"
	if estRes.Basis == EstimateBasisAligned {
		basis = "estimate"
	} else if fullWindowUSD <= 0 {
		basis = ""
	}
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
	mergedFullBuckets := map[int64]UsageBucket{}
	var mergedTailAt int64
	var mergedFullTailAt int64
	hasAnyBuckets := false
	hasAnyFullBuckets := false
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
		rawAmount := cloneAmount(member.Amount)
		inTok, outTok, cacheTok, totalTok, estimated := resolveAmountTokens(rawAmount, pool.Name)
		if len(member.Devices) > 0 {
			var devInSum, devOutSum, devCacheSum, devTotalSum int64
			anyDevEstimated := false
			usageDevices := 0
			for dIdx := range member.Devices {
				dev := &member.Devices[dIdx]
				if dev.presenceOnly {
					continue
				}
				usageDevices++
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
			if usageDevices > 1 && anyDevEstimated {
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
		if hasEarlyReset && len(member.fullBuckets) > 0 {
			hasAnyFullBuckets = true
			for _, b := range member.fullBuckets {
				cur := mergedFullBuckets[b.At]
				cur.At = b.At
				cur.Input += b.Input
				cur.Output += b.Output
				cur.Cache += b.Cache
				cur.InputTokens += b.InputTokens
				cur.OutputTokens += b.OutputTokens
				cur.CacheTokens += b.CacheTokens
				mergedFullBuckets[b.At] = cur
			}
			if member.At > mergedFullTailAt {
				mergedFullTailAt = member.At
			}
			fullAmt := cloneAmount(rawAmount)
			if member.PreReset != nil {
				fullAmt.add(*member.PreReset)
			}
			if ctl := bucketTimelineFullCycle(member.fullBuckets, pool, member.At, fullAmt, fullWindowUSD); len(ctl) > 0 {
				member.CycleTimeline = ctl
			}
		}
		isZeroPostReset := (hasEarlyReset || member.PreReset != nil) && memberUSD <= 1e-6 && len(member.buckets) == 0
		if !isZeroPostReset && (member.At > 0 || memberUSD > 0 || len(member.buckets) > 0) {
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
	if hasEarlyReset && hasAnyFullBuckets && len(mergedFullBuckets) > 0 {
		list := make([]UsageBucket, 0, len(mergedFullBuckets))
		var sumAmt Amount
		for _, b := range mergedFullBuckets {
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
		if pool.CycleTotal != nil && pool.CycleTotal.USD() > sumAmt.USD()+0.005 {
			targetAmt = *pool.CycleTotal
		}
		if mergedFullTailAt < pool.Read {
			mergedFullTailAt = pool.Read
		}
		pool.CycleUsageTimeline = bucketTimelineFullCycle(list, pool, mergedFullTailAt, targetAmt, fullWindowUSD)
	}
	// Overlay early-reset cycle total ONLY after all single-pool math finishes.
	applyEarlyResetCycleSummary(pool, estRes.Value)
}

func bucketTimelineFullCycle(rawBuckets []UsageBucket, pool *Pool, tailAt int64, rawAmount Amount, fullWindowUSD float64) []MemberPoint {
	if pool == nil || pool.Reset <= 0 {
		return nil
	}
	naturalStart := pool.CycleStart
	if naturalStart <= 0 {
		naturalStart = pool.Reset - weekMS
	}
	fullPool := *pool
	fullPool.Start = naturalStart
	fullPool.earlyResetFloorMS = 0
	return bucketTimeline(rawBuckets, &fullPool, tailAt, rawAmount, fullWindowUSD)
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
		if isBucketBeforeEarlyResetFloor(b.At, pool.earlyResetFloorMS) {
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

func subtractPreResetSampleAmount(amt Amount, preUSD, maxUSD float64) Amount {
	orig := amt.USD()
	adj := orig - preUSD
	if adj < 0 {
		adj = 0
	}
	if adj > maxUSD {
		adj = maxUSD
	}
	if adj <= 1e-6 {
		return Amount{}
	}
	if orig <= 1e-6 {
		return Amount{}
	}
	scale := adj / orig
	return Amount{
		Input:        amt.Input * scale,
		Output:       amt.Output * scale,
		Cache:        amt.Cache * scale,
		InputTokens:  int64(math.Round(float64(amt.InputTokens) * scale)),
		OutputTokens: int64(math.Round(float64(amt.OutputTokens) * scale)),
		CacheTokens:  int64(math.Round(float64(amt.CacheTokens) * scale)),
	}
}

func (srv *Server) memberTimeline(group string, pool *Pool, member Member, rawAmount Amount, fullWindowUSD float64) []MemberPoint {
	type rawSample struct {
		at     int64
		read   int64
		amount Amount
		used   *float64
	}
	isEarlyReset := pool.earlyResetFloorMS > 0 || member.PreReset != nil
	rawUSD := rawAmount.USD()
	if isEarlyReset && rawUSD <= 1e-6 {
		return nil
	}
	var preResetUSD float64
	if member.PreReset != nil {
		preResetUSD = member.PreReset.USD()
	}
	cycleStart := pool.Start
	if cycleStart == 0 && pool.Reset > 0 {
		cycleStart = pool.Reset - weekMS
	}
	var samples []rawSample
	usageSince := int64(0)
	if srv != nil && srv.groups != nil {
		usageSince = memberUsageSince(srv.groups[group], member.Name)
	}
	if srv != nil && srv.dir != "" && cycleStart > 0 && pool.Reset > cycleStart {
		if entries, err := srv.readFilteredQuotaSamples(quotaSampleFilter{
			Group:      group,
			Member:     member.Name,
			Pool:       pool.Name,
			CycleStart: cycleStart,
			Reset:      pool.Reset,
			MaxAt:      member.At,
			MaxUSD:     rawUSD + preResetUSD,
			HasMaxUSD:  true,
		}); err == nil && len(entries) > 0 {
			for _, entry := range entries {
				ts := entry.Read
				if ts <= 0 {
					ts = entry.At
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

	// Defense-in-depth for early-reset cycles: raw quota-*.jsonl samples recorded
	// before CycleFloorMS took effect still carry full-week cumulative USD
	// (preResetUSD + postUSD). Subtract preResetUSD from unclipped samples and
	// clamp every sample strictly within [0, rawUSD] before appending rawAmount.
	if isEarlyReset && len(dedup) > 0 {
		splitIdx := -1
		if preResetUSD > 0.01 {
			for i := 1; i < len(dedup); i++ {
				prevU := dedup[i-1].amount.USD()
				curU := dedup[i].amount.USD()
				if prevU >= preResetUSD-0.05 && curU < prevU-preResetUSD*0.5 {
					splitIdx = i
					break
				}
			}
		}
		if splitIdx > 0 {
			for i := 0; i < splitIdx; i++ {
				dedup[i].amount = subtractPreResetSampleAmount(dedup[i].amount, preResetUSD, rawUSD)
			}
			for i := splitIdx; i < len(dedup); i++ {
				if dedup[i].amount.USD() > rawUSD+1e-6 {
					dedup[i].amount = subtractPreResetSampleAmount(dedup[i].amount, 0, rawUSD)
				}
			}
		} else {
			allUnclipped := preResetUSD > 0.01 &&
				(dedup[len(dedup)-1].amount.USD() > rawUSD+0.01 ||
					(dedup[0].amount.USD() >= preResetUSD-0.01 && dedup[len(dedup)-1].amount.USD() >= preResetUSD+rawUSD-0.05))
			for i := range dedup {
				u := dedup[i].amount.USD()
				if allUnclipped || (preResetUSD > 0.01 && u > rawUSD+0.01) {
					dedup[i].amount = subtractPreResetSampleAmount(dedup[i].amount, preResetUSD, rawUSD)
				} else if u > rawUSD+1e-6 {
					dedup[i].amount = subtractPreResetSampleAmount(dedup[i].amount, 0, rawUSD)
				}
			}
		}
	}

	// Ensure latest member state is reflected at the end of the series.
	currentTS := member.At
	if currentTS <= 0 {
		currentTS = pool.Read
	}
	if currentTS > 0 && (usageSince == 0 || currentTS >= usageSince) && (cycleStart == 0 || currentTS >= cycleStart) && (pool.Reset == 0 || currentTS < pool.Reset) {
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
		if isEarlyReset && cumUSD > rawUSD {
			cumUSD = rawUSD
		}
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
