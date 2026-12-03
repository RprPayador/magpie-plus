package sessions

import "testing"

func TestLocalPromptTracksToolsAndCompaction(t *testing.T) {
	acc := newLocalPromptAcc()
	acc.addContextText("<tool_definitions>Read a file at a path</tool_definitions>")
	acc.addContextText("<system-reminder>Use the project conventions.</system-reminder>")
	acc.startUserTurn(25)
	acc.recordToolCall("read_file", []byte(`{"AbsolutePath":"/work/readme.md"}`), 10)
	acc.recordToolOutput("read_file", 300)
	acc.recordToolCall("call_mcp_tool", []byte(`{"ServerName":"magpie-memory","ToolName":"memory_search"}`), 8)
	acc.recordToolOutput("call_mcp_tool", 120)
	acc.addInlineImage("diagram.png")
	before := acc.snapshot(24_000)
	if before.UserTurns != 1 || len(before.Memory) != 1 || len(before.Files) != 2 ||
		before.MCPServers["magpie-memory"] != 1 || len(before.Results) != 1 || before.ToolsBase <= 0 {
		t.Fatalf("missing local prompt contributions: %+v", before)
	}
	acc.onCompactionSummary("The earlier turn explored the project conventions.")
	acc.startUserTurn(30)
	after := acc.snapshot(12_000)
	if len(after.Files) != 0 || len(after.Results) != 0 || len(after.Turns) != 1 || after.UserTurns != 1 {
		t.Fatalf("incorrect state after compaction: %+v", after)
	}
}
