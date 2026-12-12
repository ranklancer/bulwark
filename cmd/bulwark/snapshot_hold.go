package main

import (
	"context"
	"fmt"

	"github.com/ranklancer/bulwark/internal/configstore"
	"github.com/ranklancer/bulwark/internal/snapshot/detect"
	"github.com/ranklancer/bulwark/internal/updater"
)

// snapshotAdvice is appended to every hold reason so the operator knows how
// to unblock the container.
const snapshotAdvice = "set bulwark.snapshot.dataset to an explicit target, fix the snapshot backend, or disable the snapshot request (bulwark.snapshot.auto=false)"

// inferSnapshotTargetFromBinds is a test seam over detect.InferTargetFromBinds
// (a MountTable cannot be populated outside package detect).
var inferSnapshotTargetFromBinds = detect.InferTargetFromBinds

// resolveSnapshotTarget turns the effective snapshot plan for one container
// into either an explicit snapshot target or a hold reason. A container that
// asks for a snapshot must never be applied without one: when the request
// cannot be honoured the update is held for operator review (hold != "").
//
//   - plan none            -> no snapshot, proceed (target "", hold "")
//   - snapshot wanted, no backend active -> hold
//   - plan dataset         -> target = dataset
//   - plan auto            -> infer from the container's bind mounts here, in
//     exactly one place; no mount table, an inspect or parse failure, or no
//     matching bind is a hold.
//
// requestedBy describes what asked for the snapshot (the plan reason, e.g.
// "label-auto" or "override-dataset").
func resolveSnapshotTarget(ctx context.Context, plan configstore.EffectiveSnapshotPlan, u *updater.Updater, containerID string) (target, hold string) {
	if plan.Dataset == "" && !plan.Auto {
		return "", ""
	}
	requestedBy := plan.Reason
	if requestedBy == "" {
		requestedBy = "snapshot configuration"
	}
	if u == nil || u.Snapshots == nil {
		return "", fmt.Sprintf("snapshot requested by %s but no snapshot backend is active; %s", requestedBy, snapshotAdvice)
	}
	if plan.Dataset != "" {
		return plan.Dataset, ""
	}
	// Auto-infer.
	if u.MountTable == nil {
		return "", fmt.Sprintf("snapshot auto-infer requested by %s but the host mount table is unavailable; %s", requestedBy, snapshotAdvice)
	}
	if u.Docker == nil {
		return "", fmt.Sprintf("snapshot auto-infer requested by %s but no docker client is available to inspect the container; %s", requestedBy, snapshotAdvice)
	}
	insp, err := u.Docker.InspectContainer(ctx, containerID)
	if err != nil || insp == nil {
		if err == nil {
			err = fmt.Errorf("container not found")
		}
		return "", fmt.Sprintf("snapshot auto-infer requested by %s but inspecting the container failed: %v; %s", requestedBy, err, snapshotAdvice)
	}
	binds, err := detect.ParseHostConfigBinds(insp.HostConfig)
	if err != nil {
		return "", fmt.Sprintf("snapshot auto-infer requested by %s but the container's bind mounts could not be parsed: %v; %s", requestedBy, err, snapshotAdvice)
	}
	t, ok := inferSnapshotTargetFromBinds(binds, u.MountTable)
	if !ok {
		return "", fmt.Sprintf("snapshot auto-infer requested by %s but no bind mount lives on a snapshot-capable filesystem (zfs/btrfs); %s", requestedBy, snapshotAdvice)
	}
	return t, ""
}
