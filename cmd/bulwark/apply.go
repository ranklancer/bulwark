package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ranklancer/bulwark/internal/api"
	"github.com/ranklancer/bulwark/internal/configstore"
	"github.com/ranklancer/bulwark/internal/cve"
	"github.com/ranklancer/bulwark/internal/docker"
	"github.com/ranklancer/bulwark/internal/notifier"
	"github.com/ranklancer/bulwark/internal/scanner"
	"github.com/ranklancer/bulwark/internal/store"
	"github.com/ranklancer/bulwark/internal/updater"
	"github.com/ranklancer/bulwark/internal/verify"
	"github.com/ranklancer/bulwark/pkg/types"
)

// applyOutcome records the result of a single auto-apply attempt. It's
// keyed by container name in applyEligibleUpdates' returned map.
type applyOutcome struct {
	Success      bool
	RolledBack   bool
	StackSkipped bool   // eligible, but a peer in the same compose project failed first
	StackPeer    string // when StackSkipped, the peer container whose failure triggered the skip
	Blocked      bool   // held by the deploy-time trust gate (verdict=block)
	BreakGlass   bool   // trust gate failed but an audited break-glass override applied
	HoldReason   string // when Blocked by something other than the trust gate (e.g. a snapshot hold): why, and how to unblock
	Err          error
	NewImage     string
	OldImage     string
}

// snapshotOverrideLookup yields the per-container override for the
// given container name. nil-safe: a daemon running without a
// configstore returns a zero override and the apply pipeline falls
// back to label-driven precedence.
type snapshotOverrideLookup func(name string) configstore.ContainerOverride

// applyEligibleUpdates walks scan results and runs the updater for those
// that qualify for auto-apply.
//
// Eligibility (maintainer decision C: scan every update, pin only after a
// human review, and an unpinned update never auto-applies unless its
// signature is verified). See applyEligibility for the full rule.
//
// Returns a map keyed by container name. Containers without an outcome key
// were not considered eligible; their notification stays "needs review".
func applyEligibleUpdates(ctx context.Context, results []scanner.Result, u *updater.Updater, st *store.Store, bus *api.EventBus, logger *slog.Logger, gate *verify.Gate, metrics *api.Metrics, overrides snapshotOverrideLookup) map[string]applyOutcome {
	if u == nil {
		return nil
	}
	// Apply in dependency-first order within each Compose project so
	// services come up after the things they depend on are already on
	// their new image. Containers without a Compose project pass through
	// in scan order — they have no ordering relationship to anything else.
	ordered := scanner.SortByDependencies(results, logger)
	out := make(map[string]applyOutcome, 0)
	// failedStacks tracks compose projects where an apply has already
	// failed (or rolled back) in this cycle. Subsequent eligible
	// containers in the same project are NOT applied — instead they're
	// recorded as StackSkipped so operators see they were intentionally
	// held back rather than silently ignored. Auto-rollback of already-
	// applied peers is deliberately out of scope for this v1; operators
	// inspect the audit log and decide whether to manually roll back.
	failedStacks := make(map[string]string) // project → name of the peer that failed first

	for _, r := range ordered {
		if r.Skipped || r.Err != nil || !r.HasUpdate() || r.Assessment == nil {
			continue
		}
		tier, why := applyEligibility(r, st, gate)
		if tier == tierHold || tier == tierFailedHold {
			if why != "" {
				logger.Info("apply: held for review", "container", r.Container.Name, "image", r.Container.Image, "level", r.Assessment.Level.String(), "reason", why)
			}
			// A held failure still blocks its stack: dependents must not move
			// onto a new image while this one stays on the old one.
			if p := r.Container.ComposeProject(); tier == tierFailedHold && p != "" {
				if _, seen := failedStacks[p]; !seen {
					failedStacks[p] = r.Container.Name
				}
			}
			continue
		}
		project := r.Container.ComposeProject()
		if project != "" {
			if peer, blocked := failedStacks[project]; blocked {
				oc := applyOutcome{
					StackSkipped: true,
					StackPeer:    peer,
					OldImage:     r.Container.Image,
					NewImage:     r.Reference.String(),
				}
				out[r.Container.Name] = oc
				logger.Warn("apply: stack-skipped",
					"container", r.Container.Name,
					"project", project,
					"failed_peer", peer)
				detail := fmt.Sprintf("compose project %q: peer %q failed earlier in this cycle", project, peer)
				st.Audit(store.AuditEvent{
					Action:    store.ActionStackSkipped,
					Container: r.Container.Name,
					Image:     r.Container.Image,
					Level:     r.Assessment.Level,
					Digest:    r.RegistryDigest,
					Detail:    detail,
				})
				bus.Publish(api.Event{
					Type:      api.EventApplyStackSkipped,
					Container: r.Container.Name,
					Image:     r.Container.Image,
					Detail:    detail,
				})
				continue
			}
		}
		// --- deploy-time trust gate (P0). A pinned (human-approved) digest
		// is evaluated with the signature axis downgraded from block to warn:
		// the human review stands in for the publisher's signature, while the
		// vulnerability and provenance axes still enforce. An unpinned SAFE
		// update applies only when the gate VERIFIED a trusted signature; an
		// unverified one stays REVIEW (a break-glass label does not stand in
		// for a pin). Eligibility already required a blocking vulnerability
		// scan, so a nil or disabled gate never reaches this point.
		applyUpdater := u
		if gate != nil && gate.Policy.Enabled {
			evalGate := gate
			if tier == tierPinned {
				evalGate = pinnedGate(gate)
				applyUpdater = withPinnedVerifier(u)
			}
			verdict := evalGate.Evaluate(ctx, verify.Input{PinnedRef: pinnedRef(r), Labels: r.Container.Labels})
			metrics.IncVerdict(string(verdict.Decision))
			if tier == tierSigned && !(verdict.Signature.Evaluated && verdict.Signature.Verified && verdict.Signature.Err == nil) {
				logger.Info("apply: held for review", "container", r.Container.Name, "image", r.Container.Image, "level", r.Assessment.Level.String(),
					"reason", "not pinned and no trusted signature verified: "+verdict.Summary())
				continue
			}
			switch verdict.Decision {
			case verify.DecisionBlock:
				detail := verdict.Summary()
				logger.Warn("apply: blocked by trust gate", "container", r.Container.Name, "image", r.Container.Image, "reason", detail)
				st.Audit(store.AuditEvent{Action: store.ActionApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: detail})
				bus.Publish(api.Event{Type: api.EventApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Detail: detail})
				out[r.Container.Name] = applyOutcome{Blocked: true, OldImage: r.Container.Image, NewImage: pinnedRef(r)}
				continue
			case verify.DecisionBreakGlass:
				if verdict.Vuln.Evaluated && verdict.Vuln.Err != nil {
					// Decision C: nothing auto-applies unless a scan actually
					// ran on this digest. A break-glass label lives on the
					// container, not on a digest, so it must not wave through
					// an image nobody scanned.
					detail := "break-glass ignored: this digest was not scanned - " + verdict.Summary()
					logger.Warn("apply: blocked by trust gate", "container", r.Container.Name, "image", r.Container.Image, "reason", detail)
					st.Audit(store.AuditEvent{Action: store.ActionApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: detail})
					bus.Publish(api.Event{Type: api.EventApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Detail: detail})
					out[r.Container.Name] = applyOutcome{Blocked: true, OldImage: r.Container.Image, NewImage: pinnedRef(r)}
					continue
				}
				reason := ""
				if verdict.BreakGlass != nil {
					reason = verdict.BreakGlass.Reason
				}
				detail := "break-glass: " + reason + " - " + verdict.Summary()
				logger.Warn("apply: trust gate overridden by break-glass", "container", r.Container.Name, "image", r.Container.Image, "reason", reason)
				st.Audit(store.AuditEvent{Action: store.ActionApplyBreakGlass, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: detail})
				bus.Publish(api.Event{Type: api.EventApplyBreakGlass, Container: r.Container.Name, Image: r.Container.Image, Detail: detail})
			case verify.DecisionWarn:
				// the design notes warn/observe: surface what WOULD block, then let the
				// apply proceed (warn never holds). Previously this verdict was
				// silent apart from the metric counter; now record a structured
				// log, an audit entry and a bus event so operators can see the
				// would-block set and progress warn -> identities -> block.
				warnDetail := "would-block (warn mode) [" + string(verdict.Remediation()) + "]: " + verdict.Summary()
				logger.Warn("apply: trust-gate would-block (warn mode)", "container", r.Container.Name, "image", r.Container.Image, "remediation", string(verdict.Remediation()), "reason", verdict.Summary())
				st.Audit(store.AuditEvent{Action: store.ActionApplyWouldBlock, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: warnDetail})
				bus.Publish(api.Event{Type: api.EventApplyWouldBlock, Container: r.Container.Name, Image: r.Container.Image, Detail: warnDetail})
			}
		}
		opts := updater.ApplyOptions{}
		// Snapshot precedence: a UI-set override (configstore) wins over
		// container labels. Within each tier, explicit dataset wins over
		// "auto-infer" so an operator can pin a specific dataset even
		// when the host mount table is misleading.
		var override configstore.ContainerOverride
		if overrides != nil {
			override = overrides(r.Container.Name)
		}
		plan := configstore.ComputeEffectiveSnapshot(r.Container.Labels, override)
		if plan.Dataset != "" {
			// Last check before the target reaches zfs/btrfs/restic as an
			// argument: the label parser and the configstore both validate,
			// but a value stored before that validation existed must not
			// slip through (argument injection, e.g. a leading "-").
			if err := types.ValidateSnapshotTarget(plan.Dataset); err != nil {
				detail := "snapshot target refused (" + plan.Reason + "): " + err.Error()
				logger.Error("apply: refused", "container", r.Container.Name, "reason", detail)
				st.Audit(store.AuditEvent{Action: store.ActionAppliedFailed, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: detail})
				bus.Publish(api.Event{Type: api.EventApplyFailed, Container: r.Container.Name, Image: r.Container.Image, Detail: detail})
				out[r.Container.Name] = applyOutcome{Err: fmt.Errorf("%s", detail), OldImage: r.Container.Image, NewImage: pinnedRef(r)}
				if project != "" {
					failedStacks[project] = r.Container.Name
				}
				continue
			}
		}
		// A container that asks for a snapshot is never applied without one:
		// resolve the target (explicit or inferred) or hold for review.
		target, hold := resolveSnapshotTarget(ctx, plan, u, r.Container.ID)
		if hold != "" {
			detail := "snapshot hold: " + hold
			logger.Warn("apply: held, snapshot wanted but no target", "container", r.Container.Name, "image", r.Container.Image, "reason", hold)
			st.Audit(store.AuditEvent{Action: store.ActionApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Level: r.Assessment.Level, Digest: r.RegistryDigest, Detail: detail})
			bus.Publish(api.Event{Type: api.EventApplyBlocked, Container: r.Container.Name, Image: r.Container.Image, Detail: detail})
			out[r.Container.Name] = applyOutcome{Blocked: true, HoldReason: detail, OldImage: r.Container.Image, NewImage: pinnedRef(r)}
			continue
		}
		if target != "" {
			opts.SnapshotTarget = target
			opts.SnapshotLabel = r.Container.Name
		}
		// Pre/post/rollback hook paths from the container's labels. These
		// are operator-set only: the scanner drops bulwark.* labels baked
		// into the image (docker.OperatorLabels), and the hook runner refuses
		// any path outside hooks_root. Empty paths disable the hook.
		opts.PreUpdateHook = r.Container.Labels["bulwark.hook.pre-update"]
		opts.PostUpdateHook = r.Container.Labels["bulwark.hook.post-update"]
		opts.RollbackHook = r.Container.Labels["bulwark.hook.rollback"]
		// Per-container health wait (bulwark.health.timeout); 0 = daemon default.
		opts.HealthTimeout = docker.ParseLabels(r.Container.Labels).HealthTimeout
		// Forward labels so verify-before-pull honors a break-glass override
		// (operator-set labels only; see the hook comment above).
		opts.Labels = r.Container.Labels
		// Never carry an image-baked bulwark.* label onto the next image.
		opts.DropLabels = r.ImageBakedLabels
		logger.Info("apply: starting", "container", r.Container.Name, "image", r.Container.Image, "level", r.Assessment.Level.String(), "snapshot_target", opts.SnapshotTarget, "project", project)
		// Pass the SAME digest-pinned target the trust gate above just verified
		// (pinnedRef(r), the identical helper used at the gate call ~30 lines up)
		// rather than the unpinned r.Reference.String(). The real scanner never
		// digest-pins Reference -- it stores the registry digest separately in
		// RegistryDigest -- so passing Reference.String() here meant the updater's
		// own verify-before-pull digest check (internal/updater/updater.go) would
		// refuse EVERY real update once verify was enabled: it verified
		// pinnedRef(r) but was asked to pull an unpinned tag. pinnedRef falls back
		// to the unpinned ref when RegistryDigest is empty, so this stays
		// fail-closed -- it never fabricates a digest pin that isn't there.
		res := applyUpdater.ApplyWithOptions(ctx, r.Container.ID, pinnedRef(r), opts)
		oc := applyOutcome{
			NewImage:   res.NewImage,
			OldImage:   res.OldImage,
			Success:    res.Err == nil && !res.RolledBack,
			RolledBack: res.RolledBack,
			Err:        res.Err,
		}
		if res.VerifyBlocked {
			// The updater's own verify-before-pull refused the image: nothing
			// was touched. Report it as a hold (deduped), not a failure alarm.
			oc.Blocked = true
			oc.HoldReason = "verify-before-pull: " + notifier.FailureReason(res.Err)
		}
		ev := store.AuditEvent{
			Container: r.Container.Name,
			Image:     r.Container.Image,
			Level:     r.Assessment.Level,
			Digest:    r.RegistryDigest,
		}
		var liveType string
		switch {
		case oc.Success:
			ev.Action = store.ActionApplied
			ev.Detail = fmt.Sprintf("%s → %s", res.OldImage, res.NewImage)
			liveType = api.EventApplySuccess
			logger.Info("apply: success", "container", r.Container.Name, "new_id", res.NewContainerID)
		case oc.RolledBack:
			ev.Action = store.ActionRolledBack
			if res.Err != nil {
				ev.Detail = res.Err.Error()
			}
			liveType = api.EventApplyRolledBack
			logger.Warn("apply: rolled back", "container", r.Container.Name, "err", res.Err)
		default:
			ev.Action = store.ActionAppliedFailed
			if res.Err != nil {
				ev.Detail = res.Err.Error()
			}
			liveType = api.EventApplyFailed
			logger.Error("apply: failed", "container", r.Container.Name, "err", res.Err)
		}
		st.Audit(ev)
		// Remember a failed or rolled-back digest so the next cycle does not
		// stop, snapshot, recreate and restore the service again. It stays
		// held until a human approves it again. A verify-before-pull block is
		// not a failure of the update itself (nothing was touched) and is
		// re-evaluated every cycle.
		// An update interrupted by daemon shutdown (its error is a context
		// cancellation, not a timeout) before any rollback is not a verdict
		// on the image either.
		// A deadline (e.g. the API-triggered scan timeout) still counts.
		if !oc.Success && !res.VerifyBlocked && (res.RolledBack || !errors.Is(res.Err, context.Canceled)) {
			if err := st.RecordFailedApply(store.FailedApplyRecord{
				FailedApplyKey: store.FailedApplyKey{ContainerName: r.Container.Name, RegistryDigest: r.RegistryDigest},
				Image:          r.Container.Image,
				RolledBack:     res.RolledBack,
				Detail:         ev.Detail,
			}); err != nil {
				// Keep it in memory so this process still does not retry it.
				unrecordedFailures.add(store.FailedApplyKey{ContainerName: r.Container.Name, RegistryDigest: r.RegistryDigest}, time.Now().UTC(), res.RolledBack)
				logger.Error("apply: could not record the failed update; held in memory until restart", "container", r.Container.Name, "err", err)
			}
		}
		bus.Publish(api.Event{
			Type:      liveType,
			Container: r.Container.Name,
			Image:     r.Container.Image,
			Detail:    ev.Detail,
		})
		out[r.Container.Name] = oc
		if !oc.Success && project != "" {
			// Record this stack as failed so subsequent peers in the
			// same compose project will be skipped — even rolled-back
			// outcomes count, since a rollback means the new image was
			// rejected and applying its dependents would mismatch their
			// expectations.
			failedStacks[project] = r.Container.Name
		}
	}
	return out
}

// applyEligibleDryRun mirrors applyEligibleUpdates but never invokes the
// updater. It returns a synthetic Success outcome for every eligible
// container so the cycle's notification rendering reflects "would be
// applied" without making any system mutation. Audit log records each
// dry-run as `apply.success` with a `dry-run` Detail tag so operators
// can grep for what would have happened.
func applyEligibleDryRun(results []scanner.Result, st *store.Store, gate *verify.Gate, logger *slog.Logger) map[string]applyOutcome {
	// Sort dry-run output the same way real apply would, so operators
	// inspecting the log see the order updates would actually be
	// attempted. Dry-run can't fail, so there's no stack-skip path here.
	ordered := scanner.SortByDependencies(results, logger)
	out := make(map[string]applyOutcome)
	for _, r := range ordered {
		if r.Skipped || r.Err != nil || !r.HasUpdate() || r.Assessment == nil {
			continue
		}
		tier, why := applyEligibility(r, st, gate)
		if tier == tierHold || tier == tierFailedHold {
			if why != "" {
				logger.Info("apply (dry-run): held for review", "container", r.Container.Name, "reason", why)
			}
			continue
		}
		// Dry-run does not run the trust gate: the real run may still block
		// (vulnerabilities, an unscanned digest) or hold (no verified signature).
		detail := "dry-run (subject to the trust gate)"
		if tier == tierSigned {
			detail = "dry-run (subject to the trust gate; needs a verified trusted signature)"
		}
		oc := applyOutcome{
			Success:  true,
			NewImage: r.Reference.String(),
			OldImage: r.Container.Image,
		}
		out[r.Container.Name] = oc
		logger.Info("apply (dry-run): would apply",
			"container", r.Container.Name,
			"image", r.Container.Image,
			"level", r.Assessment.Level.String())
		st.Audit(store.AuditEvent{
			Action:    store.ActionApplied,
			Container: r.Container.Name,
			Image:     r.Container.Image,
			Level:     r.Assessment.Level,
			Digest:    r.RegistryDigest,
			Detail:    detail,
		})
	}
	return out
}

// applyTier says why a scan result may auto-apply.
type applyTier int

const (
	// tierHold: not eligible. The update stays REVIEW (or BREAKING) and
	// waits for a human.
	tierHold applyTier = iota
	// tierPinned: a human approved (pinned) this exact digest, after any
	// earlier failure of it. The pin stands in for the signature axis.
	tierPinned
	// tierSigned: a SAFE, unpinned update that may apply only if the trust
	// gate verifies a trusted signature in block mode.
	tierSigned
	// tierFailedHold: held because this digest failed or rolled back before
	// and was not approved again. Its compose peers must stay skipped.
	tierFailedHold
)

// applyEligibility implements maintainer decision C (scan every update, pin
// only after a human review, unpinned never auto-applies) and the failed-apply
// memory (a digest that failed or rolled back is held until a human approves
// it again). The rules, in order:
//
//   - Unusable bulwark.* labels, no registry digest, BREAKING (or unknown)
//     level, or no store (nothing could be pinned or remembered): hold.
//   - Failure or approval state that cannot be read: hold (fail closed).
//   - A human rejected the digest: hold (even a signed SAFE update).
//   - The digest failed before: hold, unless approved again after the failure.
//   - No blocking vulnerability scan on the gate: hold. "Scan every update"
//     comes first; without a scanner --apply only notifies.
//   - Approved (SAFE or REVIEW): pinned.
//   - SAFE, unapproved, and the gate can verify signatures in block mode
//     against a trusted identity or key: signed (still subject to the gate).
//   - Everything else: hold. That includes every unpinned update when verify
//     is off or trusts no publisher.
//
// The returned string explains a hold that an operator would not expect
// (empty for BREAKING and for ordinary REVIEW updates awaiting approval).
func applyEligibility(r scanner.Result, st *store.Store, gate *verify.Gate) (applyTier, string) {
	if len(r.LabelProblems) > 0 {
		return tierHold, "unusable bulwark.* labels" // held, never auto-applied
	}
	level := r.Assessment.Level
	if level != types.RiskSafe && level != types.RiskReview {
		return tierHold, "" // BREAKING (and anything unknown) never auto-applies
	}
	if r.RegistryDigest == "" {
		return tierHold, "no registry digest: the update cannot be pinned or verified"
	}
	if st == nil {
		return tierHold, "no data store: approvals (pins) and failed updates cannot be recorded"
	}
	key := store.FailedApplyKey{ContainerName: r.Container.Name, RegistryDigest: r.RegistryDigest}
	failed, err := st.LookupFailedApply(key)
	if err != nil {
		return tierHold, "failed-update memory unreadable: " + err.Error()
	}
	// The in-memory backstop holds failures that could not be written; the
	// newer of the two wins, so an older stored failure plus a re-approval
	// can never mask a newer unrecorded one.
	if mem := unrecordedFailures.lookup(key); mem != nil && (failed == nil || mem.FailedAt.After(failed.FailedAt)) {
		failed = mem
	}
	dec, err := latestDecision(r, st)
	if err != nil {
		return tierHold, "approval state unreadable: " + err.Error()
	}
	if dec != nil && dec.Decision == store.DecisionRejected {
		if failed != nil {
			// Still a held failed dependency: keep its stack skipped.
			return tierFailedHold, "rejected by a human after it failed"
		}
		return tierHold, "rejected by a human" // a veto holds even a signed SAFE update
	}
	approved := dec != nil && dec.Decision == store.DecisionApproved
	if (approved || level == types.RiskSafe) && !vulnScanActive(gate) {
		// "Scan every update": nothing auto-applies unless a blocking
		// vulnerability scan runs on it. Without one, --apply only notifies.
		return tierHold, "no blocking vulnerability scan configured (verify.vuln.block_threshold + security.cve_source); --apply only notifies"
	}
	if failed != nil {
		if approved && dec.DecidedAt.After(failed.FailedAt) {
			return tierPinned, ""
		}
		what := "failed"
		if failed.RolledBack {
			what = "rolled back"
		}
		return tierFailedHold, fmt.Sprintf("this digest %s at %s; approve it again to retry", what, failed.FailedAt.UTC().Format(time.RFC3339))
	}
	if approved {
		return tierPinned, ""
	}
	if level == types.RiskSafe {
		if signatureGateActive(gate) {
			return tierSigned, ""
		}
		return tierHold, "SAFE but not pinned, and no trusted signature can be verified (verify off, or no signature identity or key in block mode); approve it to apply"
	}
	return tierHold, "" // REVIEW awaiting approval: the ordinary queue
}

// unrecordedFailures backstops the failed-apply memory for the life of the
// process: a failure whose record could not be written (disk full, read-only
// data dir) is still not retried until a human approves the digest again.
var unrecordedFailures = &failureBackstop{m: map[store.FailedApplyKey]store.FailedApplyRecord{}}

type failureBackstop struct {
	mu sync.Mutex
	m  map[store.FailedApplyKey]store.FailedApplyRecord
}

func (b *failureBackstop) add(k store.FailedApplyKey, at time.Time, rolledBack bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[k] = store.FailedApplyRecord{FailedApplyKey: k, FailedAt: at, RolledBack: rolledBack}
}

// reset clears the backstop (tests).
func (b *failureBackstop) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m = map[store.FailedApplyKey]store.FailedApplyRecord{}
}

func (b *failureBackstop) lookup(k store.FailedApplyKey) *store.FailedApplyRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rec, ok := b.m[k]; ok {
		return &rec
	}
	return nil
}

// withFailedHolds returns subset plus every result in all that is held by
// the failure memory. Those are never applied, but passing them to the apply
// phase lets it stack-skip their compose dependents when only a subset (the
// urgent updates outside the maintenance window) is being applied.
func withFailedHolds(subset, all []scanner.Result, st *store.Store, gate *verify.Gate) []scanner.Result {
	in := make(map[string]bool, len(subset))
	for _, r := range subset {
		in[r.Container.Name] = true
	}
	out := append([]scanner.Result(nil), subset...)
	for _, r := range all {
		if in[r.Container.Name] || r.Skipped || r.Err != nil || !r.HasUpdate() || r.Assessment == nil {
			continue
		}
		if tier, _ := applyEligibility(r, st, gate); tier == tierFailedHold {
			out = append(out, r)
		}
	}
	return out
}

// latestDecision returns the most recent approval decision for r's container
// and digest. Records are keyed by container name today (queue approve, the
// API); the container-ID key is checked too, and the newer decision wins so a
// re-approval is never shadowed by an older record under the other key.
func latestDecision(r scanner.Result, st *store.Store) (*store.ApprovalRecord, error) {
	byName, err := st.LookupDecision(store.ApprovalKey{ContainerID: r.Container.Name, RegistryDigest: r.RegistryDigest})
	if err != nil {
		return nil, err
	}
	if r.Container.ID == "" || r.Container.ID == r.Container.Name {
		return byName, nil
	}
	byID, err := st.LookupDecision(store.ApprovalKey{ContainerID: r.Container.ID, RegistryDigest: r.RegistryDigest})
	if err != nil {
		return nil, err
	}
	switch {
	case byID == nil:
		return byName, nil
	case byName == nil:
		return byID, nil
	case byID.DecidedAt.After(byName.DecidedAt):
		return byID, nil
	default:
		return byName, nil
	}
}

// vulnScanActive reports whether the gate runs a blocking vulnerability scan
// on every candidate. A configured axis whose source is missing or errors
// blocks the apply (fail closed), so this only needs the policy.
func vulnScanActive(gate *verify.Gate) bool {
	if gate == nil || !gate.Policy.Enabled {
		return false
	}
	v := gate.Policy.Vuln
	return v.Mode == verify.ModeBlock && v.BlockThreshold != cve.SeverityUnknown
}

// signatureGateActive reports whether the gate can VERIFY a trusted signature
// and enforces it: enabled, signature axis in block mode, a verifier wired,
// and at least one trusted identity or key.
func signatureGateActive(gate *verify.Gate) bool {
	if gate == nil || !gate.Policy.Enabled || gate.Signature == nil {
		return false
	}
	sp := gate.Policy.Signature
	return sp.Mode == verify.ModeBlock && (len(sp.Identities) > 0 || strings.TrimSpace(sp.Key) != "")
}

// pinnedGate returns a copy of g for a human-pinned digest: a block-mode
// signature axis is downgraded to warn (the pin stands in for the publisher's
// signature, and the miss is still reported as would-block). Every other axis
// is unchanged and still enforces.
func pinnedGate(g *verify.Gate) *verify.Gate {
	pg := *g
	if pg.Policy.Signature.Mode == verify.ModeBlock {
		pg.Policy.Signature.Mode = verify.ModeWarn
	}
	return &pg
}

// withPinnedVerifier returns u, or a shallow copy of u whose verify-before-pull
// gate uses the pinned policy, so the updater's own check agrees with the
// deploy-time gate for a pinned digest. A verifier that is not a *verify.Gate
// is kept as is (fail closed: it may still block).
func withPinnedVerifier(u *updater.Updater) *updater.Updater {
	g, ok := u.Verify.(*verify.Gate)
	if !ok || g == nil {
		return u
	}
	uc := *u
	uc.Verify = pinnedGate(g)
	return &uc
}

// adjustEventActions overrides the Action field on events for which an
// auto-apply attempt was made, so notifications show "Auto-updated" or
// "ROLLBACK" instead of the default "Review needed". Failure-class outcomes
// (blocked by the trust gate, rolled back, failed without rolling back) also
// get their reason prepended to the event Rationale so every channel's body
// says why; the error text is scrubbed and truncated by notifier.FailureReason.
//
// A rollback that itself failed cannot be told apart yet: updater.Result has
// no field for it (rollbackPreserved's return value is discarded), so it is
// reported as an ordinary rollback.
func adjustEventActions(events []notifier.Event, applyMap map[string]applyOutcome) {
	for i, e := range events {
		oc, ok := applyMap[e.Container]
		if !ok {
			continue
		}
		switch {
		case oc.Blocked:
			events[i].Action = types.ActionBlocked
			held := "Held by the deploy-time trust gate; the update was NOT applied."
			if oc.HoldReason != "" {
				held = "Held: " + oc.HoldReason + ". The update was NOT applied."
			}
			events[i].Rationale = withFailureReason(held, e.Rationale)
		case oc.StackSkipped:
			events[i].Action = types.ActionStackSkipped
		case oc.RolledBack:
			events[i].Action = types.ActionRolledBack
			events[i].Rationale = withFailureReason(failureLine("Update failed and was rolled back", oc.Err), e.Rationale)
		case oc.Success:
			events[i].Action = types.ActionAutoUpdated
		case oc.Err != nil:
			// Apply failed with no rollback. The failing stage is unknown
			// (inspect, verify, hook, pull and snapshot errors all precede
			// any change to the service), so do not claim the service is
			// up or down; tell the operator to check.
			events[i].Action = types.ActionFailed
			events[i].Rationale = withFailureReason(didNotCompleteLine(oc.Err), e.Rationale)
		}
	}
}

func didNotCompleteLine(err error) string {
	if reason := notifier.FailureReason(err); reason != "" {
		return "Update did not complete: " + reason + ". Check the container's state."
	}
	return "Update did not complete. Check the container's state."
}

func failureLine(prefix string, err error) string {
	if reason := notifier.FailureReason(err); reason != "" {
		return prefix + ": " + reason
	}
	return prefix + "."
}

func withFailureReason(reason, rationale string) string {
	if rationale == "" {
		return reason
	}
	return reason + "\n" + rationale
}

// pinnedRef returns the ref that must be verified and applied for this scan
// result. It is idempotent: whenever a freshly resolved RegistryDigest is
// available, it ALWAYS reconstructs the pin from the repository + tag +
// RegistryDigest, discarding any digest that may already be present on
// r.Reference. It never trusts a pre-existing "@..." on Reference itself.
//
// Why this matters (self-pinning feedback loop): applying an update
// rewrites the running container's Config.Image to a digest-pinned value
// (internal/updater/updater.go's NewCreateConfigFromInspect via
// internal/docker/write.go). On the NEXT scan, registry.Parse splits that
// image back into a Reference whose Digest is now the (increasingly
// stale) PREVIOUSLY-applied digest, while Tag is still populated -- so
// the container remains apply-eligible. A pinnedRef that bailed out just
// because the incoming ref already contained "@" would keep re-verifying
// and re-pulling that STALE digest forever: PullImage pulls the digest
// that's already running, the container is recreated identical, and the
// pipeline reports ActionApplied/AutoUpdated even though nothing changed.
// Containers would silently stop receiving security updates while the
// audit trail and notifications kept claiming they were patched.
//
// So the digest on r.Reference is never trusted here -- only
// r.RegistryDigest, which the scanner resolves fresh on every scan, is.
// Only when RegistryDigest is empty do we fall back to the unpinned
// r.Reference.String(); the updater refuses non-digest-pinned targets
// when verify is enabled, so this stays fail-closed.
func pinnedRef(r scanner.Result) string {
	if r.RegistryDigest == "" {
		return r.Reference.String()
	}
	ref := r.Reference.FullName()
	if r.Reference.Tag != "" {
		ref += ":" + r.Reference.Tag
	}
	return ref + "@" + r.RegistryDigest
}
