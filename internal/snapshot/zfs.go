package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ZFSBackend implements Backend over the local zfs(8) CLI. Targets are
// dataset names (e.g. "tank/docker/sonarr"); snapshot IDs are the full
// dataset@name reference.
type ZFSBackend struct {
	Runner Runner
	Now    func() time.Time
}

// NewZFS returns a ZFSBackend. Pass nil to use the real ExecRunner.
func NewZFS(r Runner) *ZFSBackend {
	if r == nil {
		r = ExecRunner{}
	}
	return &ZFSBackend{Runner: r, Now: time.Now}
}

func (z *ZFSBackend) Name() string { return "zfs" }

// Available reports whether the zfs binary is present. We don't try to
// query datasets here — that would require root and a real pool. The
// daemon falls back to "no snapshots" with a log warning when this
// returns false.
func (z *ZFSBackend) Available(ctx context.Context) bool {
	return z.Runner.Available(ctx, "zfs")
}

// Snapshot creates "target@bulwark-{label}-{timestamp}" via `zfs snapshot`.
func (z *ZFSBackend) Snapshot(ctx context.Context, target, label string) (string, error) {
	if target == "" {
		return "", fmt.Errorf("zfs: target dataset is required")
	}
	now := z.Now
	if now == nil {
		now = time.Now
	}
	id := target + "@" + snapshotName(label, now())
	if _, err := z.Runner.Run(ctx, "zfs", "snapshot", id); err != nil {
		return "", fmt.Errorf("zfs: snapshot %s: %w", id, err)
	}
	return id, nil
}

// ErrNewerSnapshots is returned by ZFSBackend.Restore when the dataset
// holds snapshots newer than the one being restored. Rolling back past
// them would need `zfs rollback -r`, which destroys them. Those can be
// TrueNAS periodic or replication snapshots (breaking an incremental
// replication chain) or another update's bulwark snapshot, so bulwark
// refuses and leaves the decision to the operator.
var ErrNewerSnapshots = errors.New("zfs: newer snapshots exist; refusing rollback that would destroy them")

// Restore rolls the dataset back to id with a plain `zfs rollback`
// (never -r or -R), and only after checking that id is the dataset's
// most recent snapshot.
//
// Why: OpenZFS refuses by default to roll back to a snapshot other than
// the most recent one, and -r "destroys any snapshots and bookmarks more
// recent than the one specified" (zfs-rollback(8)). TrueNAS's own
// rollback dialog defaults to stopping when newer snapshots exist. A
// failed update is not a reason to destroy snapshots bulwark did not
// make, so Restore fails closed with ErrNewerSnapshots and the caller
// reports a failed rollback.
//
// The pre-check names the snapshots in the error; the plain rollback
// keeps ZFS itself as the final guard against a snapshot created
// between the check and the rollback.
func (z *ZFSBackend) Restore(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("zfs: snapshot id is required")
	}
	at := strings.LastIndex(id, "@")
	if at <= 0 || at == len(id)-1 {
		return fmt.Errorf("zfs: snapshot id %q is not dataset@name", id)
	}
	newer, err := z.newerSnapshots(ctx, id[:at], id)
	if err != nil {
		return fmt.Errorf("zfs: rollback %s: %w", id, err)
	}
	if len(newer) > 0 {
		return fmt.Errorf("%w: %s is not the latest snapshot of %s (newer: %s)",
			ErrNewerSnapshots, id, id[:at], strings.Join(newer, ", "))
	}
	if _, err := z.Runner.Run(ctx, "zfs", "rollback", id); err != nil {
		return fmt.Errorf("zfs: rollback %s: %w", id, err)
	}
	return nil
}

// newerSnapshots lists every snapshot and bookmark of dataset (bulwark's or not)
// created after id, ordered by creation transaction group. createtxg is
// strictly ordered, unlike the creation property's one-second
// resolution. It errors when id itself is not among the dataset's
// snapshots, so a stale or mistyped id never reaches `zfs rollback`.
func (z *ZFSBackend) newerSnapshots(ctx context.Context, dataset, id string) ([]string, error) {
	out, err := z.Runner.Run(ctx, "zfs", "list", "-H", "-p", "-d", "1",
		"-t", "snapshot,bookmark", "-o", "name", "-s", "createtxg", dataset)
	if err != nil {
		return nil, fmt.Errorf("list snapshots of %s: %w", dataset, err)
	}
	var newer []string
	found := false
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		name := strings.TrimSpace(sc.Text())
		if name == "" {
			continue
		}
		if found {
			newer = append(newer, name)
			continue
		}
		if name == id {
			found = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read snapshot list of %s: %w", dataset, err)
	}
	if !found {
		return nil, fmt.Errorf("snapshot %s not found on %s", id, dataset)
	}
	return newer, nil
}

// Destroy runs `zfs destroy <id>`. We deliberately omit -R so we never
// recursively delete filesystems — if a snapshot has dependent clones,
// the user has to clean them up first.
func (z *ZFSBackend) Destroy(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("zfs: snapshot id is required")
	}
	if _, err := z.Runner.Run(ctx, "zfs", "destroy", id); err != nil {
		return fmt.Errorf("zfs: destroy %s: %w", id, err)
	}
	return nil
}

// List returns Bulwark-created snapshots for target, parsed from
// `zfs list -H -o name,creation -p -t snapshot -r <target>`. We add -d 1
// to limit to direct children so we don't scan child filesystems.
func (z *ZFSBackend) List(ctx context.Context, target string) ([]Snapshot, error) {
	if target == "" {
		return nil, fmt.Errorf("zfs: target dataset is required")
	}
	out, err := z.Runner.Run(ctx, "zfs", "list", "-H", "-p", "-d", "1",
		"-o", "name,creation", "-t", "snapshot", target)
	if err != nil {
		return nil, fmt.Errorf("zfs: list %s: %w", target, err)
	}
	var result []Snapshot
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		fullName := fields[0]
		// Format: dataset@snapshot-name
		atIdx := strings.LastIndex(fullName, "@")
		if atIdx < 0 {
			continue
		}
		ds := fullName[:atIdx]
		snapPart := fullName[atIdx+1:]
		label, when, ok := parseSnapshotName(snapPart)
		if !ok {
			continue
		}
		// Creation is a Unix timestamp when -p (parsable) is used.
		// We prefer the timestamp encoded in the snapshot name (which
		// reflects Bulwark's clock at creation) over zfs's reported
		// creation time, since the latter may have second precision
		// while we want sub-second order in tests.
		_ = fields[1] // intentionally ignored
		result = append(result, Snapshot{
			ID:        fullName,
			Target:    ds,
			Label:     label,
			CreatedAt: when,
		})
	}
	return result, scanner.Err()
}
