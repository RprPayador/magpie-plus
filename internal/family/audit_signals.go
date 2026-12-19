package family

import (
	"cmp"
	"slices"
)

type quotaComparison struct {
	model, member string
	end           int64
	direction     int
}

type quotaCohort struct {
	pool, model string
	capacity    float64
}

type quotaPeer struct {
	index int
	quotaComparison
}

func quotaSignals(inputs []QuotaInput, results []QuotaAudit, evidence [][]quotaComparison) {
	cohorts := map[quotaCohort][]quotaPeer{}
	for index, rows := range evidence {
		input := inputs[index]
		for _, row := range rows {
			if row.model != "" {
				key := quotaCohort{input.Pool, row.model, input.CapacityX}
				cohorts[key] = append(cohorts[key], quotaPeer{index, row})
			}
		}
	}
	for _, peers := range cohorts {
		slices.SortFunc(peers, func(left, right quotaPeer) int { return cmp.Compare(left.end, right.end) })
	}
	for index, rows := range evidence {
		input := inputs[index]
		seen := map[QuotaSignal]bool{}
		for _, row := range rows {
			if row.direction == 0 {
				continue
			}
			peers := cohorts[quotaCohort{input.Pool, row.model, input.CapacityX}]
			signal := row.classify(index, inputs, peers)
			if !seen[signal] {
				results[index].Signals = append(results[index].Signals, signal)
				seen[signal] = true
			}
		}
	}
}

func (row quotaComparison) classify(index int, inputs []QuotaInput, peers []quotaPeer) QuotaSignal {
	input := inputs[index]
	margin := 3 * quotaPeriod(input)
	start, _ := slices.BinarySearchFunc(peers, row.end-margin, func(peer quotaPeer, at int64) int {
		return cmp.Compare(peer.end, at)
	})
	var control, repeated bool
	for _, peer := range peers[start:] {
		if peer.end > row.end+margin {
			break
		}
		if peer.index == index && peer.member == row.member {
			repeated = repeated || peer.end != row.end && peer.direction == row.direction
			continue
		}
		if peer.index != index && (input.Group == "" || inputs[peer.index].Group == "" || inputs[peer.index].Group == input.Group) {
			continue
		}
		if peer.direction == row.direction {
			return QuotaSignal{
				Kind: "policy", Model: row.model,
				Detail: "相近时段有多方出现同模型同向偏差，建议核对计费规则或读数延迟。",
			}
		}
		control = control || peer.direction == 0
	}
	if repeated && control {
		return QuotaSignal{
			Kind: "member", Model: row.model, Member: row.member,
			Detail: "该成员单独有记录的多个区间偏离同模型同期参考值，需核对上报覆盖与延迟。",
		}
	}
	if row.direction < 0 {
		return QuotaSignal{Kind: "timing", Model: row.model, Detail: "记录金额折算值超过同期额度变化，需核对读数延迟与计价。"}
	}
	return QuotaSignal{Kind: "gap", Model: row.model, Detail: "区间内的额度消耗超出已记录金额的折算值，差额来源待核对。"}
}
