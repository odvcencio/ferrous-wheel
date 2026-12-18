package ferrouswheel

import (
	"testing"
)

func TestIntegrationRattleVerifyModesAndTCB(t *testing.T) {
	fw := `package main

theorem t_ok(x: int) requires x > 0 proves x >= 1 by bounds
fn double(x: int) -> int => x + x
theorem t_bounded(x: int) requires x >= 0 proves double(x) >= 0 by decide

fn addOne(x: int8) -> int8 requires x > 0 ensures result >= 1 {
	return x + 1
}

fn fact(n: int) -> int requires n >= 0 decreases n {
	if n <= 1 {
		return 1
	}
	return n * fact(n - 1)
}
`
	repZ, err := VerifySource([]byte(fw), VerifyOptions{OverflowMode: "unbounded-Z"})
	if err != nil {
		t.Fatalf("VerifySource unbounded-Z: %v", err)
	}
	if repZ.OverflowMode != "unbounded-Z" {
		t.Fatalf("expected unbounded-Z mode, got %q", repZ.OverflowMode)
	}
	if len(repZ.OverflowRisks) == 0 {
		t.Fatalf("expected overflow risk flagged for int8 x + 1")
	}
	if repZ.TCB == nil || repZ.TCB.Summary.Bounded != 1 {
		t.Fatalf("expected TCB report with 1 bounded item, got %+v", repZ.TCB)
	}

	repBV, err := VerifySource([]byte(fw), VerifyOptions{OverflowMode: "bv64", Strict: true})
	if err != nil {
		t.Fatalf("VerifySource bv64: %v", err)
	}
	sawOverflowItem := false
	for _, it := range repBV.Items {
		if it.Kind == "overflow" && it.Status == ProofBounded {
			sawOverflowItem = true
		}
	}
	if !sawOverflowItem {
		t.Fatalf("expected overflow ProofItem in bv64 mode:\n%s", repBV.FormatSummary())
	}

	repChecked, err := VerifySource([]byte(fw), VerifyOptions{OverflowMode: "checked"})
	if err != nil {
		t.Fatalf("VerifySource checked: %v", err)
	}
	if !repChecked.HasFailures() {
		t.Fatalf("expected checked mode to fail on concrete int8 overflow:\n%s", repChecked.FormatSummary())
	}

	arts, err := ExportAllProofArtifacts([]byte(fw), DefaultProofExportOptions())
	if err != nil || len(arts) < 3 {
		t.Fatalf("expected >= 3 exported proof artifacts, got %d err=%v", len(arts), err)
	}
}
