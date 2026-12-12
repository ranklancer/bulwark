# Design note: floating tags are not automatically SAFE

Status: implemented (v1 unit U10g, finding H4 of the full-fleet sweep). Component: `internal/classifier` (`floating.go`), `internal/scanner` (version hand-off), `internal/registry` (`imageversion.go`).

## Problem

The scanner compares a container's tag with the same tag in the registry. When only the digest moves, the classifier reported `digest` ("rebuilt without a version bump"), which the default policy maps to SAFE.

That is true for a patch-precise tag such as `1.2.3`: a new digest there is a rebuild of the same release. It is false for a floating tag. `postgres:16`, `nextcloud:stable`, `node:lts` and `alpine:3.19` all move to new upstream releases under the same name. Before this change `nextcloud:stable` going from 29 to 30 was auto-applied as SAFE, migrated data in place, and passed health. A false SAFE is the failure bulwark exists to prevent.

## Decision

A tag is **patch-precise** when it parses as a full `major.minor.patch` version, optionally with a pre-release or `-lsN` suffix. Every other tag **floats** (`16`, `16.3`, `stable`, `lts`, `3.19-alpine`, `sha-…`). `latest` keeps its own policy row and is unchanged.

A digest change on a floating tag is judged on evidence of what each digest contains: the `org.opencontainers.image.version` label in the image config of the running digest and the candidate digest. The scanner reads both from the registry. Every manifest, index and config body is checked against the digest that named it, so a registry cannot answer with a different image's version.

| Evidence | Kind | Risk |
|---|---|---|
| Both labels name the same version | `digest` (or `lsio-rebuild` for a trusted rebuilder) | the Digest policy row (default SAFE) |
| Same number of numeric components, at least two, all equal except the last, the last strictly greater, no suffix other than `-lsN` | `patch` | the stricter of the Patch and Digest rows (default SAFE) |
| Anything else: a label missing or unreadable, non-numeric, a minor or major move, a downgrade, a change in component count, a pre-release or variant suffix, a label that contradicts the tag's own numeric prefix (`16` with `15.x`) | `digest` | the stricter of the Digest row and REVIEW |

The check fails closed: only the two shapes it can positively recognise are allowed through. Release-note keywords still ratchet the result upward afterwards, and stack and label overrides still apply on top. No policy row is ever lowered by this check.

`Classify` without evidence (the DIUN webhook and the `classify` CLI) treats every floating digest change as unproven, so it is REVIEW there too.

## Trade-offs

- **Two-component versions count as patch-shaped.** PostgreSQL numbers its patch releases `16.3`, `16.4`, so `16.3` to `16.4` must be a patch bump. A project that uses two components as `major.minor` gets the same answer. The tag-prefix check narrows this (a tag `16` only matches labels that start with `16.`), and an operator who wants stricter handling sets `risk_override: review` for that container or stack.
- **Many images carry no version label.** Docker Official Images (`postgres`, `nextcloud` and others) set no `org.opencontainers.image.version` label; they record the version only in an environment variable such as `PG_VERSION`. Their floating tags are therefore always REVIEW. That is the intended fail-closed outcome and matches the maintainer's rule that an update that cannot be proven safe waits for review. Reading other sources (environment variables, release notes) is possible later, and would be a separate classifier change with its own note.
- **Cost.** Version reads happen only for a floating tag with a pending digest change: up to three small registry reads per digest (index, platform manifest, config), two digests per container. Precise tags and unchanged digests cost nothing extra.
- **Platform choice.** For a multi-arch index the `linux/<bulwark's architecture>` entry is read, else the first real platform. The version label is normally the same on every platform of one index.
