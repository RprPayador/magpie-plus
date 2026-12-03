package sessions

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/lazyre"
)

// LocalFileItem represents one file or inline image loaded into a non-gateway
// local session's context window.
type LocalFileItem struct {
	Path   string
	Tag    string // "read", "shell", "image"
	Tokens int
}

// LocalResultItem aggregates non-file tool outputs for a tool name.
type LocalResultItem struct {
	Name   string
	Count  int
	Tokens int
}

// LocalMemoryItem represents an instruction/reminder/compaction-summary item.
type LocalMemoryItem struct {
	Name   string
	Tag    string // "project", "user", "memory", "reminder", ""
	Tokens int
}

// LocalTurnItem tracks estimated tokens contributed by one user turn.
type LocalTurnItem struct {
	Turn   int
	Tokens int
}

// LocalPromptBreakdown holds reconstructed prompt composition from local
// transcripts before calibrating against the vendor-reported prompt total.
type LocalPromptBreakdown struct {
	SysBase     int
	SysItems    []LocalMemoryItem
	ToolsBase   int
	CalledTools map[string]int
	MCPServers  map[string]int
	Skills      int
	Memory      []LocalMemoryItem
	Files       []LocalFileItem
	Results     []LocalResultItem
	Turns       []LocalTurnItem
	UserTurns   int
}

// CallRef identifies one chronological local call to align with a transcript.
type CallRef struct {
	Agent   string
	Session string
	File    string
	Time    time.Time
	TotalIn int
}

const (
	estImageTokens     = 1600
	localMaxItems      = 32
	localMaxSnapshots  = 4000
	localMinHiddenDiff = 400
)

var (
	localReadTools = map[string]bool{
		"Read": true, "read": true, "read_file": true, "ReadFile": true,
		"view": true, "View": true, "view_file": true, "view_file_outline": true,
		"view_code_item": true, "NotebookRead": true, "readFile": true,
		"open_file": true, "cat": true,
	}
	localPathKeys = []string{
		"Path", "file_path", "path", "filePath", "AbsolutePath",
		"File", "target_file", "notebook_path", "filename", "uri",
	}
	localShellTools = map[string]bool{
		"run_command": true, "Bash": true, "bash": true, "shell": true,
		"exec_command": true, "RunCommand": true,
	}
	localReadCmds = map[string]bool{
		"cat": true, "head": true, "tail": true, "nl": true, "bat": true, "less": true, "more": true,
	}
	localContentsOf       = lazyre.New(`(?m)^Contents of (\S.*?) \(([^()\n]*(?:\([^()\n]*\)[^()\n]*)*)\):[ \t]*$`)
	localInstructionsFrom = lazyre.New(`(?m)^Instructions from: (\S.*?)[ \t]*$`)
	localAgentsFor        = lazyre.New(`^# (\S+\.md) instructions for (\S.*?)[ \t]*\n`)
	localLeadTag          = lazyre.New(`^\s*<([a-zA-Z_][\w -]{0,40})>`)
	localCmdOfExec        = lazyre.New(`\bcmd\s*:\s*"((?:[^"\\]|\\.)*)"`)
	localToolOfJS         = lazyre.New(`\btools\.(\w+)\s*\(`)
)

func estPromptTokens(s string) int {
	if s == "" {
		return 0
	}
	ascii, other := 0, 0
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			ascii++
			i++
			continue
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		other++
		i += n
	}
	t := (ascii+3)/4 + other
	if t == 0 && strings.TrimSpace(s) != "" {
		return 1
	}
	return t
}

func classifyLocalToolCall(name string, rawArgs []byte) (filePath, fileTag, resultName, mcpServer string) {
	if strings.HasPrefix(name, "mcp__") {
		rest := strings.TrimPrefix(name, "mcp__")
		srv := rest
		tool := ""
		if i := strings.Index(rest, "__"); i > 0 {
			srv = rest[:i]
			tool = rest[i+2:]
		}
		mcpServer = srv
		if tool != "" {
			resultName = srv + "/" + tool
		} else {
			resultName = srv
		}
		return "", "", resultName, mcpServer
	}
	if name == "call_mcp_tool" {
		srv := gjson.GetBytes(rawArgs, "ServerName").String()
		if srv == "" {
			srv = gjson.GetBytes(rawArgs, "server_name").String()
		}
		tool := gjson.GetBytes(rawArgs, "ToolName").String()
		if tool == "" {
			tool = gjson.GetBytes(rawArgs, "tool_name").String()
		}
		if srv != "" {
			mcpServer = srv
			if tool != "" {
				resultName = srv + "/" + tool
			} else {
				resultName = srv
			}
			return "", "", resultName, mcpServer
		}
		return "", "", "mcp", ""
	}
	if localReadTools[name] {
		for _, k := range localPathKeys {
			if p := strings.TrimSpace(gjson.GetBytes(rawArgs, k).String()); p != "" {
				return filepath.ToSlash(p), "read", "", ""
			}
		}
	}
	effName := name
	var cmd string
	if localShellTools[name] || name == "" {
		for _, k := range []string{"CommandLine", "command", "cmd"} {
			r := gjson.GetBytes(rawArgs, k)
			if r.Type == gjson.String && r.String() != "" {
				cmd = r.String()
				break
			}
			if r.IsArray() {
				var parts []string
				for _, x := range r.Array() {
					if s := x.String(); s != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					cmd = strings.Join(parts, " ")
					break
				}
			}
		}
		if cmd == "" {
			s := string(rawArgs)
			if m := localToolOfJS.FindStringSubmatch(s); m != nil {
				effName = m[1]
			}
			if m := localCmdOfExec.FindStringSubmatch(s); m != nil {
				cmd, _ = strconv.Unquote(`"` + m[1] + `"`)
			}
		}
		if cmd != "" {
			if files := filesOfLocalCommand(cmd); len(files) > 0 {
				return filepath.ToSlash(files[0]), "shell", "", ""
			}
		}
	}
	if effName == "" {
		effName = "tool"
	}
	return "", "", effName, ""
}

func filesOfLocalCommand(cmd string) []string {
	cmd = strings.TrimSpace(cmd)
	for _, pre := range []string{"bash -lc ", "bash -c ", "sh -c ", "zsh -lc "} {
		if strings.HasPrefix(cmd, pre) {
			cmd = strings.Trim(strings.TrimSpace(cmd[len(pre):]), `"'`)
		}
	}
	if strings.ContainsAny(cmd, "|;&><`$") {
		if i := strings.Index(cmd, "&&"); i >= 0 && strings.HasPrefix(cmd, "cd ") && !strings.ContainsAny(cmd[i+2:], "|;&><`$") {
			cmd = strings.TrimSpace(cmd[i+2:])
		} else {
			return nil
		}
	}
	f := strings.Fields(cmd)
	if len(f) < 2 {
		return nil
	}
	sed := f[0] == "sed" && slices.Contains(f, "-n")
	if !localReadCmds[f[0]] && !sed {
		return nil
	}
	var files []string
	for i := 1; i < len(f); i++ {
		a := strings.Trim(f[i], `"'`)
		if strings.HasPrefix(a, "-") {
			if (a == "-n" || a == "-c") && !sed && i+1 < len(f) {
				i++
			}
			continue
		}
		if sed && strings.HasSuffix(a, "p") && strings.ContainsAny(a, "0123456789,") && !strings.Contains(a, "/") && !strings.Contains(a, ".") {
			continue
		}
		if _, err := strconv.Atoi(a); err == nil {
			continue
		}
		files = append(files, a)
	}
	return files
}

type pendingToolCall struct {
	filePath   string
	fileTag    string
	resultName string
}

type localPromptAcc struct {
	baselineSet     bool
	sysBase         int
	toolsBase       int
	toolDefinitions int
	sysItems        map[string]int
	calledTools     map[string]int
	mcpServers      map[string]int
	skills          int
	memory          map[string]LocalMemoryItem
	files           map[string]LocalFileItem
	results         map[string]LocalResultItem
	turns           []LocalTurnItem
	userTurn        int
	pendingTools    []pendingToolCall
	prevTotalIn     int
}

func newLocalPromptAcc() *localPromptAcc {
	return &localPromptAcc{
		sysItems:    map[string]int{},
		calledTools: map[string]int{},
		mcpServers:  map[string]int{},
		memory:      map[string]LocalMemoryItem{},
		files:       map[string]LocalFileItem{},
		results:     map[string]LocalResultItem{},
	}
}

func (a *localPromptAcc) cloneRaw() *localPromptAcc {
	cp := &localPromptAcc{
		baselineSet:     a.baselineSet,
		sysBase:         a.sysBase,
		toolsBase:       a.toolsBase,
		toolDefinitions: a.toolDefinitions,
		skills:          a.skills,
		userTurn:        a.userTurn,
		prevTotalIn:     a.prevTotalIn,
		sysItems:        make(map[string]int, len(a.sysItems)),
		calledTools:     make(map[string]int, len(a.calledTools)),
		mcpServers:      make(map[string]int, len(a.mcpServers)),
		memory:          make(map[string]LocalMemoryItem, len(a.memory)),
		files:           make(map[string]LocalFileItem, len(a.files)),
		results:         make(map[string]LocalResultItem, len(a.results)),
		turns:           slices.Clone(a.turns),
	}
	for k, v := range a.sysItems {
		cp.sysItems[k] = v
	}
	for k, v := range a.calledTools {
		cp.calledTools[k] = v
	}
	for k, v := range a.mcpServers {
		cp.mcpServers[k] = v
	}
	for k, v := range a.memory {
		cp.memory[k] = v
	}
	for k, v := range a.files {
		cp.files[k] = v
	}
	for k, v := range a.results {
		cp.results[k] = v
	}
	return cp
}

func (a *localPromptAcc) visibleTokens() int {
	sum := a.skills + a.toolDefinitions
	for _, v := range a.sysItems {
		sum += v
	}
	for _, m := range a.memory {
		sum += m.Tokens
	}
	for _, f := range a.files {
		sum += f.Tokens
	}
	for _, r := range a.results {
		sum += r.Tokens
	}
	for _, t := range a.turns {
		sum += t.Tokens
	}
	return sum
}

func (a *localPromptAcc) addTurnTokens(tokens int) {
	if tokens <= 0 {
		return
	}
	if a.userTurn == 0 {
		a.userTurn = 1
	}
	if n := len(a.turns); n > 0 && a.turns[n-1].Turn == a.userTurn {
		a.turns[n-1].Tokens += tokens
		return
	}
	a.turns = append(a.turns, LocalTurnItem{Turn: a.userTurn, Tokens: tokens})
}

func (a *localPromptAcc) startUserTurn(tokens int) {
	a.userTurn++
	a.pendingTools = nil
	if tokens > 0 {
		a.turns = append(a.turns, LocalTurnItem{Turn: a.userTurn, Tokens: tokens})
	}
}

func (a *localPromptAcc) recordToolCall(name string, rawArgs []byte, argTokens int) {
	fp, ftag, resName, mcpSrv := classifyLocalToolCall(name, rawArgs)
	if mcpSrv != "" {
		a.mcpServers[mcpSrv]++
	} else if name != "" {
		a.calledTools[name]++
	}
	if argTokens > 0 {
		a.addTurnTokens(argTokens)
	}
	a.pendingTools = append(a.pendingTools, pendingToolCall{
		filePath:   fp,
		fileTag:    ftag,
		resultName: resName,
	})
}

func (a *localPromptAcc) recordToolOutput(explicitName string, tokens int) {
	var tc pendingToolCall
	if len(a.pendingTools) > 0 {
		tc = a.pendingTools[0]
		a.pendingTools = a.pendingTools[1:]
	} else {
		name := explicitName
		if name == "" {
			name = "tool"
		}
		tc = pendingToolCall{resultName: name}
	}
	if tokens <= 0 {
		tokens = 1
	}
	if tc.filePath != "" {
		key := tc.fileTag + "\x00" + tc.filePath
		prev := a.files[key]
		prev.Path = tc.filePath
		prev.Tag = tc.fileTag
		prev.Tokens += tokens
		a.files[key] = prev
		return
	}
	name := tc.resultName
	if explicitName != "" && (name == "" || name == "tool") {
		name = explicitName
	}
	if name == "" {
		name = "tool"
	}
	prev := a.results[name]
	prev.Name = name
	prev.Count++
	prev.Tokens += tokens
	a.results[name] = prev
}

func (a *localPromptAcc) addInlineImage(name string) {
	key := "image\x00" + name
	prev := a.files[key]
	prev.Path = name
	prev.Tag = "image"
	prev.Tokens += estImageTokens
	a.files[key] = prev
}

func (a *localPromptAcc) onCompactionSummary(summary string) {
	a.files = map[string]LocalFileItem{}
	a.results = map[string]LocalResultItem{}
	a.turns = nil
	a.pendingTools = nil
	a.userTurn = 0
	for k := range a.memory {
		if strings.HasPrefix(k, "memory\x00") || strings.HasPrefix(k, "reminder\x00") {
			delete(a.memory, k)
		}
	}
	if tok := estPromptTokens(summary); tok > 0 {
		a.memory["memory\x00context_summary"] = LocalMemoryItem{
			Name:   "context_summary",
			Tag:    "memory",
			Tokens: tok,
		}
	}
}

func (a *localPromptAcc) addMemoryItem(name, tag string, tokens int) {
	if tokens <= 0 || name == "" {
		return
	}
	k := tag + "\x00" + name
	cur := a.memory[k]
	cur.Name = name
	cur.Tag = tag
	cur.Tokens += tokens
	a.memory[k] = cur
}

func (a *localPromptAcc) addContextText(text string) {
	t := strings.TrimSpace(text)
	if t == "" {
		return
	}
	rest := a.splitMemoryAndSkills(t)
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return
	}
	if m := localAgentsFor.FindStringSubmatch(rest); m != nil {
		path := filepath.ToSlash(strings.TrimRight(m[2], "/\\") + "/" + m[1])
		a.addMemoryItem(path, memoryTagFor(path, ""), estPromptTokens(rest))
		return
	}
	if m := localLeadTag.FindStringSubmatch(rest); m != nil {
		tagName := strings.TrimSpace(m[1])
		switch tagName {
		case "system-reminder":
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(rest, "<system-reminder>"), "</system-reminder>"))
			if inner != "" {
				a.addMemoryItem("reminders", "reminder", estPromptTokens(inner))
			}
			return
		case "skills_instructions":
			a.skills += estPromptTokens(rest)
			return
		case "tools", "tool_definitions", "available_tools":
			a.toolDefinitions += estPromptTokens(rest)
			return
		default:
			a.sysItems[tagName] += estPromptTokens(rest)
			return
		}
	}
	a.sysItems["context"] += estPromptTokens(rest)
}

func (a *localPromptAcc) splitMemoryAndSkills(text string) string {
	const skillsHeading = "The following skills are available for use with the Skill tool:"
	if at := strings.Index(text, skillsHeading); at >= 0 {
		body := text[at+len(skillsHeading):]
		items := strings.TrimLeft(body, "\n")
		end := len(text)
		if j := strings.Index(items, "\n\n"); j >= 0 {
			end -= len(items) - j
		}
		a.skills += estPromptTokens(text[at:end])
		text = text[:at] + strings.TrimLeft(text[end:], "\n")
	}

	type sec struct {
		at   int
		path string
		desc string
	}
	var ss []sec
	for _, m := range localContentsOf.FindAllStringSubmatchIndex(text, -1) {
		ss = append(ss, sec{at: m[0], path: text[m[2]:m[3]], desc: text[m[4]:m[5]]})
	}
	for _, m := range localInstructionsFrom.FindAllStringSubmatchIndex(text, -1) {
		ss = append(ss, sec{at: m[0], path: text[m[2]:m[3]]})
	}
	if len(ss) == 0 {
		return text
	}
	slices.SortFunc(ss, func(x, y sec) int { return x.at - y.at })
	var rest strings.Builder
	rest.WriteString(text[:ss[0].at])
	for i, s := range ss {
		end := len(text)
		if i+1 < len(ss) {
			end = ss[i+1].at
		}
		chunk := text[s.at:end]
		if j := strings.Index(chunk, "</system-reminder>"); j >= 0 {
			rest.WriteString(chunk[j:])
			chunk = chunk[:j]
		}
		p := filepath.ToSlash(s.path)
		a.addMemoryItem(p, memoryTagFor(p, s.desc), estPromptTokens(chunk))
	}
	return rest.String()
}

func memoryTagFor(path, desc string) string {
	d := strings.ToLower(desc)
	switch {
	case strings.Contains(d, "user's") || strings.Contains(d, "global"):
		return "user"
	case strings.Contains(d, "local"):
		return "local"
	case strings.Contains(d, "auto-memory") || strings.Contains(d, "memory"):
		return "memory"
	case d != "":
		return "project"
	}
	low := strings.ToLower(path)
	if strings.Contains(low, "/.claude/") || strings.Contains(low, "/.codex/") ||
		strings.Contains(low, "/.gemini/") || strings.Contains(low, "/.config/") {
		return "user"
	}
	return "project"
}

func (a *localPromptAcc) ensureBaseline(totalIn int) {
	if totalIn <= 0 {
		return
	}
	if a.prevTotalIn >= 20_000 && totalIn < a.prevTotalIn*6/10 && a.memory["memory\x00context_summary"].Tokens == 0 {
		var latest *LocalTurnItem
		if len(a.turns) > 0 {
			t := a.turns[len(a.turns)-1]
			latest = &t
		}
		a.files = map[string]LocalFileItem{}
		a.results = map[string]LocalResultItem{}
		a.turns = nil
		if latest != nil {
			a.turns = append(a.turns, *latest)
		}
		if rem := totalIn - (a.sysBase + a.toolsBase + a.visibleTokens()); rem > 800 {
			a.memory["memory\x00context_summary"] = LocalMemoryItem{
				Name:   "context_summary",
				Tag:    "memory",
				Tokens: rem,
			}
		}
	}
	if !a.baselineSet {
		vis := a.visibleTokens()
		if a.toolDefinitions > 0 {
			a.sysBase = max(1, totalIn-vis)
			a.toolsBase = a.toolDefinitions
		} else if totalIn > vis+localMinHiddenDiff {
			hidden := totalIn - vis
			a.sysBase = hidden * 42 / 100
			a.toolsBase = hidden - a.sysBase
		} else {
			a.sysBase = max(1, totalIn*18/100)
			a.toolsBase = max(1, totalIn*22/100)
		}
		a.baselineSet = true
	}
	a.prevTotalIn = totalIn
}

func (a *localPromptAcc) snapshot(totalIn int) *LocalPromptBreakdown {
	a.ensureBaseline(totalIn)
	bd := &LocalPromptBreakdown{
		SysBase:     a.sysBase,
		ToolsBase:   a.toolsBase,
		CalledTools: make(map[string]int, len(a.calledTools)),
		MCPServers:  make(map[string]int, len(a.mcpServers)),
		Skills:      a.skills,
		UserTurns:   a.userTurn,
		Turns:       slices.Clone(a.turns),
	}
	for k, v := range a.calledTools {
		bd.CalledTools[k] = v
	}
	for k, v := range a.mcpServers {
		bd.MCPServers[k] = v
	}
	if len(a.sysItems) > 0 {
		bd.SysItems = make([]LocalMemoryItem, 0, len(a.sysItems))
		for k, v := range a.sysItems {
			bd.SysItems = append(bd.SysItems, LocalMemoryItem{Name: k, Tokens: v})
		}
		sort.Slice(bd.SysItems, func(i, j int) bool {
			if bd.SysItems[i].Tokens != bd.SysItems[j].Tokens {
				return bd.SysItems[i].Tokens > bd.SysItems[j].Tokens
			}
			return bd.SysItems[i].Name < bd.SysItems[j].Name
		})
	}
	if len(a.memory) > 0 {
		bd.Memory = make([]LocalMemoryItem, 0, len(a.memory))
		for _, m := range a.memory {
			bd.Memory = append(bd.Memory, m)
		}
		sort.Slice(bd.Memory, func(i, j int) bool {
			if bd.Memory[i].Tokens != bd.Memory[j].Tokens {
				return bd.Memory[i].Tokens > bd.Memory[j].Tokens
			}
			return bd.Memory[i].Name < bd.Memory[j].Name
		})
	}
	if len(a.files) > 0 {
		bd.Files = make([]LocalFileItem, 0, len(a.files))
		for _, f := range a.files {
			bd.Files = append(bd.Files, f)
		}
		sort.Slice(bd.Files, func(i, j int) bool {
			if bd.Files[i].Tokens != bd.Files[j].Tokens {
				return bd.Files[i].Tokens > bd.Files[j].Tokens
			}
			return bd.Files[i].Path < bd.Files[j].Path
		})
		if len(bd.Files) > localMaxItems {
			bd.Files = bd.Files[:localMaxItems]
		}
	}
	if len(a.results) > 0 {
		bd.Results = make([]LocalResultItem, 0, len(a.results))
		for _, r := range a.results {
			bd.Results = append(bd.Results, r)
		}
		sort.Slice(bd.Results, func(i, j int) bool {
			if bd.Results[i].Tokens != bd.Results[j].Tokens {
				return bd.Results[i].Tokens > bd.Results[j].Tokens
			}
			return bd.Results[i].Name < bd.Results[j].Name
		})
		if len(bd.Results) > localMaxItems {
			bd.Results = bd.Results[:localMaxItems]
		}
	}
	return bd
}

type localBdCacheKey struct {
	path    string
	size    int64
	modNano int64
}

type localBdCached struct {
	key       localBdCacheKey
	snapshots []*localPromptAcc
}

var (
	localBdMu    sync.Mutex
	localBdCache = map[string]localBdCached{}
)

// LocalCallBreakdowns parses the underlying local session transcripts for each
// call (when readable on this host) and returns per-call prompt composition
// breakdowns aligned chronologically. Elements are nil when no transcript exists.
func LocalCallBreakdowns(calls []CallRef) []*LocalPromptBreakdown {
	out := make([]*LocalPromptBreakdown, len(calls))
	if len(calls) == 0 {
		return out
	}

	type group struct {
		agent   string
		session string
		file    string
		idxs    []int
	}
	groups := map[string]*group{}
	var needResolve bool
	for i, c := range calls {
		if c.Session == "" || c.TotalIn <= 0 {
			continue
		}
		k := c.Agent + "\x00" + c.Session + "\x00" + c.File
		g := groups[k]
		if g == nil {
			g = &group{agent: c.Agent, session: c.Session, file: c.File}
			groups[k] = g
		}
		if g.file == "" && c.File != "" {
			g.file = c.File
		}
		if g.file == "" {
			needResolve = true
		}
		g.idxs = append(g.idxs, i)
	}
	if needResolve {
		byExact := map[string]Session{}
		for _, s := range List(0) {
			if s.Path == "" {
				continue
			}
			byExact[s.Agent+"\x00"+s.ID] = s
		}
		for _, g := range groups {
			if g.file != "" {
				continue
			}
			if s, ok := byExact[g.agent+"\x00"+g.session]; ok {
				g.agent = s.Agent
				g.file = s.Path
			}
		}
	}

	for _, g := range groups {
		tAgent := g.agent
		if tAgent == "claude-desktop" {
			tAgent = "claude"
		}
		if g.file == "" || !HasTranscript(tAgent) {
			continue
		}
		snaps := transcriptSnapshotsCached(tAgent, g.session, g.file)
		if len(snaps) == 0 {
			continue
		}
		sort.SliceStable(g.idxs, func(i, j int) bool {
			return calls[g.idxs[i]].Time.Before(calls[g.idxs[j]].Time)
		})

		k := len(g.idxs)
		m := len(snaps)
		state := newLocalPromptAcc()
		var prevSnap *localPromptAcc
		for j, callIdx := range g.idxs {
			snapIdx := max(0, min(m-1, m-k+j))
			snap := snaps[snapIdx]
			if prevSnap == nil {
				state = snap.cloneRaw()
			} else {
				cur := snap.cloneRaw()
				cur.baselineSet = state.baselineSet
				cur.sysBase = state.sysBase
				cur.toolsBase = state.toolsBase
				cur.prevTotalIn = state.prevTotalIn
				state = cur
			}
			prevSnap = snap
			out[callIdx] = state.snapshot(calls[callIdx].TotalIn)
		}
	}
	return out
}

func transcriptSnapshotsCached(agent, sessionID, path string) []*localPromptAcc {
	changed := path
	if agent == "antigravity" {
		changed = antigravityTranscriptFile(path)
	}
	fi, err := os.Stat(changed)
	if err != nil {
		return nil
	}
	key := localBdCacheKey{
		path:    changed + "\x00" + agent + "\x00" + sessionID,
		size:    fi.Size(),
		modNano: fi.ModTime().UnixNano(),
	}
	localBdMu.Lock()
	cached, ok := localBdCache[path]
	localBdMu.Unlock()
	if ok && cached.key == key {
		return cached.snapshots
	}

	snaps := extractTranscriptSnapshots(agent, sessionID, path)
	localBdMu.Lock()
	if len(localBdCache) >= 512 {
		clear(localBdCache)
	}
	localBdCache[path] = localBdCached{key: key, snapshots: snaps}
	localBdMu.Unlock()
	return snaps
}

func extractTranscriptSnapshots(agent, sessionID, path string) []*localPromptAcc {
	acc := newLocalPromptAcc()
	var snaps []*localPromptAcc
	inAssistant := false

	s := Session{Agent: agent, ID: sessionID, Path: path}
	err := readTranscript(s, func(_ bool, p Part) bool {
		if len(snaps) >= localMaxSnapshots {
			return false
		}
		switch p.Role {
		case "assistant":
			if !inAssistant {
				snaps = append(snaps, acc.cloneRaw())
				inAssistant = true
			}
			switch p.Kind {
			case "thinking":
				acc.addTurnTokens(estPromptTokens(p.Text))
			case "tool_use":
				acc.recordToolCall(p.Name, []byte(p.Text), estPromptTokens(p.Name)+estPromptTokens(p.Text))
			case "image":
				acc.addInlineImage("assistant-image")
			default:
				acc.addTurnTokens(estPromptTokens(p.Text))
			}
		case "tool":
			inAssistant = false
			toks := estPromptTokens(p.Text)
			if p.Cut > 0 {
				toks += (p.Cut + 3) / 4
			}
			acc.recordToolOutput(p.Name, toks)
		default: // "user" or other input parts
			if p.Kind != "context" {
				// User message or image input marks non-assistant boundary
				if inAssistant {
					inAssistant = false
				}
			}
			switch p.Kind {
			case "context":
				acc.addContextText(p.Text)
			case "image":
				acc.addInlineImage("user-image")
			default:
				acc.startUserTurn(estPromptTokens(p.Text))
			}
		}
		return true
	})
	if err != nil && len(snaps) == 0 {
		return nil
	}
	return snaps
}
