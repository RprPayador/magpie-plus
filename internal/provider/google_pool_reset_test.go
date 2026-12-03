package provider

import (
	"testing"
	"time"
)

func TestGooglePoolInheritResetsNeedsOneMatchingReading(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	other := reset.Add(time.Hour)
	models := []QuotaWindow{
		{Pool: "Gemini", Model: "gemini-4-high", Span: modelSpan, Used: 20, ResetsAt: &reset},
		{Pool: "Gemini", Model: "gemini-4-low", Span: modelSpan, Used: 20.2, ResetsAt: &reset},
	}
	pools := []QuotaWindow{
		{Pool: "Gemini", Span: modelSpan, Used: 20},
		{Pool: "Gemini", Span: 7 * 24 * time.Hour, Used: 30},
		{Pool: "Gemini", Span: modelSpan, Used: 40},
		{Pool: "Claude & GPT", Span: modelSpan, Used: 20},
		{Pool: "Gemini", Span: modelSpan, Used: 20, ResetsAt: &other},
	}
	inheritPoolResets(models, pools)
	if pools[0].ResetsAt == nil || !pools[0].ResetsAt.Equal(reset) || pools[0].ResetSecs <= 0 {
		t.Fatalf("matching pool did not inherit its reset: %+v", pools[0])
	}
	if pools[1].ResetsAt != nil || pools[2].ResetsAt != nil || pools[3].ResetsAt != nil {
		t.Fatalf("unrelated pool inherited a reset: %+v", pools)
	}
	if pools[4].ResetsAt != &other {
		t.Fatalf("known pool reset changed: %+v", pools[4])
	}
}

func TestGooglePoolInheritResetsRejectsConflictingResets(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	other := reset.Add(time.Minute)
	models := []QuotaWindow{
		{Pool: "Gemini", Model: "gemini-4-high", Span: modelSpan, Used: 20, ResetsAt: &reset},
		{Pool: "Gemini", Model: "gemini-4-low", Span: modelSpan, Used: 20, ResetsAt: &other},
	}
	pools := []QuotaWindow{{Pool: "Gemini", Span: modelSpan, Used: 20}}
	inheritPoolResets(models, pools)
	if pools[0].ResetsAt != nil {
		t.Fatalf("conflicting model resets became a pool reset: %v", pools[0].ResetsAt)
	}
}
