package gateway

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/sessions"
)

type agyCallKey struct {
	agent, session           string
	input, cacheRead, output int
}

// mergeAgyContextCalls attaches the plaintext breakdown to its native call
// before gateway matching. A transcript can also have turns whose native
// usage record is missing, so those turns enter the same matcher as well.
func mergeAgyContextCalls(calls []sessions.Call, turns []sessions.AgyContextTurn) ([]sessions.Call, map[int]sessions.AgyContextTurn) {
	details := make(map[int]sessions.AgyContextTurn, len(turns))
	if len(turns) == 0 {
		return calls, details
	}
	byStep := map[string]int{}
	byTokens := map[agyCallKey][]int{}
	for i, c := range calls {
		if c.Agent != "agy" && c.Agent != "antigravity" {
			continue
		}
		if path := strings.ToLower(strings.ReplaceAll(c.File, `\`, "/")); strings.HasPrefix(path, "//wsl.localhost/") || strings.HasPrefix(path, "//wsl$/") {
			continue
		}
		if c.Msg != "" {
			byStep[c.Msg] = i
		}
		key := agyCallKey{c.Agent, c.Session, c.Input, c.CacheRead, c.Output}
		byTokens[key] = append(byTokens[key], i)
	}
	for _, t := range turns {
		step := t.Agent + ":" + t.ConvID + ":" + strconv.Itoa(t.StepIndex)
		i, found := byStep[step]
		if !found {
			key := agyCallKey{t.Agent, t.ConvID, t.Input, t.CacheRead, t.Output}
			for _, candidate := range byTokens[key] {
				d := calls[candidate].Time.Sub(t.Time)
				if _, used := details[candidate]; used || d < -2*time.Second || d > 2*time.Second {
					continue
				}
				if found {
					found = false
					break
				} // repeated totals alone do not identify a step
				i, found = candidate, true
			}
		}
		if !found {
			i = len(calls)
			calls = append(calls, sessions.Call{
				Agent: t.Agent, Session: t.ConvID, Time: t.Time, Model: t.Model, Msg: step,
				Tokens:     sessions.Tokens{Input: t.Input, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Output: t.Output},
				ResponseID: t.ResponseID, Millis: t.Millis, Reasoning: t.Reasoning,
			})
		}
		details[i] = t
	}
	return calls, details
}

func agyContextRoute(c sessions.Call, t sessions.AgyContextTurn) Route {
	model := cmp.Or(c.Model, t.Model, "unknown")
	response := cmp.Or(c.ResponseID, t.ResponseID)
	if response == "" && c.Agent == "antigravity" {
		id := strings.TrimPrefix(c.Msg, "antigravity:")
		response, _ = strings.CutPrefix(strings.TrimPrefix(id, "insiders-"), "response:")
		if response == id {
			response = ""
		}
	}
	route := newLocalContextRoute(localRouteSpec{
		id:   syntheticRouteID(agyRouteIDBase, t.Agent+":"+t.ConvID+":"+strconv.Itoa(t.StepIndex)),
		time: c.Time, agent: t.Agent, session: t.ConvID, title: t.Title, model: model, provider: t.Agent, responseID: response,
		input: c.Input, output: c.Output, cacheRead: c.CacheRead, cacheWrite: c.CacheWrite, reasoning: c.Reasoning, millis: c.Millis,
		window: contextWindowFor(model, c.Requested), turn: t.Turn, breakdown: t.Breakdown,
	})
	route.ParentSession = t.Parent
	return route
}
