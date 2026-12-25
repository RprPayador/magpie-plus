package main

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestFamilyUsagePluginFrontendNodeSuite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node executable not found in PATH; skipping community plugin frontend JS tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--test", "panel.logic.test.cjs")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("panel.logic.test.cjs failed: %v\n%s", err, output)
	}
}
