package gateway

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

const (
	defaultLocalContextWindow = 200_000
	localMaxDaySessionPoints  = 120
	localTailKeepPoints       = 48
	localProviderName         = "local-session"
	// Keep synthetic route IDs within [4e15, 8e15) so every ID remains exact
	// inside JavaScript Number.MAX_SAFE_INTEGER (9,007,199,254,740,991).
	agyRouteIDBase   int64 = 4_000_000_000_000_000
	localRouteIDBase int64 = 6_000_000_000_000_000
	syntheticIDSpan        = 2_000_000_000_000_000
)

type localRouteSpec struct {
	id           int64
	time         time.Time
	agent        string
	session      string
	title        string
	model        string
	provider     string
	sub          string
	responseID   string
	errText      string
	millis       int64
	input        int
	output       int
	cacheRead    int
	cacheWrite   int
	reasoning    int
	cacheUnknown bool
	window       int
	turn         int
}

func syntheticRouteID(base int64, key string) int64 {
	sum := sha256.Sum256([]byte(key))
	v := binary.BigEndian.Uint64(sum[:8]) % syntheticIDSpan
	return base + int64(v)
}

func bracketWindowOf(id string) int {
	low := strings.ToLower(strings.TrimSpace(id))
	if !strings.HasSuffix(low, "]") {
		return 0
	}
	i := strings.LastIndexByte(low, '[')
	if i <= 0 {
		return 0
	}
	mark := low[i+1 : len(low)-1]
	unit := 0
	switch {
	case strings.HasSuffix(mark, "k"):
		unit = 1_000
	case strings.HasSuffix(mark, "m"):
		unit = 1_000_000
	default:
		return 0
	}
	num := mark[:len(mark)-1]
	if num == "" || strings.Trim(num, "0123456789.") != "" {
		return 0
	}
	n, err := strconv.ParseFloat(num, 64)
	if err != nil || n <= 0 {
		return 0
	}
	w := int(n * float64(unit))
	if w < 4_000 {
		return 0
	}
	return w
}

func contextWindowFor(model, requested string) int {
	for _, id := range []string{requested, model} {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if w := bracketWindowOf(id); w > 0 {
			return w
		}
		if w := catalog.ContextOf(id); w > 0 {
			return w
		}
		if w := catalog.NameWindow(id); w > 0 {
			return w
		}
	}
	low := strings.ToLower(requested + " " + model)
	if strings.Contains(low, "gemini") || strings.Contains(low, "hydrogen") || strings.Contains(low, "argon") {
		return 1_000_000
	}
	return defaultLocalContextWindow
}

func newLocalContextRoute(s localRouteSpec) Route {
	totalIn := s.input + s.cacheRead + s.cacheWrite
	status := 200
	if s.errText != "" {
		status = 500
	}
	millis := s.millis
	if millis <= 0 {
		millis = 1000
	}
	prov := s.provider
	if prov == "" {
		prov = localProviderName
	}
	turn := s.turn
	if turn <= 0 {
		turn = 1
	}
	return Route{
		ID:         s.id,
		Time:       s.time,
		Agent:      s.agent,
		Session:    s.session,
		Title:      s.title,
		Model:      s.model,
		Provider:   prov,
		Sub:        s.sub,
		ResponseID: s.responseID,
		Done:       true,
		Status:     status,
		Error:      s.errText,
		Millis:     millis,
		Tokens:     totalIn + s.output,
		Output:     s.output,
		Usage: []RouteUsage{
			{
				Provider:     prov,
				Model:        s.model,
				Input:        s.input,
				Output:       s.output,
				CacheRead:    s.cacheRead,
				CacheWrite:   s.cacheWrite,
				Reasoning:    s.reasoning,
				CacheUnknown: s.cacheUnknown,
			},
		},
		Prompt: &Prompt{
			Window:  s.window,
			Tokens:  totalIn,
			Counted: true,
			Turns:   turn,
			Parts: []PromptPart{
				{
					Kind:   PartChat,
					Tokens: totalIn,
					Items: []PromptItem{
						{
							Name:   fmt.Sprintf("turn-%d", turn),
							Tag:    "turn",
							Tokens: totalIn,
						},
					},
				},
			},
		},
	}
}

// LocalContextRoutesForDays merges live Antigravity transcript turns with all
// other local non-gateway agent calls (Source == "log" in usage.OwnDays) for
// the requested local YYYY-MM-DD days. Gateway-matched requests and
// Antigravity sessions already covered by transcript.jsonl are excluded so
// nothing is double-counted.
func LocalContextRoutesForDays(days []string) ([]Route, string) {
	if len(days) == 0 {
		return nil, ""
	}
	wantDays := make(map[string]bool, len(days))
	oldestDay := ""
	for _, d := range days {
		if d == "" {
			continue
		}
		wantDays[d] = true
		if oldestDay == "" || d < oldestDay {
			oldestDay = d
		}
	}
	if len(wantDays) == 0 {
		return nil, ""
	}

	agyRoutes, agyStamp := AgyContextRoutesForDays(days)
	coveredAgy := make(map[string]bool, len(agyRoutes))
	for _, r := range agyRoutes {
		if r.Session != "" {
			coveredAgy[r.Session] = true
		}
	}

	cutoff := time.Now().AddDate(0, 0, -31)
	if parsed, err := time.ParseInLocation(dayForm, oldestDay, time.Local); err == nil {
		cutoff = parsed.Add(-24 * time.Hour)
	}
	ownDays := usage.OwnDays(cutoff)

	type groupKey struct {
		agent   string
		session string
		day     string
	}
	grouped := map[groupKey][]usage.SharedCall{}
	for _, calls := range ownDays {
		for _, sc := range calls {
			if sc.Source != "log" {
				continue
			}
			totalIn := sc.Input + sc.CacheRead + sc.CacheWrite
			if totalIn <= 0 || sc.Agent == "" {
				continue
			}
			day := sc.Time.Local().Format(dayForm)
			if !wantDays[day] {
				continue
			}
			if (sc.Agent == "antigravity" || sc.Agent == "agy") && sc.Session != "" && coveredAgy[sc.Session] {
				continue
			}
			k := groupKey{agent: sc.Agent, session: sc.Session, day: day}
			grouped[k] = append(grouped[k], sc)
		}
	}

	if len(grouped) == 0 {
		return agyRoutes, agyStamp
	}

	localRoutes := make([]Route, 0, len(grouped)*4)
	seqSeen := map[string]int{}
	for k, calls := range grouped {
		sort.SliceStable(calls, func(i, j int) bool {
			if !calls[i].Time.Equal(calls[j].Time) {
				return calls[i].Time.Before(calls[j].Time)
			}
			return calls[i].Input+calls[i].CacheRead+calls[i].CacheWrite <
				calls[j].Input+calls[j].CacheRead+calls[j].CacheWrite
		})
		routes := make([]Route, 0, len(calls))
		for i, sc := range calls {
			model := strings.TrimSpace(sc.Model)
			if model == "" {
				model = strings.TrimSpace(sc.Requested)
			}
			if model == "" {
				model = "unknown"
			}
			idBase := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d|%d|%d|%d",
				k.agent, k.session, sc.ResponseID, sc.RequestID, sc.MessageID,
				sc.Time.UnixNano(), sc.Input, sc.CacheRead, sc.CacheWrite, sc.Output)
			seq := seqSeen[idBase]
			seqSeen[idBase] = seq + 1

			errText := sc.Error
			if errText == "" {
				errText = sc.ErrType
			}
			prov := sc.SessionProvider
			if prov == "" {
				prov = localProviderName
			}
			routes = append(routes, newLocalContextRoute(localRouteSpec{
				id:           syntheticRouteID(localRouteIDBase, idBase+"|"+strconv.Itoa(seq)),
				time:         sc.Time,
				agent:        k.agent,
				session:      k.session,
				model:        model,
				provider:     prov,
				sub:          sc.Subagent,
				responseID:   sc.ResponseID,
				errText:      errText,
				millis:       sc.Millis,
				input:        sc.Input,
				output:       sc.Output,
				cacheRead:    sc.CacheRead,
				cacheWrite:   sc.CacheWrite,
				reasoning:    sc.Reasoning,
				cacheUnknown: sc.CacheUnknown,
				window:       contextWindowFor(model, sc.Requested),
				turn:         i + 1,
			}))
		}
		if len(routes) > localMaxDaySessionPoints {
			routes = downsampleLocalRoutes(routes, localMaxDaySessionPoints)
		}
		localRoutes = append(localRoutes, routes...)
	}

	enrichLocalRouteTitles(localRoutes)

	all := make([]Route, 0, len(agyRoutes)+len(localRoutes))
	all = append(all, agyRoutes...)
	all = append(all, localRoutes...)
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].Time.Equal(all[j].Time) {
			return all[i].Time.Before(all[j].Time)
		}
		return all[i].ID < all[j].ID
	})

	h := sha256.New()
	h.Write([]byte(agyStamp))
	for _, r := range localRoutes {
		toks := 0
		if r.Prompt != nil {
			toks = r.Prompt.Tokens
		}
		fmt.Fprintf(h, "\n%d|%d|%d|%s|%s", r.ID, r.Time.UnixNano(), toks, r.Model, r.Title)
	}
	return all, hex.EncodeToString(h.Sum(nil)[:16])
}

func downsampleLocalRoutes(routes []Route, limit int) []Route {
	n := len(routes)
	if n <= limit || limit <= 0 {
		return routes
	}
	keep := make([]bool, n)
	keep[0] = true
	tailStart := max(0, n-localTailKeepPoints)
	for i := tailStart; i < n; i++ {
		keep[i] = true
	}
	peakIdx, peakTokens := 0, -1
	for i := 0; i < n; i++ {
		cur := routePromptTokens(routes[i])
		if cur > peakTokens {
			peakTokens, peakIdx = cur, i
		}
		if i > 0 {
			prev := routePromptTokens(routes[i-1])
			if prev >= 20_000 && cur < prev*6/10 {
				keep[i-1] = true
				keep[i] = true
			}
		}
	}
	keep[peakIdx] = true

	var anchors []int
	for i := 0; i < n; i++ {
		if keep[i] {
			anchors = append(anchors, i)
		}
	}
	if len(anchors) >= limit {
		out := make([]Route, 0, len(anchors))
		for _, idx := range anchors {
			out = append(out, routes[idx])
		}
		return out
	}

	var middle []int
	for i := 1; i < tailStart; i++ {
		if !keep[i] {
			middle = append(middle, i)
		}
	}
	need := limit - len(anchors)
	if need >= len(middle) {
		for _, idx := range middle {
			keep[idx] = true
		}
	} else if need > 0 {
		for j := 0; j < need; j++ {
			pos := (j * len(middle)) / need
			keep[middle[pos]] = true
		}
	}

	out := make([]Route, 0, limit)
	for i, ok := range keep {
		if ok {
			out = append(out, routes[i])
		}
	}
	return out
}

func routePromptTokens(r Route) int {
	if r.Prompt == nil {
		return 0
	}
	return r.Prompt.Tokens
}

func enrichLocalRouteTitles(routes []Route) {
	if len(routes) == 0 {
		return
	}
	var codexIDs, desktopIDs, piIDs, otherKeys []string
	seen := map[string]bool{}
	for _, r := range routes {
		if r.Session == "" || r.Title != "" {
			continue
		}
		sk := r.Agent + "\x00" + r.Session
		if seen[sk] {
			continue
		}
		seen[sk] = true
		switch r.Agent {
		case "codex":
			codexIDs = append(codexIDs, r.Session)
		case "claude-desktop":
			desktopIDs = append(desktopIDs, r.Session)
		case "pi", "pi-desktop":
			piIDs = append(piIDs, r.Session)
		default:
			otherKeys = append(otherKeys, r.Agent+":"+r.Session)
		}
	}

	titles := map[string]string{}
	if len(codexIDs) > 0 {
		for id, title := range sessions.CodexTitles(codexIDs) {
			if title != "" {
				titles["codex\x00"+id] = title
			}
		}
	}
	if len(desktopIDs) > 0 {
		for id, title := range sessions.DesktopTitles(desktopIDs) {
			if title != "" {
				titles["claude-desktop\x00"+id] = title
			}
		}
	}
	if len(piIDs) > 0 {
		piTitles := sessions.PIDesktopTitles(piIDs)
		for _, id := range piIDs {
			if title := piTitles[id]; title != "" {
				titles["pi\x00"+id] = title
				titles["pi-desktop\x00"+id] = title
			} else {
				otherKeys = append(otherKeys, "pi:"+id)
			}
		}
	}
	if len(otherKeys) > 0 {
		for k, title := range sessions.Titles(otherKeys) {
			if title == "" {
				continue
			}
			if agent, id, ok := strings.Cut(k, ":"); ok {
				titles[agent+"\x00"+id] = title
			}
		}
	}
	for i := range routes {
		if routes[i].Title == "" && routes[i].Session != "" {
			if title := titles[routes[i].Agent+"\x00"+routes[i].Session]; title != "" {
				routes[i].Title = title
			}
		}
	}
}
