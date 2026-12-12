package updater

import (
	"context"
	"errors"
	"fmt"

	"github.com/ranklancer/bulwark/internal/docker"
	"github.com/ranklancer/bulwark/internal/snapshot/detect"
)

// containerLister is the optional read capability auto-inference needs to
// see which other running containers bind into the same dataset. The real
// *docker.Client provides it; a DockerClient without it makes
// auto-inference refuse (fail closed).
type containerLister interface {
	ListContainers(ctx context.Context, all bool) ([]docker.Container, error)
}

// inferSnapshotTarget resolves the snapshot target for a container that
// opted into bulwark.snapshot.auto. It refuses (returns an error) when:
// no mount table is wired, the container has no bind on a
// snapshot-capable filesystem, the other running containers cannot be
// listed or inspected, or another running container binds into the same
// dataset or subvolume (a restore would revert that container's data
// while it runs). Every refusal aborts the update before any mutation;
// the caller never silently proceeds without the snapshot it was asked
// to take.
func (u *Updater) inferSnapshotTarget(ctx context.Context, insp *docker.ContainerInspect) (string, error) {
	if u.MountTable == nil {
		return "", errors.New("no host mount table available")
	}
	// Auto-infer maps binds to ZFS datasets or Btrfs subvolumes; any
	// other backend (restic, proxmox) would be handed a target it cannot
	// use, so it is refused rather than guessed.
	fsType := u.Snapshots.Name()
	if fsType != "zfs" && fsType != "btrfs" {
		return "", fmt.Errorf("the %s backend does not support auto-inferred targets; set an explicit target", fsType)
	}
	// Reload so a dataset created since startup is seen.
	tbl, err := u.MountTable.Fresh(ctx)
	if err != nil {
		return "", fmt.Errorf("reload host mount table: %w", err)
	}
	self, err := detect.ParseHostConfigBinds(insp.HostConfig)
	if err != nil {
		return "", fmt.Errorf("parse binds: %w", err)
	}
	lister, ok := u.Docker.(containerLister)
	if !ok {
		return "", errors.New("docker client cannot list containers to check for a shared dataset")
	}
	running, err := lister.ListContainers(ctx, false)
	if err != nil {
		return "", fmt.Errorf("list running containers: %w", err)
	}
	others := make(map[string][]detect.BindMount, len(running))
	for _, c := range running {
		if c.ID == insp.ID {
			continue
		}
		ci, err := u.Docker.InspectContainer(ctx, c.ID)
		if err != nil {
			return "", fmt.Errorf("inspect %s: %w", c.Name, err)
		}
		if ci == nil {
			return "", fmt.Errorf("inspect %s: no result", c.Name)
		}
		binds, err := detect.ParseHostConfigBinds(ci.HostConfig)
		if err != nil {
			return "", fmt.Errorf("parse binds of %s: %w", c.Name, err)
		}
		others[c.Name] = binds
	}
	return detect.ResolveTarget(self, others, tbl, fsType)
}
