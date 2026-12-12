package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ranklancer/bulwark/internal/classifier"
	"github.com/ranklancer/bulwark/internal/docker"
	"github.com/ranklancer/bulwark/internal/notifier"
	"github.com/ranklancer/bulwark/internal/scanner"
	"github.com/ranklancer/bulwark/internal/store"
	"github.com/ranklancer/bulwark/internal/updater"
	"github.com/ranklancer/bulwark/pkg/types"
)

// U13: a monitor-only container produces a notification event and the apply
// pipeline (real and dry-run) never touches it, while an unlabelled neighbour
// in the same scan still applies.
func TestMonitorOnly_NotifiesNeverApplies(t *testing.T) {
	fd := &fakeDocker{
		containers: []docker.Container{
			{ID: "m-id", Name: "watched", Image: ltImage, ImageID: ltImageID, Labels: map[string]string{"bulwark.monitor-only": "true"}},
			{ID: "n-id", Name: "normal", Image: ltImage, ImageID: ltImageID},
		},
		images: map[string]*docker.ImageInspect{
			ltImageID: {RepoDigests: []string{"lscr.io/linuxserver/sonarr@sha256:old"}},
		},
	}
	fr := &fakeRegistry{digests: map[string]string{ltImage: "sha256:new"}}
	sc := &scanner.Scanner{Docker: fd, Registry: fr, Classifier: classifier.New(classifier.DefaultConfig())}
	results, err := sc.Scan(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var mon, normal scanner.Result
	for _, r := range results {
		if r.Container.Name == "watched" {
			mon = r
		} else {
			normal = r
		}
	}
	if !mon.MonitorOnly || !mon.HasUpdate() {
		t.Fatalf("monitor-only result: %+v", mon)
	}
	if eligibleForApply(mon, nil) {
		t.Fatal("monitor-only SAFE update must not be eligible")
	}
	if !eligibleForApply(normal, nil) {
		t.Fatal("unlabelled neighbour must stay eligible")
	}
	// Even an explicit approval cannot make a monitor-only container apply.
	mon.Assessment.Level = types.RiskReview
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordDecision(store.ApprovalRecord{
		ApprovalKey: store.ApprovalKey{ContainerID: mon.Container.ID, RegistryDigest: mon.RegistryDigest},
		Decision:    store.DecisionApproved, DecidedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if eligibleForApply(mon, st) {
		t.Fatal("approval must not override monitor-only")
	}

	if got := applyEligibleDryRun([]scanner.Result{mon}, st, slog.Default()); len(got) != 0 {
		t.Fatalf("dry-run must not list monitor-only: %v", got)
	}
	upd := &updater.Updater{Docker: &stubUpdaterDocker{}, HealthTimeout: 50 * time.Millisecond, HealthInterval: time.Millisecond, StartupGrace: time.Millisecond}
	sd := upd.Docker.(*stubUpdaterDocker)
	out := applyEligibleUpdates(context.Background(), []scanner.Result{mon}, upd, st, nil, slog.Default(), nil, nil, nil)
	if _, ok := out["watched"]; ok || atomic.LoadInt32(&sd.pulls) != 0 {
		t.Fatalf("monitor-only must never be applied: %v pulls=%d", out, sd.pulls)
	}

	evs := notifier.EventsFromScan([]scanner.Result{mon}, time.Now())
	if len(evs) != 1 || evs[0].Container != "watched" {
		t.Fatalf("monitor-only must still notify: %+v", evs)
	}
	if evs[0].Action != types.ActionNeedsReview {
		t.Errorf("action = %v", evs[0].Action)
	}
}
