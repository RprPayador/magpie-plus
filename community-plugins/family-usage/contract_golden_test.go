package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadContractGolden(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "internal", "family", "testdata", "contract", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	return data
}

func strictDecodeContract(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing JSON content")
	}
	return nil
}

func injectContractUnknownFields(t *testing.T, raw []byte) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	doc["futureTopLevelField"] = "v99"
	if pools, ok := doc["pools"].([]any); ok {
		for _, p := range pools {
			if pm, ok := p.(map[string]any); ok {
				pm["futurePoolField"] = 123
			}
		}
	}
	if members, ok := doc["members"].([]any); ok {
		for _, m := range members {
			if mm, ok := m.(map[string]any); ok {
				mm["futureMemberField"] = true
				if usage, ok := mm["usage"].([]any); ok {
					for _, u := range usage {
						if um, ok := u.(map[string]any); ok {
							um["futureUsageField"] = []string{"a", "b"}
						}
					}
				}
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCommunityPluginContractGoldenMatrix(t *testing.T) {
	// Guard against misplaced ghost fields on memberLimit and familyReport.
	limitType := reflect.TypeOf(memberLimit{})
	for _, ghost := range []string{"EstimateBasis", "EstimateBias", "EstimateNote"} {
		if _, found := limitType.FieldByName(ghost); found {
			t.Fatalf("memberLimit must not define misplaced ghost field %s", ghost)
		}
	}
	if _, found := reflect.TypeOf(familyReport{}).FieldByName("AutoUpgrade"); found {
		t.Fatal("familyReport must not define ghost field AutoUpgrade")
	}

	// Redeem fixtures: strict + permissive decode.
	for _, name := range []string{"redeem_history_off.golden.json", "redeem_history_allow.golden.json"} {
		t.Run(name, func(t *testing.T) {
			raw := loadContractGolden(t, name)
			var strictGot redemption
			if err := strictDecodeContract(raw, &strictGot); err != nil {
				t.Fatalf("strict decode %s failed: %v", name, err)
			}
			var permissiveGot redemption
			if !decodeResponse(injectContractUnknownFields(t, raw), &permissiveGot) {
				t.Fatalf("permissive decode %s failed", name)
			}
			if permissiveGot != strictGot {
				t.Fatalf("permissive decode mismatch for %s: got %+v want %+v", name, permissiveGot, strictGot)
			}
			if strings.Contains(name, "allow") && strictGot.Permit.HistoryFrom == 0 {
				t.Fatalf("expected non-zero historyFrom in %s", name)
			}
			if strings.Contains(name, "off") && strictGot.Permit.HistoryFrom != 0 {
				t.Fatalf("expected zero historyFrom in %s, got %d", name, strictGot.Permit.HistoryFrom)
			}
		})
	}

	// Report fixtures that do NOT carry deviceCount (community plugin does not request Devices header)
	// MUST pass strict decode; fixtures WITH deviceCount MUST pass permissive decode.
	strictReportFixtures := []string{
		"report_legacy_base.golden.json",
		"report_limits_only.golden.json",
		"report_devices_without_metrics.golden.json",
		"report_presence_without_metrics.golden.json",
		"report_metrics1_only.golden.json",
		"report_metrics1_limits1.golden.json",
		"report_metrics1_estimate_meta.golden.json",
		"report_metrics1_presence1.golden.json",
	}
	for _, name := range strictReportFixtures {
		t.Run(name, func(t *testing.T) {
			raw := loadContractGolden(t, name)
			var strictGot familyReport
			if err := strictDecodeContract(raw, &strictGot); err != nil {
				t.Fatalf("strict decode %s failed: %v", name, err)
			}
			var permissiveGot familyReport
			if !decodeResponse(injectContractUnknownFields(t, raw), &permissiveGot) {
				t.Fatalf("permissive decode %s failed", name)
			}
			if permissiveGot.Group != strictGot.Group || len(permissiveGot.Pools) != len(strictGot.Pools) || len(permissiveGot.Members) != len(strictGot.Members) {
				t.Fatalf("permissive decode lost known fields for %s", name)
			}
			if name == "report_presence_without_metrics.golden.json" {
				for i, m := range strictGot.Members {
					if m.Online != nil || m.LastSeen != 0 || m.ClientState != "" {
						t.Fatalf("member[%d] leaked presence without Metrics in %s: %+v", i, name, m)
					}
				}
			}
			if name == "report_metrics1_presence1.golden.json" {
				if len(strictGot.Members) < 3 {
					t.Fatalf("expected at least 3 members in %s, got %d", name, len(strictGot.Members))
				}
				for i, m := range strictGot.Members {
					if m.Online == nil || m.ClientState == "" {
						t.Fatalf("expected populated online/clientState on member[%d] in %s, got %+v", i, name, m)
					}
					pm := permissiveGot.Members[i]
					if pm.Online == nil || *pm.Online != *m.Online || pm.LastSeen != m.LastSeen || pm.ClientState != m.ClientState {
						t.Fatalf("permissive decode lost presence fields on member[%d] in %s: got %+v want %+v", i, name, pm, m)
					}
				}
				if !*strictGot.Members[0].Online || strictGot.Members[0].LastSeen == 0 || strictGot.Members[0].ClientState != "online" {
					t.Fatalf("expected owner member online with non-zero lastSeen in %s, got %+v", name, strictGot.Members[0])
				}
				if *strictGot.Members[1].Online || strictGot.Members[1].ClientState != "offline" {
					t.Fatalf("expected preOnly member offline in %s, got %+v", name, strictGot.Members[1])
				}
				if *strictGot.Members[2].Online || strictGot.Members[2].ClientState != "uninstalled" {
					t.Fatalf("expected viewOnly member uninstalled in %s, got %+v", name, strictGot.Members[2])
				}
			}
		})
	}

	// Report fixtures with Devices=1 / Metrics=2 / Early-Reset=1: verify permissive decode preserves all known fields including all 10 early-reset fields.
	for _, name := range []string{
		"report_metrics1_devices1.golden.json",
		"report_metrics2.golden.json",
		"report_full_early_reset.golden.json",
	} {
		t.Run(name, func(t *testing.T) {
			raw := loadContractGolden(t, name)
			var got familyReport
			if !decodeResponse(injectContractUnknownFields(t, raw), &got) {
				t.Fatalf("permissive decode %s failed", name)
			}
			if got.Group != "Contract-Family" || len(got.Pools) != 1 || len(got.Members) == 0 {
				t.Fatalf("unexpected decoded report for %s: %+v", name, got)
			}
			if name == "report_full_early_reset.golden.json" {
				p := got.Pools[0]
				if p.CycleStart == 0 || p.EarlyResetCount == 0 || p.EarlyResetAt == 0 || len(p.EarlyResets) == 0 ||
					len(p.CycleObservations) == 0 || len(p.CycleUsageTimeline) == 0 {
					t.Fatalf("pool early-reset fields missing in %s: %+v", name, p)
				}
				u := got.Members[0].Usage[0]
				if u.PreReset == nil || u.PreResetTokens == 0 || len(u.CycleTimeline) == 0 {
					t.Fatalf("member early-reset fields missing in %s: %+v", name, u)
				}
			}
		})
	}

	// Policy fixtures: strict + permissive decode.
	for _, name := range []string{
		"policy_legacy_base.golden.json",
		"policy_manual_upgrade.golden.json",
		"policy_manual_upgrade_target.golden.json",
	} {
		t.Run(name, func(t *testing.T) {
			raw := loadContractGolden(t, name)
			var strictGot clientPolicy
			if err := strictDecodeContract(raw, &strictGot); err != nil {
				t.Fatalf("strict decode %s failed: %v", name, err)
			}
			var permissiveGot clientPolicy
			if !decodeResponse(injectContractUnknownFields(t, raw), &permissiveGot) {
				t.Fatalf("permissive decode %s failed", name)
			}
			if permissiveGot.IntervalSeconds != strictGot.IntervalSeconds ||
				permissiveGot.ManualTarget != strictGot.ManualTarget ||
				permissiveGot.TargetVersion != strictGot.TargetVersion {
				t.Fatalf("permissive decode mismatch for %s", name)
			}
		})
	}
}
