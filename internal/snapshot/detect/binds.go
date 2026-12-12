package detect

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// BindMount is the host:container half of a Docker bind mount as it
// appears in HostConfig.Binds. Source is always absolute on the host.
type BindMount struct {
	Source      string
	Destination string
}

// ParseHostConfigBinds extracts the bind mounts from a container's
// raw HostConfig JSON blob: the .HostConfig.Binds strings
// ("/host/path:/container/path[:options]") and the .HostConfig.Mounts
// entries of type "bind" (the long `--mount` / Compose syntax, which
// never appears in Binds). Volume references (no leading slash, or a
// Mounts type other than bind) are filtered out: they're managed by
// Docker, not by the host filesystem Bulwark can snapshot.
//
// A nil or empty rawHostConfig returns nil, no error — the caller's
// "no binds means no auto-target" fallback handles this naturally.
func ParseHostConfigBinds(rawHostConfig json.RawMessage) ([]BindMount, error) {
	if len(rawHostConfig) == 0 {
		return nil, nil
	}
	var hc struct {
		Binds  []string `json:"Binds"`
		Mounts []struct {
			Type   string `json:"Type"`
			Source string `json:"Source"`
			Target string `json:"Target"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal(rawHostConfig, &hc); err != nil {
		return nil, err
	}
	out := make([]BindMount, 0, len(hc.Binds))
	for _, b := range hc.Binds {
		bm, ok := parseBindEntry(b)
		if !ok {
			continue
		}
		out = append(out, bm)
	}
	for _, m := range hc.Mounts {
		if m.Type != "bind" || !strings.HasPrefix(m.Source, "/") || m.Target == "" {
			continue
		}
		out = append(out, BindMount{Source: m.Source, Destination: m.Target})
	}
	return out, nil
}

// parseBindEntry splits one HostConfig.Binds entry into source +
// destination, dropping the optional ":ro" / ":Z" / ... options. Named
// volumes (entries whose source doesn't start with "/") are rejected
// — Bulwark can't snapshot them via the host filesystem.
func parseBindEntry(entry string) (BindMount, bool) {
	if entry == "" {
		return BindMount{}, false
	}
	// Docker bind notation: source:dest[:options]. Windows paths
	// complicate things on that platform; Bulwark targets Linux hosts
	// where the bind is always absolute and uses '/' separators, so
	// the first ':' marks the source/dest boundary safely.
	idx := strings.Index(entry, ":")
	if idx <= 0 {
		return BindMount{}, false
	}
	src := entry[:idx]
	rest := entry[idx+1:]

	// Named volume: source doesn't start with '/'. Skip.
	if !strings.HasPrefix(src, "/") {
		return BindMount{}, false
	}

	dest := rest
	if i := strings.Index(rest, ":"); i >= 0 {
		dest = rest[:i]
	}
	if dest == "" {
		return BindMount{}, false
	}
	return BindMount{Source: src, Destination: dest}, true
}

// InferTargetFromBinds walks a container's bind mounts in order and
// returns the first one that lives on a snapshot-capable filesystem,
// translated into a backend-specific target string. Returns empty
// string + ok=false when no bind matches a known mount.
//
// When multiple binds resolve to the same dataset/subvolume, the first
// one wins — Bulwark snapshots once per container, so it doesn't matter
// which of several aliased binds yields the target.
func InferTargetFromBinds(binds []BindMount, tbl *MountTable) (target string, ok bool) {
	if tbl == nil {
		return "", false
	}
	for _, b := range binds {
		m, found := tbl.FindContaining(b.Source)
		if !found {
			continue
		}
		t := tbl.InferSnapshotTarget(m, b.Source)
		if t != "" {
			return t, true
		}
	}
	return "", false
}

// ErrNoTarget means none of the container's bind mounts lives on a
// filesystem bulwark can snapshot (or the host path could not be mapped).
var ErrNoTarget = errors.New("no bind mount on a snapshot-capable filesystem")

// ErrSharedTarget means another running container binds into the
// inferred snapshot target. Restoring that snapshot would revert the
// other container's data underneath it, so auto-inference refuses.
var ErrSharedTarget = errors.New("snapshot target is shared with another running container")

// ResolveTarget infers the snapshot target for a container from its own
// bind mounts and refuses when any container in others (name -> binds;
// the caller passes the other running containers, not this one) has a
// bind that resolves to the same target. Fail-closed: callers must not
// fall back to "no snapshot" on error.
func ResolveTarget(self []BindMount, others map[string][]BindMount, tbl *MountTable) (string, error) {
	target, ok := InferTargetFromBinds(self, tbl)
	if !ok {
		srcs := make([]string, 0, len(self))
		for _, b := range self {
			srcs = append(srcs, b.Source)
		}
		return "", fmt.Errorf("%w (bind sources: %s)", ErrNoTarget, strings.Join(srcs, ", "))
	}
	names := make([]string, 0, len(others))
	for n := range others {
		names = append(names, n)
	}
	sort.Strings(names)
	var sharers []string
	for _, n := range names {
		for _, b := range others[n] {
			if sharesTarget(tbl, b.Source, target) {
				sharers = append(sharers, n)
				break
			}
		}
	}
	if len(sharers) > 0 {
		return "", fmt.Errorf("%w: %s is also used by %s", ErrSharedTarget, target, strings.Join(sharers, ", "))
	}
	return target, nil
}

// sharesTarget reports whether a bind source resolves to target. A Btrfs
// source whose subvolume cannot be determined counts as shared when it
// lies under target: unknown is treated as unsafe.
func sharesTarget(tbl *MountTable, source, target string) bool {
	m, found := tbl.FindContaining(source)
	if !found {
		return false
	}
	got := tbl.InferSnapshotTarget(m, source)
	if got == target {
		return true
	}
	return got == "" && m.FSType == "btrfs" && pathContains(target, filepath.Clean(source))
}
