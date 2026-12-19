package routes

import (
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// RegisterStacks enables the rule stacks served by the Rotation feature.
func RegisterStacks() func() {
	reg.Lock()
	reg.stacks++
	reg.Unlock()
	return sync.OnceFunc(func() {
		reg.Lock()
		reg.stacks--
		reg.Unlock()
	})
}

// UsesRotation reports whether a saved routing needs the Rotation feature.
func UsesRotation(routing string) bool {
	_, builtin := Builtin[provider.RoutingRule(routing)]
	_, stack := provider.RoutingRules(routing)
	return builtin || stack
}

func BuiltinStack(routing string) (Strategy, bool) {
	rules, valid := provider.RoutingRules(routing)
	if !valid {
		return Strategy{}, false
	}
	reg.RLock()
	enabled := reg.stacks > 0
	reg.RUnlock()
	if !enabled {
		return Strategy{}, false
	}
	return stackStrategy(rules), true
}

func stackStrategy(rules []string) Strategy {
	var s Strategy
	for _, rule := range rules {
		switch rule {
		case provider.StackFreePlan:
			s.ByPlan = true
		case provider.StackExpiry:
			s.ByExpiry = true
		case provider.StackCreditCheap:
			s.ByCreditValue, s.ByPrice, s.ByFree = true, true, true
		default:
			r := stackTerminal(rule)
			s.ByFree = s.ByFree || r.ByFree
			s.ByPlan = s.ByPlan || r.ByPlan
			s.ByPrice = s.ByPrice || r.ByPrice
			s.BySpeed = s.BySpeed || r.BySpeed
			s.ByWindow = s.ByWindow || r.ByWindow
			s.ByUse = s.ByUse || r.ByUse
		}
	}
	// A key's protocol fit must not reorder priorities the user set.
	s.Exact = true
	s.stack = func(pool string, seats []Seat, now time.Time) ([]int, string) {
		return runStack(pool, seats, rules, now)
	}
	s.Order = func(pool string, seats []Seat) []int {
		order, _ := s.stack(pool, seats, time.Now())
		return order
	}
	return s
}

func stackTerminal(rule string) Strategy {
	if rule == provider.StackSmart {
		return Smart
	}
	return Builtin[provider.RoutingRule(rule)]
}

// runStack refines each tied group independently. An out-of-tier seat
// cannot move the anchor of a tolerance band in a higher-priority group.
func runStack(pool string, seats []Seat, rules []string, now time.Time) ([]int, string) {
	var ready, resting, spent []int
	for i, s := range seats {
		switch {
		case s.Spent || seatTier(s) == 2:
			spent = append(spent, i)
		case s.Resting:
			resting = append(resting, i)
		default:
			ready = append(ready, i)
		}
	}
	sort.SliceStable(spent, func(i, j int) bool { return spentBefore(seats[spent[i]], seats[spent[j]]) })
	groups, decision := [][]int{ready}, ""
	for _, rule := range rules {
		if rank, ok := stackRank(rule, now); ok {
			var next [][]int
			for _, g := range groups {
				next = append(next, rankGroups(seats, g, rank)...)
			}
			if len(groups[0]) > 1 && len(next[0]) == 1 {
				decision = rule
			}
			groups = next
		} else if top := groups[0]; len(top) > 1 {
			sub := make([]Seat, len(top))
			for i, index := range top {
				sub[i] = seats[index]
			}
			ordered := make([]int, len(top))
			for i, index := range Apply(stackTerminal(rule), pool, sub) {
				ordered[i] = top[index]
			}
			groups[0], decision = ordered, rule
		}
	}
	out := make([]int, 0, len(seats))
	for _, g := range groups {
		out = append(out, g...)
	}
	return append(append(out, resting...), spent...), decision
}

type rankRule struct {
	value func(Seat) float64 // NaN is unknown, after every known band
	ratio float64            // 1 groups exact matches
}

func rankGroups(seats []Seat, g []int, rule rankRule) [][]int {
	if len(g) < 2 {
		return [][]int{g}
	}
	values := make([]float64, len(g))
	if rule.value == nil { // speed uses the median observed throughput in this group
		var speeds []float64
		for _, i := range g {
			if s := seats[i]; s.TTFT > 0 && s.TPS > 0 {
				speeds = append(speeds, s.TPS)
			}
		}
		slices.Sort(speeds)
		mid := 0.0
		if len(speeds) != 0 {
			mid = speeds[len(speeds)/2]
		}
		for i, index := range g {
			s := seats[index]
			values[i] = knownValue(Estimate(s.TTFT, s.TPS, mid), s.TTFT > 0)
		}
	} else {
		for i, index := range g {
			values[i] = rule.value(seats[index])
		}
	}
	indices := identity(len(g))
	for i, v := range values {
		if math.IsNaN(v) {
			values[i] = math.Inf(1)
		}
	}
	sort.SliceStable(indices, func(i, j int) bool { return values[indices[i]] < values[indices[j]] })
	bands := make([]int, len(g))
	anchor, band := values[indices[0]], 0
	for _, i := range indices[1:] {
		if values[i] > anchor*rule.ratio {
			anchor, band = values[i], band+1
		}
		bands[i] = band
	}
	groups := make([][]int, band+1)
	for i, index := range g {
		groups[bands[i]] = append(groups[bands[i]], index)
	}
	return groups
}

func knownValue(v float64, known bool) float64 {
	if !known {
		return math.NaN()
	}
	return v
}

func stackRank(rule string, now time.Time) (rankRule, bool) {
	switch rule {
	case provider.FreeFirst:
		return rankRule{func(s Seat) float64 { return knownValue(0, s.Free) }, 1}, true
	case provider.StackFreePlan:
		return rankRule{func(s Seat) float64 { return knownValue(0, s.FreePlan) }, 1}, true
	case provider.StackExpiry:
		return rankRule{func(s Seat) float64 { return float64(ExpiryTier(s, now)) }, 1}, true
	case provider.StackCreditCheap:
		return rankRule{func(s Seat) float64 { return knownValue(s.EffectiveCost, s.EffectivePriced) }, 1.05}, true
	case provider.Cheapest:
		return rankRule{func(s Seat) float64 { return knownValue(s.Cost, s.Priced) }, 1.000001}, true
	case provider.Fastest:
		return rankRule{nil, alike}, true
	case provider.LeastUsed:
		return rankRule{func(s Seat) float64 { return knownValue(math.Floor(s.Used/5), s.Known) }, 1}, true
	case provider.Pace:
		return rankRule{func(s Seat) float64 { return knownValue(1/s.Pace, s.Pace > 0) }, 1.1}, true
	case provider.SmallFirst:
		return rankRule{func(s Seat) float64 { return knownValue(float64(s.Window), s.Window > 0) }, 1}, true
	}
	return rankRule{}, false
}

// ExpiryTier groups the next still-active loss of allowance or credits.
func ExpiryTier(s Seat, now time.Time) int {
	var expiry time.Time
	if s.Expiry != nil {
		expiry = *s.Expiry
	} else {
		for _, t := range s.Soon {
			if t.After(now) && (expiry.IsZero() || t.Before(expiry)) {
				expiry = t
			}
		}
		if s.Lapse.After(now) && (expiry.IsZero() || s.Lapse.Before(expiry)) {
			expiry = s.Lapse
		}
	}
	if expiry.After(now) {
		for i, days := range [...]int{1, 7, 30, 365} {
			if expiry.Sub(now) <= time.Duration(days)*24*time.Hour {
				return i
			}
		}
	}
	return 4
}
