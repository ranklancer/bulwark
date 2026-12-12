package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/ranklancer/bulwark/internal/api"
	"github.com/ranklancer/bulwark/internal/configstore"
	"github.com/ranklancer/bulwark/internal/docker"
	"github.com/ranklancer/bulwark/internal/scanner"
	"github.com/ranklancer/bulwark/internal/snapshot"
	"github.com/ranklancer/bulwark/internal/snapshot/detect"
	"github.com/ranklancer/bulwark/internal/store"
	"github.com/ranklancer/bulwark/internal/updater"
	"github.com/ranklancer/bulwark/pkg/types"
)

func holdFixture(labels map[string]string) ([]scanner.Result, *stubUpdaterDocker) {
	results := []scanner.Result{{
		Container: docker.Container{
			ID:     "sonarr-id",
			Name:   "sonarr",
			Image:  "lscr.io/linuxserver/sonarr:4.0.10",
			Labels: labels,
		},
		LocalDigest:    "sha256:old",
		RegistryDigest: "sha256:new",
		Assessment:     &types.RiskAssessment{Level: types.RiskSafe},
	}}
	stub := &stubUpdaterDocker{
		startupHealth: docker.HealthHealthy,
		containers: map[string]*docker.ContainerInspect{
			"sonarr-id": sampleUpdaterInspect("sonarr-id", "sonarr", "lscr.io/linuxserver/sonarr:4.0.10"),
		},
	}
	return results, stub
}

func assertSnapshotHold(t *testing.T, st *store.Store, out map[string]applyOutcome, stub *stubUpdaterDocker, wantReason string) {
	t.Helper()
	oc, ok := out["sonarr"]
	if !ok || !oc.Blocked || oc.Success {
		t.Fatalf("expected a Blocked outcome, got %+v", out)
	}
	// The notification must say why it was held, not blame the trust gate.
	if !strings.HasPrefix(oc.HoldReason, "snapshot hold: ") || !strings.Contains(oc.HoldReason, wantReason) {
		t.Fatalf("HoldReason = %q, want the snapshot hold detail containing %q", oc.HoldReason, wantReason)
	}
	if len(stub.pullOrder) != 0 {
		t.Fatalf("a held container must not be pulled, pullOrder=%v", stub.pullOrder)
	}
	events, err := st.ReadAudit(10)
	if err != nil {
		t.Fatalf("ReadAudit: %v", err)
	}
	for _, e := range events {
		if e.Action == store.ActionApplyBlocked && strings.HasPrefix(e.Detail, "snapshot hold: ") && strings.Contains(e.Detail, wantReason) {
			return
		}
	}
	t.Fatalf("no apply.blocked audit starting with %q containing %q: %+v", "snapshot hold: ", wantReason, events)
}

func TestApplyEligibleUpdates_SnapshotHold(t *testing.T) {
	fr := snapshot.NewFakeRunner()
	backend := snapshot.NewZFS(fr)
	cases := []struct {
		name   string
		labels map[string]string
		snaps  snapshot.Backend
		mt     *detect.MountTable
		reason string
		advice string
	}{
		{"auto no matching bind", map[string]string{"bulwark.snapshot.auto": "true"}, backend, &detect.MountTable{}, "no bind mount lives on a snapshot-capable filesystem", "set bulwark.snapshot.dataset explicitly or bulwark.snapshot.auto=false"},
		{"auto nil mount table", map[string]string{"bulwark.snapshot.auto": "true"}, backend, nil, "mount table is unavailable", "set bulwark.snapshot.dataset explicitly or bulwark.snapshot.auto=false"},
		{"dataset but no backend", map[string]string{"bulwark.snapshot.dataset": "tank/sonarr"}, nil, nil, "no snapshot backend is active", "remove or fix the bulwark.snapshot.dataset label"},
		{"auto but no backend", map[string]string{"bulwark.snapshot.auto": "true"}, nil, &detect.MountTable{}, "no snapshot backend is active", "set bulwark.snapshot.dataset explicitly or bulwark.snapshot.auto=false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			results, stub := holdFixture(tc.labels)
			upd := &updater.Updater{Docker: stub, Snapshots: tc.snaps, MountTable: tc.mt, Logger: slog.Default()}
			pinResults(t, st, results) // U10e: pinned and scanned, so eligible
			out := applyEligibleUpdates(context.Background(), results, upd, st, nil, slog.Default(), scanGate(), api.NewMetrics(), nil)
			assertSnapshotHold(t, st, out, stub, tc.reason)
			if !strings.Contains(strings.Join(auditDetails(t, st), "\n"), tc.advice) {
				t.Errorf("hold reason should carry advice %q, got %v", tc.advice, auditDetails(t, st))
			}
		})
	}
}

func auditDetails(t *testing.T, st *store.Store) []string {
	t.Helper()
	events, err := st.ReadAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	var d []string
	for _, e := range events {
		d = append(d, e.Detail)
	}
	return d
}

func TestApplyEligibleUpdates_SnapshotAutoResolvedPassesExplicitTarget(t *testing.T) {
	prev := inferSnapshotTargetFromBinds
	inferSnapshotTargetFromBinds = func([]detect.BindMount, *detect.MountTable) (string, bool) {
		return "tank/appdata", true
	}
	t.Cleanup(func() { inferSnapshotTargetFromBinds = prev })

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	results, stub := holdFixture(map[string]string{"bulwark.snapshot.auto": "true"})
	fr := snapshot.NewFakeRunner()
	upd := &updater.Updater{Docker: stub, Snapshots: snapshot.NewZFS(fr), MountTable: &detect.MountTable{}, Logger: slog.Default()}
	pinResults(t, st, results) // U10e: pinned and scanned, so eligible
	out := applyEligibleUpdates(context.Background(), results, upd, st, nil, slog.Default(), scanGate(), api.NewMetrics(), nil)
	if oc := out["sonarr"]; !oc.Success || oc.Blocked {
		t.Fatalf("resolved auto target must apply, got %+v", oc)
	}
	found := false
	for _, c := range fr.Calls() {
		if strings.HasPrefix(c, "zfs snapshot tank/appdata@bulwark-sonarr-") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a zfs snapshot of the inferred dataset, calls=%v", fr.Calls())
	}
}

func TestApplyEligibleUpdates_NoSnapshotLabelsAppliesNormally(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	results, stub := holdFixture(map[string]string{})
	upd := &updater.Updater{Docker: stub, Logger: slog.Default()}
	pinResults(t, st, results) // U10e: pinned and scanned, so eligible
	out := applyEligibleUpdates(context.Background(), results, upd, st, nil, slog.Default(), scanGate(), api.NewMetrics(), nil)
	if oc := out["sonarr"]; !oc.Success || oc.Blocked {
		t.Fatalf("no snapshot request must apply normally, got %+v", oc)
	}
}

func TestSnapshotAdvice_FollowsPlanReason(t *testing.T) {
	cases := map[string]string{
		"label-dataset":    "remove or fix the bulwark.snapshot.dataset label",
		"label-auto":       "set bulwark.snapshot.dataset explicitly or bulwark.snapshot.auto=false",
		"override-dataset": "change the container's snapshot setting in the dashboard",
		"override-auto":    "change the container's snapshot setting in the dashboard",
	}
	for reason, want := range cases {
		if got := snapshotAdvice(reason); got != want {
			t.Errorf("snapshotAdvice(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestResolveSnapshotTarget_NoBackendHoldNotesRestart(t *testing.T) {
	_, hold := resolveSnapshotTarget(context.Background(), configstore.EffectiveSnapshotPlan{Dataset: "tank/x", Reason: "override-dataset"}, &updater.Updater{}, "id")
	if !strings.Contains(hold, "change the container's snapshot setting in the dashboard") || !strings.Contains(hold, "takes effect on restart") {
		t.Fatalf("unexpected hold: %q", hold)
	}
}

func TestResolveSnapshotTarget_InvalidInferredTargetHolds(t *testing.T) {
	prev := inferSnapshotTargetFromBinds
	inferSnapshotTargetFromBinds = func([]detect.BindMount, *detect.MountTable) (string, bool) {
		return "-oops", true
	}
	t.Cleanup(func() { inferSnapshotTargetFromBinds = prev })

	results, stub := holdFixture(map[string]string{"bulwark.snapshot.auto": "true"})
	upd := &updater.Updater{Docker: stub, Snapshots: snapshot.NewZFS(snapshot.NewFakeRunner()), MountTable: &detect.MountTable{}, Logger: slog.Default()}
	target, hold := resolveSnapshotTarget(context.Background(), configstore.EffectiveSnapshotPlan{Auto: true, Reason: "label-auto"}, upd, results[0].Container.ID)
	if target != "" || !strings.Contains(hold, "unusable target") {
		t.Fatalf("an invalid inferred target must hold, got target=%q hold=%q", target, hold)
	}
}
