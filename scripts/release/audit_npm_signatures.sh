#!/usr/bin/env bash
# Checks the registry signatures (and the provenance, where there is one) of the
# dependencies of a package tarball, the way a consumer gets them: the tarball is
# installed into an empty project with npm and `npm audit signatures` verifies the
# installed tree. The workspace itself is installed by pnpm, whose layout the
# npm audit can not read, so the audit looks at the package as it is published.
# No script of any dependency runs (--ignore-scripts).
#
# The install resolves the dependencies fresh, the way npm does for a consumer: it does not use pnpm-lock.yaml and it does
# not honour minimumReleaseAge. So the audit covers what a consumer would get today, which is not necessarily the tree
# that was tested and built; the registry signatures (and the provenance, where there is one) of that tree are what it
# verifies.
#
# Usage: audit_npm_signatures.sh <package.tgz>
# Exit:  0 when every installed package has a valid registry signature, 1 otherwise.
set -euo pipefail

tarball="${1:?usage: audit_npm_signatures.sh <package.tgz>}"
[ -f "$tarball" ] || { echo "::error::$tarball does not exist"; exit 1; }
tarball="$(cd "$(dirname "$tarball")" && pwd)/$(basename "$tarball")"

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
cd "$dir"
npm init --yes >/dev/null
npm install --ignore-scripts --no-audit --no-fund --omit=dev "$tarball"
npm audit signatures
