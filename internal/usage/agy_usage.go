package usage

import (
	"net"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/sessions"
)

type AgyCost struct {
	Time                                   time.Time
	Model                                  string
	Input, Output, Cache                   float64
	InputTokens, OutputTokens, CacheTokens int64
	Unpriced                               bool
	Pool                                   string
	Uncertain                              bool
	Overlap                                bool
}

func agyCost(call Record, price *catalog.Price) AgyCost {
	cost := AgyCost{
		Time:         call.Time,
		InputTokens:  max(int64(0), int64(call.Input)),
		OutputTokens: max(int64(0), int64(call.Output)),
		CacheTokens:  max(int64(0), int64(call.CacheRead)+int64(call.CacheWrite)),
		Unpriced:     true,
	}
	if price == nil {
		return cost
	}
	rate := price.In(call.Time)
	input, read := pricedInput(rate, call.cacheNotCounted(), call.Input, call.CacheRead, call.CacheWrite)
	flat := rate.At(input + read + call.CacheWrite)
	if input > 0 && flat.Input <= 0 || call.Output > 0 && flat.Output <= 0 || read > 0 && flat.CacheRead <= 0 ||
		call.CacheWrite > call.CacheWrite1h && flat.CacheWrite <= 0 || call.CacheWrite1h > 0 && flat.OneHour() <= 0 {
		return cost
	}
	cost.Unpriced = false
	cost.Input = flat.Cost(input, 0, 0, 0)
	cost.Output = flat.Cost(0, call.Output, 0, 0)
	cost.Cache = flat.CostSplit(0, 0, read, call.CacheWrite, call.CacheWrite1h)
	cost.InputTokens = max(int64(0), int64(input))
	cost.OutputTokens = max(int64(0), int64(call.Output))
	cost.CacheTokens = max(int64(0), int64(read)+int64(call.CacheWrite))
	return cost
}

func agyCards(cards []provider.SubscriptionQuota, now time.Time) []provider.SubscriptionQuota {
	var local []provider.SubscriptionQuota
	byUser := map[string]int{}
	for _, card := range cards {
		if !agyWindowProvider(card.Provider) || card.From != "" || card.User == "" || card.Kind == "balance" || card.GatewayKey != nil {
			continue
		}
		if card.AsOf != nil {
			card.ReadAt = card.AsOf
		}
		if card.ReadAt != nil && (card.ReadAt.After(now) || card.ReadAt.IsZero()) {
			card.ReadAt = nil
		}
		user := strings.ToLower(card.User)
		if index, found := byUser[user]; found {
			previous := local[index]
			if card.Error == "" && (previous.Error != "" || previous.ReadAt == nil || card.ReadAt != nil && card.ReadAt.After(*previous.ReadAt)) {
				local[index] = card
			} else if card.Error == "" && card.ReadAt != nil && previous.ReadAt.Equal(*card.ReadAt) {
				local[index].Windows = append(slices.Clone(previous.Windows), card.Windows...)
			}
			continue
		}
		byUser[user] = len(local)
		local = append(local, card)
	}
	return local
}

func visitOwnAgy(start, now time.Time, login string, visit func(Record, bool)) {
	native := sessions.VerifiedAgyCalls(start, now, login)
	rows := gatewayRecords(start)
	overlap := map[string]bool{}
	requests, responses := map[string]int{}, map[string]int{}
	routes := map[int64]int{}
	rejected := make([]bool, len(rows))
	for index, call := range rows {
		rejected[index] = true
		if call.ResponseID != "" && !call.Time.After(now) && !call.IsRejected() && !call.IsReported() {
			overlap[call.ResponseID] = true
		}
		if call.Time.Before(start) || call.Time.After(now) || !agyWindowProvider(call.Provider) ||
			call.Via != "" || call.ViaComputer != "" || call.ForwardID != "" || call.Device != "" || call.Computer != "" || call.ClientFwd != "" ||
			!net.ParseIP(call.ClientIP).IsLoopback() || call.Source != "" || call.IsProbe() || call.IsRejected() ||
			call.HandedOn || call.Status < 200 || call.Status >= 300 || call.Error != "" || call.ProviderKeyID != "" {
			continue
		}
		_, host, found := strings.Cut(call.Host, " as ")
		valid := login != "" && strings.EqualFold(login, call.ProviderAccount) && (!found || strings.EqualFold(host, login))
		if !agyIdentified(call) {
			rejected[index] = !valid || len(native) == 0
			continue
		}
		first := index
		for _, match := range []int{requests[call.RequestID], responses[call.ResponseID], routes[call.RouteID]} {
			if match == 0 || match-1 == first {
				continue
			}
			previous := rows[match-1]
			if first != index || !valid || previous.Model != call.Model || previous.Served != call.Served ||
				previous.Input != call.Input || previous.Output != call.Output || previous.CacheUnknown != call.CacheUnknown ||
				previous.CacheRead != call.CacheRead || previous.CacheWrite != call.CacheWrite || previous.CacheWrite1h != call.CacheWrite1h ||
				previous.Provider != call.Provider || !previous.Time.Equal(call.Time) {
				rejected[first], rejected[match-1] = true, true
			}
			first = match - 1
		}
		if call.RequestID != "" {
			requests[call.RequestID] = first + 1
		}
		if call.ResponseID != "" {
			responses[call.ResponseID] = first + 1
		}
		if call.RouteID != 0 {
			routes[call.RouteID] = first + 1
		}
		rejected[index] = first != index || !valid
	}
	var routed []Record
	for index, skip := range rejected {
		if !skip {
			row := rows[index]
			if len(native) > 0 && row.ResponseID == "" {
				routed = append(routed, row)
			} else {
				visit(row, false)
			}
		}
	}
	native = slices.DeleteFunc(native, func(call sessions.Call) bool {
		return overlap[call.ResponseID] || viaGateway(call)
	})
	visitAgyCandidates(routed, native, visit)
}

func OwnAgyUsage(start, now time.Time, cards []provider.SubscriptionQuota, login string) ([]AgyCost, []provider.SubscriptionQuota) {
	var allowed []provider.SubscriptionQuota
	for _, card := range cards {
		if login != "" && strings.EqualFold(card.User, login) {
			allowed = append(allowed, card)
		}
	}
	local := agyCards(allowed, now)
	if len(local) != 1 {
		return nil, nil
	}
	card := local[0]
	priceOf := apiPricer()
	var costs []AgyCost
	dry := dryRuns(local, provider.QuotaHistories(start, card.Provider, login), now)
	pools := map[string]string{}
	own := provider.OwnModelIDs(card.Provider)
	visitOwnAgy(start, now, login, func(call Record, overlap bool) {
		if call.Input+call.Output+call.CacheRead+call.CacheWrite <= 0 {
			return
		}
		if served := strings.TrimSpace(call.Served); served != "" {
			call.Model = served
		}
		rawModel := strings.TrimSpace(call.Model)
		normModel := NormalizeAgyModel(rawModel)
		price := priceOf(call)
		if price == nil && normModel != "" && normModel != rawModel {
			alt := call
			alt.Model = normModel
			alt.Served = ""
			price = priceOf(alt)
		}
		if price != nil && call.Provider == UnknownProvider {
			native := provider.AgyPriced(call.Model, *price)
			price = &native
		}
		cost := agyCost(call, price)
		if cost.Unpriced {
			if fb, ok := AgyFallbackPrice(rawModel); ok {
				if altCost := agyCost(call, &fb); !altCost.Unpriced {
					cost = altCost
				}
			}
		}
		if normModel != "" {
			cost.Model = normModel
		} else {
			cost.Model = rawModel
		}
		cost.Overlap = overlap
		cost.Uncertain = overlap
		matchModel := rawModel
		if _, found := pools[matchModel]; !found {
			findPool := func(m string) string {
				if m == "" {
					return ""
				}
				name := ""
				for _, window := range card.Windows {
					if !window.PoolWindow() || provider.WindowSpan(window) != 7*24*time.Hour || !window.CountsCall(card.Windows, m, own) {
						continue
					}
					if name != "" && name != window.Pool {
						return ""
					}
					name = window.Pool
				}
				return name
			}
			name := findPool(rawModel)
			if name == "" && normModel != "" && normModel != rawModel {
				name = findPool(normModel)
			}
			pools[matchModel] = name
		}
		cost.Pool = pools[matchModel]
		for _, run := range dry[card.Provider+"\x00"+strings.ToLower(login)] {
			if run.holds(call.Time) && (run.draws(card.Windows, rawModel, own) || (normModel != "" && run.draws(card.Windows, normModel, own))) {
				cost.Uncertain = true
			}
		}
		costs = append(costs, cost)
	})
	return costs, local
}
