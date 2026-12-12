#!/usr/bin/env bash
# Negative test for the commit-identity check (scripts/commit-identity-check.sh).
#
# This suite exists because the commit-identity gate used to accept any email
# merely ENDING in @users.noreply.github.com: the old pattern
# `^noreply@github\.com$|@users\.noreply\.github\.com$` had a second
# alternative that was unanchored on the left and required no `<numeric-id>+`
# prefix, so `caradon-agent@users.noreply.github.com` (a well-shaped but
# unprovisioned address that resolves to no account) passed, and so would
# `attacker@users.noreply.github.com`.
#
# The class-H specimen below is the negative fixture. If the check ever
# regresses to accepting it, THIS TEST FAILS.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check="$here/commit-identity-check.sh"

fail=0

# run_check <email> -> 0 if the check ACCEPTS the email, nonzero otherwise.
run_check() {
  printf 'deadbeef %s %s\n' "$1" "$1" | bash "$check" >/dev/null 2>&1
}

expect_accept() {
  local email="$1"
  if run_check "$email"; then
    echo "PASS (accept) : $email"
  else
    echo "FAIL: expected ACCEPT but check REJECTED: $email" >&2
    fail=1
  fi
}

expect_reject() {
  local email="$1"
  if run_check "$email"; then
    echo "FAIL: expected REJECT but check ACCEPTED: $email  (defect live)" >&2
    fail=1
  else
    echo "PASS (reject) : $email"
  fi
}

# Positive fixtures — provisioned GitHub noreply addresses (numeric id + name).
expect_accept "325855022+caradon-harness@users.noreply.github.com"
expect_accept "43620530+ranklancer@users.noreply.github.com"

# GitHub App bot identities (Dependabot, Renovate app, review bots).
expect_accept "49699333+dependabot[bot]@users.noreply.github.com"
expect_accept "29139614+renovate[bot]@users.noreply.github.com"
expect_accept "41898282+github-actions[bot]@users.noreply.github.com"

# Legacy generic GitHub noreply address (used by GitHub for web-flow merges).
expect_accept "noreply@github.com"

# NEGATIVE fixture — class-H specimen: unregistered @users.noreply.github.com
# address. No numeric-id prefix; resolves to no account. The unfixed pattern
# accepts it; the fixed pattern must reject it.
expect_reject "caradon-agent@users.noreply.github.com"

# NEGATIVE — arbitrary attacker-shaped address, same defect shape.
expect_reject "attacker@users.noreply.github.com"

# NEGATIVE — the id prefix must be a NUMBER, not arbitrary text.
expect_reject "attacker+caradon-harness@users.noreply.github.com"

# NEGATIVE — the username side must not be empty.
expect_reject "325855022+@users.noreply.github.com"

# NEGATIVE — "[bot]" only counts as a suffix with the numeric-id prefix.
expect_reject "dependabot[bot]@users.noreply.github.com"
# NEGATIVE — "[bot]" must be the exact suffix, not embedded or repeated.
expect_reject "1+evil[bot]x@users.noreply.github.com"
expect_reject "1+evil[bot][bot]@users.noreply.github.com"
expect_reject "1+[bot]@users.noreply.github.com"
# NEGATIVE — trailing junk after the domain stays rejected.
expect_reject "1+evil[bot]@users.noreply.github.com.example.com"

# NEGATIVE — Unicode look-alikes must not case-fold onto ASCII under a
# UTF-8 locale. Built from escapes so the literal addresses never appear in
# the tree (the PII scan would flag them): U+0131 dotless i, U+017F long s.
dotless_i="$(printf '\304\261')"
long_s="$(printf '\305\277')"
at="@"
LC_ALL=C.UTF-8 expect_reject "1+a${at}users.noreply.g${dotless_i}thub.com"
LC_ALL=C.UTF-8 expect_reject "1+a${at}user${long_s}.noreply.github.com"
LC_ALL=C.UTF-8 expect_reject "noreply${at}g${dotless_i}thub.com"
LC_ALL=C.UTF-8 expect_reject "1+${dotless_i}${at}users.noreply.github.com"

# NEGATIVE — an empty commit range is a failure, not a pass.
if printf '\n' | bash "$check" >/dev/null 2>&1; then
  echo "FAIL: expected REJECT on empty input but check ACCEPTED" >&2; fail=1
else
  echo "PASS (reject) : <empty input>"
fi

if [ "$fail" -ne 0 ]; then
  echo "commit-identity negative test: FAILED" >&2
  exit 1
fi
echo "commit-identity negative test: OK"
