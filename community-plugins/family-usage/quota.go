//go:build windows

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var agyProviders = []string{"antigravity", "agy-cli", "agy-cli-plugin"}

type reading struct {
	Pool        string
	Read, Reset int64
	Used        float64
	Models      []string
	Recovered   bool
	Past        []int64
}

func (record reading) current(grant permit, now int64) bool {
	return record.Pool != "" && record.Read >= grant.From && record.Read <= now && record.Reset > now &&
		record.Reset-week <= record.Read && record.Used >= 0 && record.Used <= 100
}

type quotaLine struct {
	Name, Pool, Family, Display string
	Used                        *float64
	Text, Unlimited             bool
	Balance                     *float64
	ResetsAt                    time.Time
	ResetSecs                   int64
}

type span struct {
	Span   time.Duration
	Model  string
	Models []string
}

type cachedCard struct {
	At    time.Time
	Quota struct {
		Provider, User, From, Kind, Error, ProxyFrom string
		ProxyEnabled                                 *bool
		GatewayKey                                   any
		Via                                          []string
		Windows                                      []quotaLine
	}
	Spans []span
}

func (card cachedCard) mapping(index int) []string {
	target := card.Quota.Windows[index].Pool
	var assigned, fallback []string
	words := strings.Fields(normalize(target))
	for pos, line := range card.Quota.Windows {
		if pos >= len(card.Spans) || line.Family == "" || card.Spans[pos].Model == "" {
			continue
		}
		family, _, _ := strings.Cut(normalize(line.Family), "-")
		if line.Pool == target {
			assigned = append(assigned, familyID(card.Spans[pos].Model))
		} else if line.Pool == "" && !strings.ContainsAny(target, "0123456789") && slices.Contains(words, family) {
			fallback = append(fallback, familyID(card.Spans[pos].Model))
		}
	}
	if len(assigned) > 0 {
		return assigned
	}
	if index < len(card.Spans) {
		for _, name := range card.Spans[index].Models {
			if name != "" {
				assigned = append(assigned, familyID(name))
			}
		}
	}
	if len(assigned) > 0 {
		return assigned
	}
	return fallback
}

type point struct {
	At, ResetsAt time.Time
	Left         *float64
}

func (record *reading) history(points []point, from int64) {
	left := 100.0
	for _, sample := range points {
		at, reset := sample.At.UnixMilli(), sample.ResetsAt.UnixMilli()
		if at < from || at > record.Read || at < reset-week || at >= reset {
			continue
		}
		if reset == record.Reset && sample.Left != nil {
			if *sample.Left > left+1e-6 {
				record.Recovered = true
			}
			left = *sample.Left
		}
	}
	record.Recovered = record.Recovered || 100-record.Used > left+.005
	end := record.Reset - week
	for index := len(points) - 1; index >= 0 && len(record.Past) < 4; index-- {
		sample := points[index]
		reset := sample.ResetsAt.UnixMilli()
		at := sample.At.UnixMilli()
		if reset-week >= from && reset >= end && at < end && at >= reset-week {
			end = reset - week
			record.Past = append(record.Past, end)
		}
	}
}

func (dirs paths) readings(login string, grant permit, now int64, manual []reading) []reading {
	var cards map[string]json.RawMessage
	var history map[string]map[string][]point
	if !readJSON(filepath.Join(dirs.config, "quotas.json"), 32<<20, &cards) {
		cards = nil
	}
	if !readJSON(filepath.Join(dirs.config, "quota-history.json"), 64<<20, &history) {
		history = nil
	}
	all := slices.Clone(manual)
	for _, provider := range agyProviders {
		var card cachedCard
		if json.Unmarshal(cards[provider+"/"+login], &card) != nil {
			continue
		}
		quota := card.Quota
		if quota.Provider != provider || normalize(quota.User) != login || quota.Kind == "balance" || quota.Error != "" ||
			quota.From != "" || len(quota.Via) > 0 || quota.ProxyFrom != "" || quota.ProxyEnabled != nil || quota.GatewayKey != nil {
			continue
		}
		for index, line := range quota.Windows {
			if line.Family != "" || line.Pool == "" || line.Used == nil || line.Text || line.Unlimited || line.Balance != nil || line.Display != "" && *line.Used == 0 {
				continue
			}
			var duration time.Duration
			if index < len(card.Spans) {
				duration = card.Spans[index].Span
			}
			if duration != 7*24*time.Hour && (duration != 0 || !slices.Contains([]string{"7 days", "7d", "weekly", "1 week"}, normalize(line.Name))) {
				continue
			}
			reset := line.ResetsAt
			if reset.IsZero() && line.ResetSecs > 0 && line.ResetSecs <= week/1000 {
				reset = card.At.Add(time.Duration(line.ResetSecs) * time.Second)
			}
			record := reading{Pool: line.Pool, Read: card.At.UnixMilli(), Reset: reset.UnixMilli(), Used: *line.Used, Models: card.mapping(index)}
			if !record.current(grant, now) {
				continue
			}
			record.history(history[provider+"|"+login][line.Pool+" · "+line.Name], grant.From)
			all = append(all, record)
		}
	}
	var latest int64
	for _, item := range all {
		if item.current(grant, now) {
			latest = max(latest, item.Read)
		}
	}
	pools := map[string]reading{}
	for _, item := range all {
		if !item.current(grant, now) || item.Read != latest {
			continue
		}
		if before, exists := pools[item.Pool]; exists {
			if before.Reset != item.Reset || before.Used != item.Used {
				return nil
			}
			item.Models = append(slices.Clone(item.Models), before.Models...)
		}
		if len(item.Models) == 0 {
			for _, prior := range all {
				if prior.Pool == item.Pool && prior.Reset == item.Reset && len(prior.Models) > 0 && prior.current(grant, now) {
					item.Models = prior.Models
					break
				}
			}
		}
		pools[item.Pool] = item
	}
	if len(pools) > 32 {
		return nil
	}
	var result []reading
	for _, key := range slices.Sorted(maps.Keys(pools)) {
		result = append(result, pools[key])
	}
	return result
}

type fraction struct {
	Left  *float64 `json:"remainingFraction"`
	Alt   *float64 `json:"remaining_fraction"`
	Case  string
	Value *float64
}

type bucket struct {
	fraction
	Remaining            fraction
	Window, ID, BucketID string
	LegacyID             string          `json:"bucket_id"`
	Reset                json.RawMessage `json:"resetTime"`
	LegacyReset          json.RawMessage `json:"reset_time"`
	Disabled             bool
}

func (item bucket) left() (float64, bool) {
	for _, value := range []*float64{item.Left, item.Alt, item.Remaining.Left, item.Remaining.Alt} {
		if value != nil {
			return *value, *value >= 0 && *value <= 1
		}
	}
	if item.Remaining.Case == "remainingFraction" && item.Remaining.Value != nil {
		value := *item.Remaining.Value
		return value, value >= 0 && value <= 1
	}
	return 0, false
}

func (item bucket) deadline() int64 {
	raw := item.Reset
	if len(raw) == 0 {
		raw = item.LegacyReset
	}
	text := strings.Trim(string(raw), `"`)
	if stamp, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return stamp.UnixMilli()
	}
	num, err := strconv.ParseInt(text, 10, 64)
	if err != nil || num <= 0 {
		return 0
	}
	if num < 1e11 {
		num *= 1000
	}
	return num
}

var modelName = lazyPattern(`(?i)\b(?:(?:gemini|claude|gpt)[ -]+(?:[a-z]+[ -]+)?\d+(?:\.\d+)?(?:[ -]+(?:neon|argon|carbon|helium|hydrogen|flash(?:[ -]+lite)?|pro|opus|sonnet|haiku|oss))?|gemini[ -]+(?:neon|argon|carbon|helium|hydrogen))\b`)

func parseUsage(raw []byte, login string, grant permit, now int64) []reading {
	var report struct {
		Status, Email string
		Command       struct {
			Name string
			Data struct {
				Email  string
				Groups []struct {
					DisplayName, Name, Description string
					LegacyName                     string `json:"display_name"`
					Buckets                        []bucket
				}
			}
		}
	}
	if json.Unmarshal(raw, &report) != nil || report.Status != "SUCCESS" || report.Command.Name != "usage" {
		return nil
	}
	for _, email := range []string{report.Email, report.Command.Data.Email} {
		if email != "" && normalize(email) != login {
			return nil
		}
	}
	var result []reading
	for _, group := range report.Command.Data.Groups {
		name := group.DisplayName
		if name == "" {
			name = group.LegacyName
		}
		if name == "" {
			name = group.Name
		}
		pool := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(name), " models"), " Models"), " and ", " & ")
		models := modelName().FindAllString(group.Description, -1)
		if len(models) == 0 {
			models = modelName().FindAllString(pool, -1)
		}
		for index, model := range models {
			models[index] = familyID(strings.ReplaceAll(normalize(model), " ", "-"))
		}
		descLower := normalize(group.Description)
		for label, target := range map[string]string{
			"orchestrator (neon)":   "gemini-4-neon",
			"orchestrator (carbon)": "gemini-4-carbon",
			"orchestrator (argon)":  "gemini-4-argon",
			"orchestrator (helium)": "gemini-4-helium",
		} {
			if strings.Contains(descLower, label) {
				if !slices.Contains(models, target) {
					models = append(models, target)
				}
				if !slices.Contains(models, "gemini-4-hydrogen") {
					models = append(models, "gemini-4-hydrogen")
				}
			}
		}
		for _, item := range group.Buckets {
			id := normalize(item.BucketID + item.LegacyID + item.ID)
			if id == "" || item.Disabled {
				continue
			}
			switch normalize(item.Window) {
			case "weekly", "week", "7d", "seven_days", "seven days":
			case "":
				if !strings.HasSuffix(id, "weekly") && !strings.HasSuffix(id, "7d") {
					continue
				}
			default:
				continue
			}
			left, ok := item.left()
			record := reading{Pool: pool, Read: now, Reset: item.deadline(), Models: models, Used: math.Round((1-left)*1e8) / 1e6}
			if ok && record.current(grant, now) {
				result = append(result, record)
			}
		}
	}
	return result
}

func poolID(pool string) string {
	switch pool {
	case "Gemini", "Claude & GPT", "Claude", "GPT":
		return pool
	}
	return digest(normalize(pool))[:16]
}

func (dirs paths) collect(ctx context.Context, member membership, login string, manual []reading, ledger evidence, now time.Time) (snapshot, error) {
	report := snapshot{Basis: "agy-bound-week-usd-v3", At: now.UnixMilli()}
	if !member.Permit.matches(login, report.At) {
		return report, identityMissing
	}
	pools := dirs.readings(login, member.Permit, report.At, manual)
	if len(pools) == 0 {
		return report, noQuota
	}
	since := time.UnixMilli(member.Permit.usageFrom())
	native := dirs.native(ctx, member.Scope, login, since, now, ledger)
	var routed []transaction
	if member.Scope.Gateway {
		routed = gateway(ctx, dirs.config, login, since, now, native)
	}
	calls := mergeCalls(native, routed)
	prices := loadPrices(dirs.cache)
	var verified bool
	for _, pool := range pools {
		line := window{Pool: poolID(pool.Pool), Read: pool.Read, Reset: pool.Reset, Used: pool.Used, Codes: []string{member.Permit.Code}, Recovered: pool.Recovered}
		byBucket := map[int64]usageBucket{}
		start := pool.Reset - week
		line.Incomplete = start < since.UnixMilli()
		end := start
		for _, prior := range pool.Past {
			if prior < since.UnixMilli() {
				break
			}
			line.Previous = append(line.Previous, closed{prior, end, amount{}})
			end = prior
		}
		for _, row := range calls {
			model := familyID(row.Model)
			if !slices.Contains(pool.Models, model) || slices.ContainsFunc(pools, func(other reading) bool { return other.Pool != pool.Pool && slices.Contains(other.Models, model) }) {
				continue
			}
			at := row.At.UnixMilli()
			if at < since.UnixMilli() || at > report.At || at >= pool.Reset {
				continue
			}
			if at >= start {
				before := line.total()
				if part, ok := line.addPart(row, prices); ok {
					sec := row.At.Unix()
					if sec > 0 {
						bAt := sec - (sec % bucketSeconds)
						b := byBucket[bAt]
						b.At = bAt
						b.Input += part.Input
						b.Output += part.Output
						b.Cache += part.Cache
						b.InputTokens += part.InputTokens
						b.OutputTokens += part.OutputTokens
						b.CacheTokens += part.CacheTokens
						byBucket[bAt] = b
					}
				}
				line.Last = max(line.Last, at)
				if at <= line.Read {
					line.AtRead += line.total() - before
				}
				verified = true
			} else {
				for index, prior := range line.Previous {
					if prior.Start <= at && at < prior.End {
						line.Previous[index].add(row, prices)
						verified = true
					}
				}
			}
		}
		if len(byBucket) > 0 && len(byBucket) <= maxBuckets {
			buckets := make([]usageBucket, 0, len(byBucket))
			for _, b := range byBucket {
				if b.total() > 0 || b.totalTokens() > 0 {
					buckets = append(buckets, b)
				}
			}
			slices.SortFunc(buckets, func(left, right usageBucket) int {
				return cmp.Compare(left.At, right.At)
			})
			line.Buckets = buckets
		}
		if line.Last != 0 || slices.ContainsFunc(line.Previous, func(prior closed) bool { return prior.total() > 0 || prior.Unpriced > 0 }) {
			report.Windows = append(report.Windows, line)
		}
	}
	if !verified || ctx.Err() != nil {
		return report, noEvidence
	}
	return report, nil
}
