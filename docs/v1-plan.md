# Bulwark v1 plan: definition of done and work breakdown

Status: **proposal, awaiting maintainer approval.** Section 6 decisions accepted
by the maintainer on 2026-12-12. Written 2026-12-12 against
`main` at `ea92a3d`. Nothing here is merged policy until the maintainer approves
the pull request that adds it.

## 1. What v1 means

v1 is the first release the maintainer will run unattended on their own Docker
hosts and recommend to others. It is a **successor to Watchtower's purpose**
(Watchtower was archived on 2025-12-17) plus the supply-chain trust gate that
neither Watchtower nor DIUN has.

Scope boundaries (decided):

- **Admission gate for Docker and Compose hosts.** No Kubernetes admission
  webhook, no Swarm, Nomad or containerd providers.
- **Agents and MCP may read, explain and dry-run.** Approve, pin and
  break-glass stay on a channel only the maintainer controls; no agent-facing
  surface can reach them.
- **Trust for publishers that do not sign:** every update is scanned; a digest
  is pinned only after the maintainer reviews it; an unpinned update stays
  REVIEW and never auto-applies.

Portability (decided):

| Tier | Platforms | Promise |
|---|---|---|
| 1 | Linux amd64, Docker Engine 25+ (API 1.44+), Compose v2, rootful | Tested in CI (Ubuntu) and in production (TrueNAS SCALE) |
| 2 | Rootless Docker, arm64, Docker Desktop / OrbStack / Colima on macOS | Best effort; bug reports accepted |
| 3 | Podman, Windows | Untested; bulwark refuses a runtime it does not recognise |

Bulwark negotiates the Docker API version and finds the Docker connection the
way the `docker` CLI does (`DOCKER_HOST`, then the current context, then the
default socket).

## 2. Definition of done

v1 ships when **all** of the following hold. Each line names the unit that
produces its evidence.

**A. Hardened**

1. `make gate-full`, `make smoke`, gitleaks, the PII check, `make sec` and
   `make vuln` all run on every pull request and are green on `main`
   (U01, U02).
2. Every configuration key and label bulwark documents has a consumer, and
   setting one that has none is a startup error, not a silent no-op (U03).
3. The four safety defects are fixed with regression tests: container
   overrides and their hooks are honoured (U05); failed and rolled-back updates
   notify at every risk level (U06); Docker calls have per-operation timeouts
   and a failed stop leaves the service running (U07); `network_mode:
   service:X` dependents are restarted or the update is held for review (U09).
4. An independent correctness sweep has run over the update, rollback,
   notify and config paths, and every finding is fixed or explicitly accepted
   by the maintainer (U04).
5. A final adversarial review of everything merged since `ea92a3d` finds no
   open blocker (U22).

**B. Feature parity** with the combined feature set of Watchtower and DIUN,
minus the items listed as out of scope in the README and the two items moved
after v1 in section 6 (U11 to U13, U16, U17), plus the read-only MCP surface
(U18).

**C. Proven in production**

1. A release candidate built by the release workflow, signed, with SBOM and
   provenance (U21), runs on the maintainer's TrueNAS host for **28
   consecutive days** with no manual intervention in bulwark itself.
2. During those 28 days bulwark applies real updates, and at least one
   rollback is **exercised** (a deliberate drill on a sacrificial service is
   acceptable, and a natural one counts too).
3. **Any bad rollback fails the soak** and restarts the clock after the fix.
   A bad rollback is one that leaves a service down, on the wrong image, or
   with its data not restored to the pre-update snapshot.
4. **What restarts the clock:** only a change to code that decides or
   performs an update (classify, verify, snapshot, apply, rollback, notify).
   Docs, CI, the MCP surface and the dashboard do not. An urgent security fix
   in one of those paths ships mid-soak and extends the clock by 7 days
   instead of restarting it.
5. Evidence is captured by the soak ledger (U20): uptime, cycles, updates
   applied, rollbacks with their outcome, alerts delivered, and disk usage.

**D. Documented**

1. README matches the code: comparison table corrected, CLI table complete,
   badges and module path right, no broken links, roadmap current,
   out-of-scope list explicit, portability tiers stated (U19).
2. A "Coming from Watchtower or DIUN" guide maps every flag and label to its
   bulwark equivalent or says it is out of scope (U19).
3. Only user-facing docs are published: install, configuration, upgrade,
   threat model, platform support, admit gate and pinning. The plan, research,
   perf and design notes are not (U19).

## 3. How the work runs

- **One unit = one thread = one pull request.** Each PR follows
  `.openhands/microagents/repo.md`: Conventional Commits, `make gate-full`
  green, tests with every change, PII-clean, never pushed to `main`, and it
  **waits for the maintainer's approval; agents never merge.**
- **Reviews.** Every PR gets an independent review by a fresh session on a
  model at least as strong as the one that built it, and never by the session
  that wrote it. Security-sensitive units get an Opus adversarial review.
- **Model tiers.** Haiku for mechanical sweeps; Sonnet for building; Opus for
  security, architecture and review.
- **File ownership.** Each unit lists the files it owns. Two units that own the
  same file never run at the same time; the dependency column enforces that.
  Three files are shared hotspots and follow one rule: a unit may add **one
  registration line** to `internal/config/config.go` (the `Config` struct),
  `cmd/bulwark/run.go` (wiring) or `configs/bulwark.example.yaml`, and keeps
  everything else in new files. The later PR rebases. README edits are held for
  U19, except U03, which corrects the example config.
- **Unimplemented keys.** After U03 lands, any key a later unit will implement
  (for example `notifications.shoutrrr`) is a startup error until that unit
  lands and removes it from the "not implemented" list. Nothing advertised is
  ever silently ignored.

## 4. Units in launch order

Waves can start once every dependency in the wave before has merged. Units in
the same wave run in parallel.

### Wave 0: gates and foundations

| ID | Unit | Owns (files) | Depends on | Build / review tier | Acceptance test |
|---|---|---|---|---|---|
| U01 | **CI toolchain alignment** (run together with the repo-settings hardening work). One Go version everywhere (go.mod says 1.25 with toolchain 1.26.5; `ci.yml` jobs still use 1.22; repo.md and the badge say 1.22). Bump the gosec pin to a release that builds on go1.26.5. Run `sec` and `vuln` on pull requests, not only after merge. | `Makefile`, `.github/workflows/ci.yml`, `.github/workflows/expanded.yml`, `.openhands/microagents/repo.md` | none; check required-check names with the repo-settings work | Sonnet / Opus | A PR run shows `sec` and `vuln` jobs; `make tools sec vuln` succeed on go1.26.5; every workflow uses the go.mod version (grep shows no `1.22`). |
| U02 | **Triage and fix gosec and govulncheck findings** so U01's jobs can block. Each finding fixed or suppressed with a written justification. | files named by the findings (capture, store, registry) | U01 | Opus / Opus (fresh session) | `make sec` and `make vuln` exit 0; every suppression has a comment with its reason; the jobs are required. |
| U03 | **Strict configuration.** One validation pass that rejects any set key or label with no consumer, and a "not implemented yet" list for keys later units will wire. Resolve the precedence bugs (`health.timeout` default overriding `--health-timeout`; `schedule.check` default overriding `scan_interval`). Wire the cheap knobs now: `logging.level` / `logging.format`, `health.interval` / `threshold` / `grace_period`, `snapshots.retention`, labels `bulwark.schedule`, `bulwark.health.timeout`, `bulwark.policy.*`, or remove any that are not worth keeping. | `internal/config/*` (new `strict.go`), `internal/docker/labels.go`, `configs/bulwark.example.yaml`, logger setup in `cmd/bulwark/run.go` | none | Sonnet / Opus | Table-driven test: every key in the example config is either consumed (test proves the effect) or on the not-implemented list (test proves startup fails). An unknown key fails startup. |
| U04 | **Wider correctness sweep (read-only).** Adversarial audit of update, rollback, snapshot, notify, scheduler, approval queue and config paths for fail-open and silent-failure defects the earlier review missed. Output: one finding per issue with file:line and a reproducer, each becoming a new unit or folded into an existing one. | none (no code) | none | Opus / maintainer triage | A findings list where every item is proved (test or code path) or labelled inferred; none says "probably fine". |

### Wave 1: safety defects (block the soak)

| ID | Unit | Owns | Depends on | Tier | Acceptance test |
|---|---|---|---|---|---|
| U05 | **Container overrides and their hooks honoured.** `overrides.containers` (glob names) feeds risk override and pre/post-update and rollback hooks, merged with labels in a documented precedence. | `internal/scanner/scanner.go`, `internal/config/override.go`, hook resolution in `cmd/bulwark/apply.go` | U03 | Sonnet / Opus | Test: a `*-db` override with `risk_override: review` turns a SAFE patch into REVIEW; its `pre_update_hook` runs before apply and blocks on failure. The example config's overrides block works as written. |
| U06 | **Failures always notify.** Rolled-back, failed and verify-blocked events bypass `min_level` on every channel; remove the Home Assistant workaround. | `internal/notifier/notifier.go`, `from_scan.go`, `homeassistant.go` | U03 | Sonnet / Opus | Test per channel: a SAFE update that rolls back produces a notification on a channel whose `min_level` is `review`; routine SAFE successes still respect `min_level`. |
| U07 | **Docker timeouts and failed-stop recovery.** Drop the global 30s HTTP timeout; per-operation contexts (stop = container grace period plus margin, pull = streaming with an idle timeout, inspect = short). If stop fails, the old container is left or put back running and the event is a failure. | `internal/docker/client.go`, `internal/docker/write.go`, failure path in `internal/updater/updater.go` | U03 | Sonnet / Opus | Fake-daemon tests: a 90s stop grace period succeeds; a stalled pull fails after the idle timeout; a stop failure leaves the service running and emits a failure event. |
| U08 | **Docker connection and runtime.** API version negotiation (minimum 1.44), connection discovery like the `docker` CLI (`DOCKER_HOST`, current context, default socket), `docker.tls` wired (client certs, CA), and refusal of unrecognised runtimes (Podman and others) with a clear error. | new `internal/docker/connect.go`, `internal/docker/version.go`; `client.go` constructor only | U07 | Sonnet / Opus | Tests against a fake daemon reporting API 1.43 (refused), 1.44 and latest (accepted), a Podman `/version` (refused), a TLS daemon with and without certs, and a context file selecting a non-default socket. |
| U09 | **Shared-network dependents.** Detect containers with `network_mode: container:<id>` or compose `service:X`; after their parent is recreated, restart them in order, health-verify them, and roll back the parent if they fail. Fallback if the restart cannot be verified: hold the update as REVIEW. | new `internal/updater/netdeps.go`, ordering in `cmd/bulwark/apply.go` | U05, U07 | Sonnet / Opus | Integration test: a parent and a dependent sharing its network; updating the parent leaves the dependent running with network access; a dependent that fails health rolls the parent back. |
| U10 | **Fixes from U04.** One unit per finding, sized and tiered when U04 reports. | per finding | U04 | per finding | per finding |

### Wave 2: parity features (run in parallel)

| ID | Unit | Owns | Depends on | Tier | Acceptance test |
|---|---|---|---|---|---|
| U11 | **Old image cleanup.** Opt-in; after a successful health verify, remove the superseded image but keep the one rollback needs until the next successful update; never remove an image another container uses. | new `internal/updater/cleanup.go`, image delete in new `internal/docker/images.go` | U07, U09 | Sonnet / Opus | Test: after two successful updates only the current and previous images remain; a shared image is never removed; a rolled-back update removes nothing. |
| U12 | **Notification services and templates.** Shoutrrr URL format implemented natively (no shoutrrr dependency), first for ntfy, Discord, Slack, email, Gotify, Pushover, Telegram and generic webhooks; user-supplied Go templates for title and body, with a template test command. Other services after v1. | new files in `internal/notifier/` | U06 | Sonnet / Opus | Golden-file tests per service URL; a user template renders every event type; `notify-test` exercises a template. |
| U13 | **Label modes.** Opt-in mode (`bulwark.enable=true` required), per-container monitor-only label, explicit `depends-on` label. | `internal/docker/labels.go`, `internal/scanner/` new file | U03, U05 | Sonnet / Sonnet | Tests: in opt-in mode an unlabelled container is ignored; monitor-only produces a notification and never applies; `depends-on` orders apply. |
| U16 | **Image cooldown.** Minimum image age before an update is eligible, globally and per container; a supply-chain delay, applied before verify. | new `internal/scanner/cooldown.go` | U03 | Sonnet / Opus | Test: an image younger than the cooldown is deferred with a reason; it becomes eligible once old enough. |
| U17 | **Small parity items.** Per-image API trigger (`?image=`), scan jitter, dead-man ping (healthchecks.io style URL after each cycle), include-restarting containers, and an explicit insecure or plain-HTTP registry option that is off by default and logged loudly. Also: a review-queue entry for a new reference (for example a new tag from DIUN) is pre-filled with the scan result, changelog and signature status, so approving it is one action. | `internal/api/` new handler file, new `internal/scheduler/jitter.go`, new `internal/notifier/deadman.go`, registry option in `internal/registry/` | U03 | Sonnet / Opus | One test per item; a new-tag review entry shows all three fields; the insecure-registry option is refused unless the registry is named explicitly. |
| U18 | **Read-only MCP server.** Tools to list containers and pending updates, explain a verdict, show history and audit, and dry-run a scan. No tool can approve, pin, apply or break-glass; those functions are not linked into the MCP surface. Token-scoped, off by default. | new `internal/mcp/`, new `cmd/bulwark/mcp.go` | U03 | Opus / Opus (fresh) | Test enumerates every MCP tool and asserts none reaches a write path (build-time check that the package does not import the approve, pin or apply code); dry-run produces no Docker write calls. |

### Wave 3: proof, docs and release

| ID | Unit | Owns | Depends on | Tier | Acceptance test |
|---|---|---|---|---|---|
| U19 | **Documentation pass.** Correct the Watchtower table (hooks, metrics, labels, templated notifications exist there), CLI table (`admit`, `capture`, `canary`, `pin`), Go badge, module path, the broken "design notes" links (map to `docs/design/decision-*.md`), roadmap, out-of-scope list, portability tiers, the opt-out wording in the compose example, "Coming from Watchtower or DIUN" guide, and the published-docs decision. | `README.md`, `docs/`, `docker-compose.example.yaml` | Waves 1 and 2 | Sonnet / Opus | Link checker finds no broken links; every CLI subcommand in `main.go` appears in the README; every Watchtower flag and label appears in the migration guide. |
| U20 | **Integration matrix and soak kit.** CI end-to-end on Ubuntu against Docker Engine 25 and current: real update, forced health failure, rollback, notification. Soak kit: deployment notes for TrueNAS, a rollback drill on a sacrificial service, a dead-man alert, and a ledger script that records the evidence in section 2C. | `.github/workflows/integration.yml`, `test/integration/`, new `docs/soak.md`, new `scripts/soak-ledger.sh` | Waves 1 and 2 | Sonnet / Opus (pass and fail criteria) | CI job green on both engine versions; the drill run in CI produces a ledger entry marked "rollback exercised, good". |
| U21 | **Release candidate.** Version stamping, signed release artefacts, SBOM and provenance from `release.yml`, `v1.0.0-rc.1` tag process (the maintainer pushes the tag). | `.github/workflows/release.yml`, `docs/release/` | U19, U20 | Sonnet / Opus | A dry run of the release workflow on a branch produces signed artefacts that `cosign verify` accepts, with an SBOM attached. |
| U22 | **Final adversarial review and public scrub.** Fresh Opus review of everything merged since `ea92a3d`, plus the pre-merge PII and secret scrub for a public repo. | none | U21 | Opus | No open blocker; scrub clean. |
| S | **28-day soak** on the maintainer's TrueNAS host (maintainer operated). | n/a | U22 | n/a | Section 2C holds. |

## 5. Parallelism at a glance

- Wave 0: U01, U03, U04 start together; U02 follows U01.
- Wave 1: U05, U06, U07 in parallel once U03 lands; U08 after U07; U09 after U05 and U07; U10 units as U04 reports.
- Wave 2: U12, U13, U16, U17, U18 in parallel once their wave 1 dependencies land; U11 after U09.
- Wave 3: U19 and U20 in parallel; then U21, U22, soak.

Critical path: U03, U07, U09, U11, U19 and U20, U21, U22, soak.

## 6. Decisions (maintainer, 2026-12-12)

1. **Notifications:** shoutrrr's URL format is implemented natively, so
   Watchtower users can reuse their URLs without bulwark depending on a fork of
   an archived project. First services: ntfy, Discord, Slack, email, Gotify,
   Pushover, Telegram, generic webhooks (U12).
2. **Soak clock:** restarts only for changes to classify, verify, snapshot,
   apply, rollback or notify code; an urgent security fix mid-soak extends it
   by 7 days instead (section 2C).
3. **New tags:** a newly discovered tag stays REVIEW until the maintainer pins
   it, patch releases included. The review is pre-filled with the scan result,
   changelog and signature status so approving is one action. This governs
   tags arriving through DIUN in v1 and native discovery after v1.
4. **Published docs:** user-facing only (section 2D).
5. **Moved after v1:** U14 (scope / multiple instances) and U15 (native
   new-tag discovery; DIUN covers it in v1). Their specs stay below for later.

## 7. After v1

| ID | Unit | Owns | Depends on | Tier | Acceptance test |
|---|---|---|---|---|---|
| U14 | **Scope (multiple instances).** A `scope` setting and label so two bulwark instances on one host manage disjoint sets; a lock so one instance never acts on another's containers. | new `internal/scope/`, one filter call in the scanner | U13 | Sonnet / Opus | Test: two instances with scopes A and B each update only their own containers; an unscoped container is handled only by the unscoped instance. |
| U15 | **New-tag discovery.** Watch registries for newer tags (semver, with include/exclude/sort/max), feed them into classify and verify. A new tag is a new reference, so under the trust rule it is REVIEW until pinned. Classifier changes carry tests and a rationale note. | new `internal/registry/tags.go`, new `internal/scanner/tagwatch.go`, classifier rationale note | U03 | Opus / Opus | Fake registry: running `1.2.3` with `1.2.4` and `2.0.0` published offers both with correct risk; neither auto-applies while unpinned; include/exclude filters work. |
