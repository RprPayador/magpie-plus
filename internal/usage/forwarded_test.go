package usage

import (
	"testing"
	"time"
)

func TestForwardedPairingMatchesProtocolTranslatedResponseIDs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	now := time.Now()
	at := now.Add(-2 * time.Minute)
	const originComputer = "a1b2c3d4e5f60708"
	const originName = "laptop-workstation"
	const sessionID = "632c67de-b20e-405c-825f-40e4f26d09cd"

	// Reproduces the 2026-12-06 Claude Code -> remote-magpie -> trae-cn/minimax-m4
	// duplicate rows (missing ForwardID on origin after keepAlive + translated
	// Anthropic msg_* vs OpenAI chatcmpl-*/bare IDs) and Codex resp_chatcmpl-*
	// vs chatcmpl-*.
	type pairFixture struct {
		servingResp string
		originResp  string
		agent       string
		in, out     int
		cacheRead   int
		offset      time.Duration
		routeID     int64
	}
	fixtures := []pairFixture{
		{servingResp: "chatcmpl-b6268763c03102887cb93762", originResp: "msg_b6268763c03102887cb93762", agent: "claude", in: 184238, out: 14197, offset: 0, routeID: 1796498652279},
		{servingResp: "3c329d3fecf322c38935601f", originResp: "msg_3c329d3fecf322c38935601f", agent: "claude", in: 181070, out: 9077, offset: 15 * time.Second, routeID: 1796498652277},
		{servingResp: "chatcmpl-fc9ed2802690572762a7a0c2", originResp: "msg_fc9ed2802690572762a7a0c2", agent: "claude", in: 0, out: 100, cacheRead: 180769, offset: 25 * time.Second, routeID: 1796498652275},
		{servingResp: "chatcmpl-85427e32d36b232425d1771a", originResp: "msg_85427e32d36b232425d1771a", agent: "claude", in: 180473, out: 50, offset: 35 * time.Second, routeID: 1796498652274},
		{servingResp: "chatcmpl-fe968e6134c14bef9f24a9a01f5c1620", originResp: "resp_chatcmpl-fe968e6134c14bef9f24a9a01f5c1620", agent: "codex", in: 1200, out: 80, offset: 45 * time.Second, routeID: 1796498652300},
		{servingResp: "resp_01abc999", originResp: "msg_resp_01abc999", agent: "claude", in: 500, out: 20, offset: 50 * time.Second, routeID: 1796498652301},
		{servingResp: "resp_02def888", originResp: "chatcmpl-resp_02def888", agent: "pi", in: 600, out: 30, offset: 55 * time.Second, routeID: 1796498652302},
	}

	var gwRecs []Record
	var others []SharedCall
	gwChunk := &rowChunk{serial: nextChunkSerial()}
	otherChunk := &rowChunk{serial: nextChunkSerial(), Computer: originComputer}
	wantIn := 0
	for i, fx := range fixtures {
		t0 := at.Add(fx.offset)
		serving := Record{
			RouteID:       900000 + int64(i),
			ForwardID:     "900000" + string(rune('0'+i)),
			Time:          t0.Add(5 * time.Second),
			Agent:         fx.agent,
			Via:           originName,
			ViaComputer:   originComputer,
			CallerKeyID:   "main-client-id",
			CallerKeyName: "main-client",
			Provider:      "trae-cn",
			Upstream:      "trae-cn",
			Model:         "minimax-m4",
			Requested:     "trae-cn/minimax-m4",
			Input:         fx.in,
			Output:        fx.out,
			CacheRead:     fx.cacheRead,
			Status:        200,
			ResponseID:    fx.servingResp,
			Session:       sessionID,
		}
		origin := Record{
			RouteID:    fx.routeID,
			Time:       t0,
			Agent:      fx.agent,
			Provider:   "remote-magpie",
			Model:      "trae-cn/minimax-m4",
			Requested:  "remote-magpie/trae-cn/minimax-m4",
			Input:      fx.in,
			Output:     fx.out,
			CacheRead:  fx.cacheRead,
			Status:     200,
			ResponseID: fx.originResp,
			Session:    sessionID,
			Computer:   originComputer,
		}
		gwRecs = append(gwRecs, serving)
		others = append(others, SharedCall{Record: origin})
		gwChunk.add(Row{Record: serving}, "", int64(i), false)
		otherChunk.add(Row{Record: origin}, "", int64(i), false)
		wantIn += fx.in
	}

	page := buildRequestBlocks(All, Filter{}, 0, 50, now, []*rowChunk{gwChunk.pack()}, nil, []*rowChunk{otherChunk.pack()}, nil)
	if page.Total != len(fixtures) || page.Sum.Calls != len(fixtures) || page.Sum.Input != wantIn {
		t.Fatalf("request page double-counted translated forwarded calls: total=%d calls=%d input=%d (want %d calls, %d input)",
			page.Total, page.Sum.Calls, page.Sum.Input, len(fixtures), wantIn)
	}
	for _, r := range page.Rows {
		if r.Provider != "trae-cn" || r.CallerKeyName != "main-client" {
			t.Fatalf("expected serving gateway rich row, got provider=%q key=%q resp=%q", r.Provider, r.CallerKeyName, r.ResponseID)
		}
	}

	// Filtering by origin provider ("remote-magpie") or origin computer still finds the paired rows once.
	filtered := buildRequestBlocks(All, Filter{Provider: "remote-magpie", Computer: originComputer}, 0, 50, now, []*rowChunk{gwChunk.pack()}, nil, []*rowChunk{otherChunk.pack()}, nil)
	if filtered.Total != len(fixtures) || filtered.Sum.Calls != len(fixtures) || filtered.Sum.Input != wantIn {
		t.Fatalf("filtered request page count=%d calls=%d input=%d (want %d, %d)", filtered.Total, filtered.Sum.Calls, filtered.Sum.Input, len(fixtures), wantIn)
	}

	// Ledger path must match RequestPage identically.
	rows, sum, _, _ := ledgerWithShared(time.Time{}, time.Time{}, Filter{}, gwRecs, nil, others)
	if len(rows) != len(fixtures) || sum.Calls != len(fixtures) || sum.Input != wantIn {
		t.Fatalf("ledger double-counted translated forwarded calls: rows=%d calls=%d input=%d (want %d, %d)",
			len(rows), sum.Calls, sum.Input, len(fixtures), wantIn)
	}
}

func TestForwardedPairingPreservesIndependentCallsRetriesAndEdgeIDs(t *testing.T) {
	at := time.Now()
	const comp = "a1b2c3d4e5f60708"
	const session = "632c67de-b20e-405c-825f-40e4f26d09cd"

	run := func(localRows, sharedRows []Row) map[int]int {
		readLocal := func(fn func(int, Row)) {
			for i, r := range localRows {
				fn(i, r)
			}
		}
		readShared := func(want func(string, string, string) bool, fn func(int, Row)) {
			for i, r := range sharedRows {
				if want(forwardedComputer(r.Computer, r.shardOwner), r.ResponseID, r.ForwardID) {
					fn(i, r)
				}
			}
		}
		return forwardedPairs(readLocal, readShared, map[string]string{comp: "workstation"})
	}

	// 1. Two independent retries / sequential turns in the same session, 5s apart, distinct ResponseIDs -> never cross-pair.
	pairs := run(
		[]Row{
			{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "101", ResponseID: "chatcmpl-turn1", Session: session, Status: 200}},
			{Record: Record{Time: at.Add(5 * time.Second), Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "102", ResponseID: "chatcmpl-turn2", Session: session, Status: 200}},
		},
		[]Row{
			{Record: Record{Time: at.Add(-2 * time.Second), Agent: "claude", Computer: comp, ResponseID: "msg_turn1", Session: session, Status: 200}},
			{Record: Record{Time: at.Add(3 * time.Second), Agent: "claude", Computer: comp, ResponseID: "msg_turn2", Session: session, Status: 200}},
		},
	)
	if len(pairs) != 2 || pairs[0] != 0 || pairs[1] != 1 {
		t.Fatalf("sequential turns mis-paired: %v", pairs)
	}

	// 2. Retry with a distinct response_id where only one side is present -> never merged with an unrelated call.
	pairs = run(
		[]Row{{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "201", ResponseID: "chatcmpl-retry-a", Session: session, Status: 200}}},
		[]Row{{Record: Record{Time: at.Add(2 * time.Second), Agent: "claude", Computer: comp, ResponseID: "msg_retry-b", Session: session, Status: 200}}},
	)
	if len(pairs) != 0 {
		t.Fatalf("distinct retries merged: %v", pairs)
	}

	// 3. Handed-on failed try must never be paired/suppressed.
	pairs = run(
		[]Row{{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "301", ResponseID: "chatcmpl-same", HandedOn: true, Status: 502}}},
		[]Row{{Record: Record{Time: at, Agent: "claude", Computer: comp, ResponseID: "msg_same", Status: 502}}},
	)
	if len(pairs) != 0 {
		t.Fatalf("handed-on try merged: %v", pairs)
	}

	// 4. Both sides carry distinct non-empty ForwardIDs -> never merged even if response IDs match.
	pairs = run(
		[]Row{{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "401", ResponseID: "chatcmpl-dup", Status: 200}}},
		[]Row{{Record: Record{Time: at, Agent: "claude", Computer: comp, ForwardID: "402", ResponseID: "msg_dup", Status: 200}}},
	)
	if len(pairs) != 0 {
		t.Fatalf("distinct ForwardIDs merged: %v", pairs)
	}

	// 5. Ambiguous duplicate response IDs (two shared rows with same canonical ID) -> left independent.
	pairs = run(
		[]Row{{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "501", ResponseID: "chatcmpl-const", Status: 200}}},
		[]Row{
			{Record: Record{Time: at, Agent: "claude", Computer: comp, ResponseID: "msg_const", Status: 200}},
			{Record: Record{Time: at.Add(time.Second), Agent: "claude", Computer: comp, ResponseID: "msg_const", Status: 200}},
		},
	)
	if len(pairs) != 0 {
		t.Fatalf("ambiguous response IDs merged: %v", pairs)
	}

	// 6. Prefix-only IDs must not collapse to empty or cross-match each other.
	pairs = run(
		[]Row{{Record: Record{Time: at, Agent: "claude", Via: "workstation", ViaComputer: comp, ForwardID: "601", ResponseID: "chatcmpl-", Status: 200}}},
		[]Row{{Record: Record{Time: at, Agent: "claude", Computer: comp, ResponseID: "msg_", Status: 200}}},
	)
	if len(pairs) != 0 {
		t.Fatalf("prefix-only IDs merged: %v", pairs)
	}
}
