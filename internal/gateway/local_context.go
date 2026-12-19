package gateway

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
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
	breakdown    *sessions.LocalPromptBreakdown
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
		Prompt: buildLocalPrompt(s.breakdown, totalIn, s.window, turn),
	}
}

func addPromptItem(b *promptBuilder, kind, name, tag string, count, tokens int) {
	if tokens <= 0 {
		return
	}
	m := b.parts[kind]
	if m == nil {
		m = map[itemKeyPair]*PromptItem{}
		b.parts[kind] = m
	}
	k := itemKeyPair{tag: tag, name: name}
	it := m[k]
	if it == nil {
		it = &PromptItem{Name: name, Tag: tag}
		m[k] = it
	}
	if count > 0 {
		it.N += count
	} else {
		it.N++
	}
	it.Tokens += tokens
}

func buildLocalPrompt(bd *sessions.LocalPromptBreakdown, totalIn, window, fallbackTurn int) *Prompt {
	if fallbackTurn <= 0 {
		fallbackTurn = 1
	}
	if bd == nil {
		return &Prompt{
			Window:  window,
			Tokens:  totalIn,
			Counted: true,
			Turns:   fallbackTurn,
			Parts: []PromptPart{
				{
					Kind:   PartChat,
					Tokens: totalIn,
					Items: []PromptItem{
						{
							Name:   strconv.Itoa(fallbackTurn),
							Tag:    "turn",
							Tokens: totalIn,
						},
					},
				},
			},
		}
	}

	b := newPromptBuilder()
	b.turn = max(bd.UserTurns, len(bd.Turns))

	// System items + base system prompt estimate
	for _, sys := range bd.SysItems {
		addPromptItem(b, PartSystem, sys.Name, "", 1, sys.Tokens)
	}
	if bd.SysBase > 0 {
		addPromptItem(b, PartSystem, "prompt", "", 1, bd.SysBase)
	}

	// Tools: allocate across observed MCP servers, observed built-in tools, and remainder namespace
	toolsBudget := max(1, bd.ToolsBase)
	usedTools := 0
	if len(bd.MCPServers) > 0 {
		mcpCap := max(1, toolsBudget*60/100)
		var servers []string
		for srv := range bd.MCPServers {
			servers = append(servers, srv)
		}
		sort.Strings(servers)
		each := min(900, max(1, mcpCap/len(servers)))
		for _, srv := range servers {
			calls := bd.MCPServers[srv]
			alloc := min(each, toolsBudget-usedTools)
			if alloc <= 0 {
				break
			}
			addPromptItem(b, PartTools, srv, "mcp", max(2, calls), alloc)
			usedTools += alloc
		}
	}
	if len(bd.CalledTools) > 0 && usedTools < toolsBudget {
		var toolNames []string
		for tn := range bd.CalledTools {
			toolNames = append(toolNames, tn)
		}
		sort.Strings(toolNames)
		remCap := toolsBudget - usedTools
		each := min(320, max(1, remCap/max(1, len(toolNames)+1)))
		for _, tn := range toolNames {
			if usedTools >= toolsBudget {
				break
			}
			alloc := min(each, toolsBudget-usedTools)
			if alloc <= 0 {
				break
			}
			addPromptItem(b, PartTools, tn, "", 1, alloc)
			usedTools += alloc
		}
	}
	if rem := toolsBudget - usedTools; rem > 0 || usedTools == 0 {
		if rem <= 0 {
			rem = 1
		}
		addPromptItem(b, PartTools, "built-in", "namespace", max(2, rem/350), rem)
	}

	if bd.Skills > 0 {
		addPromptItem(b, PartSkills, "skills", "skills", 1, bd.Skills)
	}
	for _, mem := range bd.Memory {
		addPromptItem(b, PartMemory, mem.Name, mem.Tag, 1, mem.Tokens)
	}
	for _, f := range bd.Files {
		addPromptItem(b, PartFiles, f.Path, f.Tag, 1, f.Tokens)
	}
	for _, res := range bd.Results {
		addPromptItem(b, PartResults, res.Name, "result", max(1, res.Count), res.Tokens)
	}

	if len(bd.Turns) > 0 {
		for _, t := range bd.Turns {
			addPromptItem(b, PartChat, strconv.Itoa(max(1, t.Turn)), "turn", 1, max(1, t.Tokens))
		}
	} else {
		addPromptItem(b, PartChat, strconv.Itoa(fallbackTurn), "turn", 1, 1)
	}
	if b.turn <= 0 {
		b.turn = fallbackTurn
	}

	p := b.prompt()
	p.calibrate(totalIn, window)

	// Ensure PartTools stays non-zero after rounding calibration so withTools treats turns consistently.
	if totalIn >= 2 {
		hasTools := false
		toolsIdx := -1
		bigIdx := 0
		for i := range p.Parts {
			if p.Parts[i].Kind == PartTools {
				hasTools = true
				toolsIdx = i
			}
			if p.Parts[i].Tokens > p.Parts[bigIdx].Tokens {
				bigIdx = i
			}
		}
		if hasTools && toolsIdx >= 0 && p.Parts[toolsIdx].Tokens <= 0 && p.Parts[bigIdx].Tokens > 1 {
			p.Parts[toolsIdx].Tokens = 1
			if len(p.Parts[toolsIdx].Items) > 0 && p.Parts[toolsIdx].Items[0].Tokens <= 0 {
				p.Parts[toolsIdx].Items[0].Tokens = 1
			}
			p.Parts[bigIdx].Tokens--
		}
	}
	return p
}

// LocalContextRoutesForDays converts the native calls that the gateway did
// not serve into Context history. The same routes can be shared through WebDAV.
func LocalContextRoutesForDays(days []string) ([]Route, string) {
	if len(days) == 0 {
		return nil, ""
	}
	wanted := make(map[string]bool, len(days))
	var since time.Time
	for _, day := range days {
		if at, err := time.ParseInLocation(dayForm, day, time.Local); err == nil {
			wanted[day] = true
			if since.IsZero() || at.Before(since) {
				since = at
			}
		}
	}
	if since.IsZero() {
		return nil, ""
	}
	reader := usage.LogCalls
	if reader == nil {
		reader = sessions.Calls
	}
	calls := slices.Clone(reader(since))
	turns, _ := sessions.AgyContextTurnsForDays(days)
	calls, details := mergeAgyContextCalls(calls, turns)

	type sessionKey struct{ agent, session, file string }
	type dayKey struct{ agent, session, day string }
	keyOf := func(c sessions.Call) sessionKey { return sessionKey{c.Agent, c.Session, c.File} }
	eligible := usage.NonGatewayCallIndexes(since, calls)
	needed := map[sessionKey]bool{}
	for _, i := range eligible {
		c := calls[i]
		if _, agy := details[i]; !agy && wanted[c.Time.Local().Format(dayForm)] && c.Input+c.CacheRead+c.CacheWrite > 0 {
			needed[keyOf(c)] = true
		}
	}
	var refs []sessions.CallRef
	refAt := map[int]int{}
	for i, c := range calls {
		if needed[keyOf(c)] && c.Input+c.CacheRead+c.CacheWrite > 0 {
			refAt[i] = len(refs)
			refs = append(refs, sessions.CallRef{Agent: c.Agent, Session: c.Session, File: c.File, Time: c.Time, TotalIn: c.Input + c.CacheRead + c.CacheWrite})
		}
	}
	breakdowns := sessions.LocalCallBreakdowns(refs)
	slices.SortStableFunc(eligible, func(i, j int) int { return calls[i].Time.Compare(calls[j].Time) })
	grouped := map[dayKey][]Route{}
	sequences := map[string]int{}
	for _, i := range eligible {
		c := calls[i]
		day := c.Time.Local().Format(dayForm)
		if !wanted[day] || c.Agent == "" || c.Input+c.CacheRead+c.CacheWrite <= 0 {
			continue
		}
		group := dayKey{c.Agent, c.Session, day}
		if t, ok := details[i]; ok {
			grouped[group] = append(grouped[group], agyContextRoute(c, t))
			continue
		}
		var breakdown *sessions.LocalPromptBreakdown
		if n, ok := refAt[i]; ok {
			breakdown = breakdowns[n]
		}
		model := strings.TrimSpace(c.Model)
		if model == "" {
			model = strings.TrimSpace(c.Requested)
		}
		if model == "" {
			model = "unknown"
		}
		identity := fmt.Sprintf("%q/%q/%q/%q/%q/%d/%v", c.Agent, c.Session, c.ResponseID, c.RequestID, c.Msg, c.Time.UnixNano(), c.Tokens)
		seq := sequences[identity]
		sequences[identity]++
		errText := c.ErrorText
		if errText == "" {
			errText = c.Error
		}
		grouped[group] = append(grouped[group], newLocalContextRoute(localRouteSpec{
			id:   syntheticRouteID(localRouteIDBase, identity+"/"+strconv.Itoa(seq)),
			time: c.Time, agent: c.Agent, session: c.Session, model: model, provider: c.Upstream,
			sub: sessions.SubagentOf(c.File), responseID: c.ResponseID, errText: errText, millis: c.Millis,
			input: c.Input, output: c.Output, cacheRead: c.CacheRead, cacheWrite: c.CacheWrite, reasoning: c.Reasoning,
			window: contextWindowFor(model, c.Requested), turn: len(grouped[group]) + 1, breakdown: breakdown,
		}))
	}
	var routes []Route
	for _, group := range grouped {
		routes = append(routes, downsampleLocalRoutes(group, localMaxDaySessionPoints)...)
	}
	if len(routes) == 0 {
		return nil, ""
	}
	ensureSessionToolsConsistency(routes)
	enrichLocalRouteTitles(routes)
	slices.SortFunc(routes, func(a, b Route) int {
		if order := a.Time.Compare(b.Time); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, r := range routes {
		_ = enc.Encode(r)
	}
	return routes, hex.EncodeToString(h.Sum(nil)[:16])
}

func ensureSessionToolsConsistency(routes []Route) {
	hasTools := map[string]bool{}
	routeHasTools := func(r *Route) bool {
		if r.Prompt == nil {
			return false
		}
		for _, pt := range r.Prompt.Parts {
			if pt.Kind == PartTools && pt.Tokens > 0 {
				return true
			}
		}
		return false
	}
	for i := range routes {
		if routes[i].Session != "" && routeHasTools(&routes[i]) {
			hasTools[routes[i].Agent+"\x00"+routes[i].Session] = true
		}
	}
	for i := range routes {
		r := &routes[i]
		if r.Session == "" || r.Prompt == nil || r.Prompt.Tokens < 2 {
			continue
		}
		if !hasTools[r.Agent+"\x00"+r.Session] || routeHasTools(r) {
			continue
		}
		bigIdx := -1
		for j := range r.Prompt.Parts {
			if bigIdx < 0 || r.Prompt.Parts[j].Tokens > r.Prompt.Parts[bigIdx].Tokens {
				bigIdx = j
			}
		}
		if bigIdx >= 0 && r.Prompt.Parts[bigIdx].Tokens > 1 {
			r.Prompt.Parts[bigIdx].Tokens--
			r.Prompt.Parts = append([]PromptPart{{
				Kind:   PartTools,
				Tokens: 1,
				Items:  []PromptItem{{Name: "built-in", Tag: "namespace", N: 2, Tokens: 1}},
			}}, r.Prompt.Parts...)
		}
	}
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
