package docker

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ranklancer/bulwark/pkg/types"
)

// Bulwark labels follow the convention "bulwark.<key>". Only labels that have
// a consumer are accepted. Anything else under the bulwark.* prefix (a typo, or
// a label for a feature that is not implemented yet) is reported in Problems so
// the scanner can fail closed for that container: nothing advertised is ever
// silently ignored.
//
// Accepted labels and their consumers:
//
//	bulwark.enable            scanner (opt-out)
//	bulwark.risk              scanner (ratchets risk up only)
//	bulwark.hook.pre-update   apply pipeline (cmd/bulwark/apply.go)
//	bulwark.hook.post-update  apply pipeline
//	bulwark.hook.rollback     apply pipeline
//	bulwark.health.timeout    updater (per-container health wait)
//	bulwark.snapshot.dataset  apply pipeline (configstore.ComputeEffectiveSnapshot)
//	bulwark.snapshot.auto     apply pipeline
//	bulwark.verify.break-glass          verify gate (internal/verify/breakglass.go)
//	bulwark.verify.break-glass-expires  verify gate (required with break-glass)
//
// Trust boundary: a bulwark.* label is an operator instruction, so only the
// operator may set it. Docker merges an image's own LABELs into each container
// created from it, so a publisher could otherwise bake in a break-glass, a hook
// path, a snapshot target or an opt-in. The scanner therefore runs
// OperatorLabels before ParseLabels or any other consumer sees a container's
// labels. The only image-baked labels honoured are those that can only make
// bulwark do less (imageMayAsk).
const labelPrefix = "bulwark."

// imageMayAsk reports whether an image is allowed to set bulwark.* label k to
// v for itself. Only requests for more caution qualify: bulwark.risk only ever
// ratchets risk UP (never down), and bulwark.enable=false only opts the
// container out. Honouring an image's opt-out also means an operator who writes
// the same opt-out is never overridden by the label-source check. Everything
// else (hooks, snapshot targets, break-glass, health timeouts, opt-in) is the
// operator's alone.
func imageMayAsk(k, v string) bool {
	switch k {
	case labelPrefix + "risk":
		return true
	case labelPrefix + "enable":
		b, ok := parseBoolStrict(v)
		return ok && !b
	}
	return false
}

// OperatorLabels returns a copy of containerLabels with every bulwark.* label
// that came from the image removed, plus the sorted list of removed keys.
//
// A bulwark.* label is treated as image-baked, and removed, when imageLabels
// carries the same key with the same value: the container cannot be shown to
// have set it. When the values differ, the container's value can only have
// been supplied when the container was created (compose labels or docker run
// --label), so it is the operator's and is kept. Non-bulwark labels and the
// labels imageMayAsk allows pass through untouched.
//
// imageLabels must be the labels of the image the container actually runs
// (its ImageID), not of the update candidate.
func OperatorLabels(containerLabels, imageLabels map[string]string) (map[string]string, []string) {
	out := make(map[string]string, len(containerLabels))
	var removed []string
	for k, v := range containerLabels {
		if strings.HasPrefix(k, labelPrefix) && !imageMayAsk(k, v) {
			if iv, ok := imageLabels[k]; ok && iv == v {
				removed = append(removed, k)
				continue
			}
		}
		out[k] = v
	}
	sort.Strings(removed)
	return out, removed
}

// GatedLabels returns the sorted bulwark.* keys on labels that only the
// operator may set (everything under the prefix that imageMayAsk refuses).
// The scanner uses it to hold a container whose label source cannot be
// established because its image could not be inspected.
func GatedLabels(labels map[string]string) []string {
	var out []string
	for k := range labels {
		if strings.HasPrefix(k, labelPrefix) && !imageMayAsk(k, labels[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// LabelOverrides is the parsed view of a container's bulwark.* labels.
type LabelOverrides struct {
	// Enabled is true unless an explicit "bulwark.enable=false" label exists.
	// Bulwark's policy is opt-out: containers participate by default.
	Enabled bool

	// RiskOverride is the parsed value of "bulwark.risk", or RiskUnknown if
	// the label is absent or unparseable.
	RiskOverride types.RiskLevel

	// PreUpdateHook / PostUpdateHook / RollbackHook are command paths from
	// the bulwark.hook.* labels.
	PreUpdateHook  string
	PostUpdateHook string
	RollbackHook   string

	// HealthTimeout is the parsed value of "bulwark.health.timeout" (e.g.
	// "300s"), or 0 when the label is absent. An unparseable or non-positive
	// value, or one outside 1s..1h, is reported in Problems.
	HealthTimeout time.Duration

	// SnapshotDataset is the value of "bulwark.snapshot.dataset".
	SnapshotDataset string

	// SnapshotAuto is true when "bulwark.snapshot.auto" is set to a
	// truthy value. Tells the apply pipeline to infer the snapshot
	// target from the container's bind mounts + host mount table when
	// SnapshotDataset is empty. Explicit SnapshotDataset always wins.
	SnapshotAuto bool

	// Problems lists every bulwark.* label that cannot be honoured: unknown
	// or not-implemented keys, and known keys with an invalid value. Each
	// entry is a human-readable message naming the offending label. A
	// non-empty list means the container must not be acted on.
	Problems []string
}

// ParseLabels extracts bulwark.* overrides from a container's labels. The
// returned LabelOverrides is always populated; callers don't need a nil check.
func ParseLabels(labels map[string]string) LabelOverrides {
	out := LabelOverrides{Enabled: true}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if strings.HasPrefix(k, labelPrefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys) // deterministic Problems order
	for _, k := range keys {
		v := labels[k]
		key := strings.TrimPrefix(k, labelPrefix)
		switch key {
		case "enable":
			b, ok := parseBoolStrict(v)
			if !ok {
				out.problem("%s=%q is not a boolean (true/false)", k, v)
				break
			}
			out.Enabled = b
		case "risk":
			lvl := types.ParseRiskLevel(v)
			if lvl == types.RiskUnknown {
				out.problem("%s=%q is not safe/review/breaking", k, v)
				break
			}
			out.RiskOverride = lvl
		case "hook.pre-update":
			out.PreUpdateHook = v
		case "hook.post-update":
			out.PostUpdateHook = v
		case "hook.rollback":
			out.RollbackHook = v
		case "health.timeout":
			d, err := time.ParseDuration(strings.TrimSpace(v))
			if err != nil || d < types.MinHealthTimeout || d > types.MaxHealthTimeout {
				out.problem("%s=%q is not a duration between %s and %s (e.g. 300s)", k, v, types.MinHealthTimeout, types.MaxHealthTimeout)
				break
			}
			out.HealthTimeout = d
		case "verify.break-glass":
			// Consumed by the verify gate (internal/verify/breakglass.go),
			// which reads the raw labels and re-checks validity at decision
			// time (fail-closed). Here a break-glass that could never be
			// honoured is reported (and the container held) so the operator
			// sees it at once: it must carry an RFC3339 expiry. An expiry that has
			// merely passed is a normal end of life, not a problem.
			// An empty value is "no break-glass" (an operator may set it to
			// blank out a value), not a problem.
			if strings.TrimSpace(v) == "" {
				break
			}
			if strings.TrimSpace(labels[labelPrefix+"verify.break-glass-expires"]) == "" {
				out.problem("%s is set without %sverify.break-glass-expires; break-glass must expire", k, labelPrefix)
			}
		case "verify.break-glass-expires":
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(v)); err != nil {
				out.problem("%s=%q is not an RFC3339 timestamp (e.g. 2026-01-02T15:04:05Z)", k, v)
				break
			}
			if strings.TrimSpace(labels[labelPrefix+"verify.break-glass"]) == "" {
				out.problem("%s is set without %sverify.break-glass (the reason)", k, labelPrefix)
			}
		case "snapshot.dataset":
			if err := types.ValidateSnapshotTarget(strings.TrimSpace(v)); err != nil {
				out.problem("%s: %v", k, err)
				break
			}
			out.SnapshotDataset = v
		case "snapshot.auto":
			b, ok := parseBoolStrict(v)
			if !ok {
				out.problem("%s=%q is not a boolean (true/false)", k, v)
				break
			}
			out.SnapshotAuto = b
		default:
			out.problem("%s is not a recognized label (unknown, or not implemented yet)", k)
		}
	}
	return out
}

func (o *LabelOverrides) problem(format string, args ...any) {
	o.Problems = append(o.Problems, fmt.Sprintf(format, args...))
}

// parseBoolStrict parses the truthy/falsy spellings accepted for boolean
// labels. ok is false for anything else, so a typo is reported rather than
// silently falling back to a default.
func parseBoolStrict(v string) (val, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}
