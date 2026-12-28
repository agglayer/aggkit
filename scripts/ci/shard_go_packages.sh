#!/usr/bin/env bash
# Prints the Go packages of a component that one shard of its unit tests runs, one import path per line.
#
#   shard_go_packages.sh <component> <index> <total>      (index starts at 0)
#
# Every package goes to one shard: from the slowest to the fastest, each to the shard with the least work so far. The
# times are the ones in go_package_weights.tsv, and a package that is not there counts as DEFAULT_MS. The same packages
# and weights always give the same shards.
#
# It fails, and prints no package, when the arguments or the weights are wrong, when the packages cannot be listed and
# when a shard would be empty.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WEIGHTS="${GO_PACKAGE_WEIGHTS:-$HERE/go_package_weights.tsv}"
DEFAULT_MS=1000

fail() { echo "shard_go_packages: $*" >&2; exit 1; }

[ $# -eq 3 ] || fail "usage: shard_go_packages.sh <component> <index> <total>"
component=$1 index=$2 total=$3

case "$component" in
  aggkit | ger_validator_signer) ;;
  *) fail "unknown component '$component'" ;;
esac
number='^(0|[1-9][0-9]{0,3})$'
[[ $index =~ $number ]] || fail "the index is not a number: '$index'"
[[ $total =~ $number ]] || fail "the total is not a number: '$total'"
[ "$total" -ge 1 ] || fail "the total has to be at least 1"
[ "$index" -lt "$total" ] || fail "the index $index is out of range: there are $total shards, from 0"
[ -r "$WEIGHTS" ] || fail "cannot read $WEIGHTS"

weights=$(awk -F '\t' '
  /^#/ || /^$/ { next }
  NF != 2 || $1 !~ /^[^ ]+$/ || $2 !~ /^[1-9][0-9]*$/ || length($2) > 9 {
    print "line " FNR " is not <import path><tab><milliseconds>: " $0 > "/dev/stderr"; bad = 1; next
  }
  $1 in seen { print "line " FNR " repeats " $1 > "/dev/stderr"; bad = 1; next }
  { seen[$1] = 1; print }
  END { exit bad }
' "$WEIGHTS") || fail "$WEIGHTS is not valid"

packages=$(cd "$ROOT/$component" && go list ./...) || fail "cannot list the packages of $component"
[ -n "$packages" ] || fail "$component has no packages"
count=$(wc -l <<<"$packages")
[ "$total" -le "$count" ] || fail "$total shards for the $count packages of $component: some would be empty"

awk -F '\t' -v default_ms="$DEFAULT_MS" '
  NR == FNR { ms[$1] = $2; next }
  { print (($1 in ms) ? ms[$1] : default_ms) "\t" $1 }
' <(printf '%s\n' "$weights") <(printf '%s\n' "$packages") |
  LC_ALL=C sort -t "$(printf '\t')" -k1,1nr -k2,2 |
  awk -F '\t' -v index_="$index" -v total="$total" '
    {
      least = 0
      for (i = 1; i < total; i++) if (load[i] + 0 < load[least] + 0) least = i
      load[least] += $1
      if (least == index_) print $2
    }
  '
