package docker

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ranklancer/bulwark/internal/config"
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
//	bulwark.verify.break-glass-expires  verify gate
const labelPrefix = "bulwark."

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
			if err != nil || d < config.MinHealthTimeout || d > config.MaxHealthTimeout {
				out.problem("%s=%q is not a duration between %s and %s (e.g. 300s)", k, v, config.MinHealthTimeout, config.MaxHealthTimeout)
				break
			}
			out.HealthTimeout = d
		case "verify.break-glass", "verify.break-glass-expires":
			// Consumed by the verify gate (internal/verify/breakglass.go),
			// which reads the raw labels; validity is checked there
			// (fail-closed). Accepted here so the container is not skipped.
		case "snapshot.dataset":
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
