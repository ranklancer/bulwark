package main

import (
	"testing"
	"time"

	"github.com/ranklancer/bulwark/internal/cve"
	"github.com/ranklancer/bulwark/internal/scanner"
	"github.com/ranklancer/bulwark/internal/store"
	"github.com/ranklancer/bulwark/internal/verify"
	"github.com/ranklancer/bulwark/pkg/types"
)

// A pinned (approved) update on a container with unusable bulwark.* labels
// must never be auto-applied.
func TestApplyEligibility_LabelProblemsHold(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := scanner.Result{Assessment: &types.RiskAssessment{Level: types.RiskSafe}, RegistryDigest: "sha256:" + hex64("a")}
	r.Container.Name = "web"
	if err := st.RecordDecision(store.ApprovalRecord{ApprovalKey: store.ApprovalKey{ContainerID: "web", RegistryDigest: r.RegistryDigest}, Decision: store.DecisionApproved, DecidedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if tier, why := applyEligibility(r, st, scanGate()); tier != tierPinned {
		t.Fatalf("baseline approved SAFE result should be pinned, got %v (%s)", tier, why)
	}
	r.LabelProblems = []string{"bulwark.typo is not a recognized label"}
	if tier, _ := applyEligibility(r, st, scanGate()); tier != tierHold {
		t.Fatal("container with label problems must be held")
	}
}

func hex64(c string) string {
	out := ""
	for len(out) < 64 {
		out += c
	}
	return out
}

// pinAll approves (pins) every pending digest the fake registry serves for the
// fake Docker containers, the way a human would with `queue approve`. Under
// decision C an unsigned SAFE update only auto-applies once pinned.
func pinAll(t *testing.T, st *store.Store, fd *fakeDocker, fr *fakeRegistry) {
	t.Helper()
	for _, c := range fd.containers {
		d, ok := fr.digests[c.Image]
		if !ok {
			continue
		}
		if err := st.RecordDecision(store.ApprovalRecord{
			ApprovalKey: store.ApprovalKey{ContainerID: c.Name, RegistryDigest: d},
			Decision:    store.DecisionApproved,
			DecidedAt:   time.Now().UTC().Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// pinResults approves (pins) every scan result's digest, keyed by container
// name like `queue approve` does.
func pinResults(t *testing.T, st *store.Store, results []scanner.Result) {
	t.Helper()
	for _, r := range results {
		if r.RegistryDigest == "" {
			continue // nothing to pin (skipped or unresolved)
		}
		if err := st.RecordDecision(store.ApprovalRecord{
			ApprovalKey: store.ApprovalKey{ContainerID: r.Container.Name, RegistryDigest: r.RegistryDigest},
			Decision:    store.DecisionApproved,
			DecidedAt:   time.Now().UTC().Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// scanGate is a trust gate that runs a blocking vulnerability scan with a
// clean result: the minimum under decision C for anything to auto-apply.
func scanGate() *verify.Gate {
	return &verify.Gate{
		Policy: verify.Policy{Enabled: true, Vuln: verify.VulnPolicy{Mode: verify.ModeBlock, BlockThreshold: cve.SeverityHigh}},
		Vulns:  &faultyVulnSource{},
	}
}
