package main

import (
	"testing"

	"github.com/ranklancer/bulwark/internal/scanner"
	"github.com/ranklancer/bulwark/pkg/types"
)

// A SAFE update on a container with unusable bulwark.* labels must never be
// auto-applied.
func TestEligibleForApply_LabelProblemsHold(t *testing.T) {
	r := scanner.Result{Assessment: &types.RiskAssessment{Level: types.RiskSafe}}
	if !eligibleForApply(r, nil) {
		t.Fatal("baseline SAFE result should be eligible")
	}
	r.LabelProblems = []string{"bulwark.typo is not a recognized label"}
	if eligibleForApply(r, nil) {
		t.Fatal("container with label problems must be held")
	}
}
