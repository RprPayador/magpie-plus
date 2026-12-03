package gui

import (
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
)

func TestContextUsesRouteTitleFallback(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	routes := []gateway.Route{
		{
			ID:      9000000000000001,
			Time:    now.Add(-time.Minute),
			Agent:   "antigravity",
			Session: "conv-title-1",
			Title:   "VPS Sync Check",
			Model:   "gemini-3.8-flash-high",
			Done:    true,
			Status:  200,
			Prompt: &gateway.Prompt{
				Tokens:  12000,
				Window:  1000000,
				Counted: true,
				Parts:   []gateway.PromptPart{{Kind: gateway.PartChat, Tokens: 12000}},
			},
		},
	}
	got := contextOf(routes, 1)
	if len(got.Sessions) != 1 {
		t.Fatalf("sessions=%d, want 1", len(got.Sessions))
	}
	if got.Sessions[0].Title != "VPS Sync Check" {
		t.Fatalf("title=%q, want %q", got.Sessions[0].Title, "VPS Sync Check")
	}
}
