package main

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

const (
	personalFile       = "personal.dat"
	personalBucketSpan = int64(5 * time.Minute / time.Millisecond)
	maxPersonalBuckets = 16384
)

type personalBucket struct {
	At       int64   `json:"at"`
	Model    string  `json:"model"`
	Input    int64   `json:"input"`
	Output   int64   `json:"output"`
	Cache    int64   `json:"cache"`
	Requests int     `json:"requests"`
	USD      float64 `json:"usd"`
}

type personalWindow struct {
	Pool    string           `json:"pool"`
	Start   int64            `json:"start"`
	Reset   int64            `json:"reset"`
	Partial bool             `json:"partial"`
	Buckets []personalBucket `json:"buckets"`
}

type personalCache struct {
	Binding string
	At      int64
	Samples []personalSample
}

type personalSample struct {
	personalWindow
	Read int64
	Used float64
}

func (member membership) localBinding(login string) string {
	data, _ := json.Marshal(member)
	return digest(string(data) + "\x00" + login)
}

type personalKey struct {
	at    int64
	model string
}

type personalBins map[personalKey]personalBucket

func (bins personalBins) add(row call, model string, from int64, usd float64) {
	stamp := row.At.UnixMilli()
	key := personalKey{max(from, stamp-stamp%personalBucketSpan), model}
	bucket := bins[key]
	bucket.At, bucket.Model = key.at, key.model
	bucket.Input += row.Input
	bucket.Output += row.Output
	bucket.Cache += row.Read
	bucket.Requests++
	bucket.USD += usd
	bins[key] = bucket
}

func (bins personalBins) sample(line window) personalSample {
	buckets := slices.SortedFunc(maps.Values(bins), func(left, right personalBucket) int {
		if left.At != right.At {
			return cmp.Compare(left.At, right.At)
		}
		return cmp.Compare(left.Model, right.Model)
	})
	return personalSample{
		Read: line.Read, Used: line.Used,
		personalWindow: personalWindow{
			Pool: line.Pool, Start: line.Reset - week, Reset: line.Reset,
			Partial: line.Incomplete || line.Unpriced > 0 || len(buckets) == 0, Buckets: buckets,
		},
	}
}

func (sample personalSample) matchPool(report *familyReport, now, fresh int64) bool {
	index := -1
	for position, pool := range report.Pools {
		if pool.Name == sample.Pool {
			if index >= 0 || pool.Reset != sample.Reset {
				return false
			}
			index = position
		}
	}
	if len(sample.Buckets) == 0 && max(now, report.Now)-sample.Read <= fresh {
		pool := memberPool{Name: sample.Pool, Read: sample.Read, Reset: sample.Reset, Used: &sample.Used}
		if index < 0 && len(report.Pools) < 32 {
			report.Pools = append(report.Pools, pool)
		} else if index >= 0 && report.Pools[index].Read < sample.Read && report.Pools[index].Used != nil {
			report.Pools[index] = pool
		}
	}
	return index >= 0
}

func (dirs paths) personal(member membership, login string, report *familyReport, now int64, interval int) []personalWindow {
	visible := []personalWindow{}
	if !report.UploadAllowed || member.Scope.Gateway || !member.Scope.CLI && !member.Scope.Desktop || !member.Permit.matches(login, now) {
		return visible
	}
	var self *memberRow
	for index := range report.Members {
		if row := &report.Members[index]; row.You {
			if self != nil || row.ViewOnly {
				return visible
			}
			self = row
		}
	}
	if self == nil {
		return visible
	}
	var saved personalCache
	if dirs.load(personalFile, &saved) != nil || saved.Binding != member.localBinding(login) ||
		saved.At < member.Permit.From || saved.At > now {
		return visible
	}
	fresh := max((45 * time.Minute).Milliseconds(), int64(2*interval)*1000)
	for _, sample := range saved.Samples {
		series := sample.personalWindow
		if series.Reset <= max(now, report.Now) || series.Start != series.Reset-week ||
			series.Start > min(sample.Read, report.Now) || sample.Read < member.Permit.From || sample.Read > saved.At ||
			!sample.matchPool(report, now, fresh) || len(series.Buckets) == 0 {
			continue
		}
		var matched *memberUse
		for index := range self.Usage {
			if usage := &self.Usage[index]; usage.Pool == series.Pool {
				if matched != nil {
					matched = nil
					break
				}
				matched = usage
			}
		}
		if matched != nil && matched.At == saved.At {
			series.Partial = series.Partial || matched.Retained || matched.Incomplete || max(now, report.Now)-saved.At > fresh
			visible = append(visible, series)
		}
	}
	return visible
}
