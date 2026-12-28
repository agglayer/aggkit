#!/usr/bin/env bash
# Tests shard_go_packages.sh: with a stub `go` and small weights files, and then with the real packages and weights of
# both components, which needs the Go of the go.mod files. SKIP_LIVE=true leaves out the second part.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SHARD="$HERE/shard_go_packages.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

mkdir "$TMP/bin"
cat > "$TMP/bin/go" <<'STUB'
#!/usr/bin/env bash
[ "$*" = "list ./..." ] || { echo "stub go: unexpected: $*" >&2; exit 2; }
cat "$PACKAGES"
exit "${GO_STATUS:-0}"
STUB
chmod +x "$TMP/bin/go"
export PACKAGES="$TMP/packages" GO_PACKAGE_WEIGHTS="$TMP/weights"

failed=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; failed=1; }

# stubbed ARGS...: runs the script with the stub go
stubbed() { PATH="$TMP/bin:$PATH" bash "$SHARD" "$@" 2> "$TMP/stderr"; }

# expect_shards NAME TOTAL SHARD...: each SHARD is the list of packages of one shard, separated by spaces
expect_shards() {
  local name=$1 total=$2 index=0 got want
  shift 2
  for want in "$@"; do
    if ! got=$(stubbed aggkit "$index" "$total"); then
      fail "$name: shard $index fails: $(cat "$TMP/stderr")"
      return
    fi
    got=$(tr '\n' ' ' <<<"$got")
    if [ "${got% }" != "$want" ]; then
      fail "$name: shard $index is '${got% }' and not '$want'"
      return
    fi
    index=$((index + 1))
  done
  pass "$name"
}

# expect_error NAME MESSAGE ARGS...: the script fails with the message and prints no package
expect_error() {
  local name=$1 message=$2 out
  shift 2
  if out=$(stubbed "$@"); then fail "$name: it does not fail"; return; fi
  if [ -n "$out" ]; then fail "$name: it prints '$out'"; return; fi
  if ! grep -qF -- "$message" "$TMP/stderr"; then fail "$name: the error is '$(cat "$TMP/stderr")'"; return; fi
  pass "$name"
}

printf '%s\n' m/a m/b m/c m/d m/e > "$PACKAGES"
printf '# comment\n\nm/a\t100\nm/b\t5000\nm/c\t3000\nm/d\t3000\nm/gone\t9000\n' > "$GO_PACKAGE_WEIGHTS"

expect_shards "one shard has every package" 1 "m/b m/c m/d m/e m/a"
# b (5000) to 0, c and d (3000 each) to 1, e (unknown, 1000) to 0, and a to 0 because both have 6000
expect_shards "the slowest packages first, ties to the first shard" 2 "m/b m/e m/a" "m/c m/d"
expect_shards "as many shards as packages" 5 "m/b" "m/c" "m/d" "m/e" "m/a"
printf '%s\n' m/e m/c m/a m/d m/b > "$PACKAGES"
expect_shards "the order of the list does not matter" 2 "m/b m/e m/a" "m/c m/d"
: > "$GO_PACKAGE_WEIGHTS"
expect_shards "without weights every package counts the same" 2 "m/a m/c m/e" "m/b m/d"

expect_error "no arguments" "usage:"
expect_error "an argument is missing" "usage:" aggkit 0
expect_error "too many arguments" "usage:" aggkit 0 1 2
expect_error "unknown component" "unknown component" sdk 0 1
expect_error "path as component" "unknown component" ../aggkit 0 1
expect_error "empty index" "the index is not a number" aggkit "" 1
expect_error "negative index" "the index is not a number" aggkit -1 1
expect_error "index with letters" "the index is not a number" aggkit 1x 2
expect_error "index with a leading zero" "the index is not a number" aggkit 00 1
expect_error "decimal total" "the total is not a number" aggkit 0 1.5
expect_error "no shards" "the total has to be at least 1" aggkit 0 0
expect_error "index equal to the total" "out of range" aggkit 2 2
expect_error "more shards than packages" "some would be empty" aggkit 0 6

GO_STATUS=1 expect_error "go list fails after printing packages" "cannot list the packages" aggkit 0 1
: > "$PACKAGES"
expect_error "go list prints nothing" "has no packages" aggkit 0 1
printf '%s\n' m/a m/b > "$PACKAGES"

for line in 'm/a' 'm/a 100' 'm/a\t' 'm/a\t0' 'm/a\t-5' 'm/a\t1.5' 'm/a\tfast' 'm/a\t1\t2' '\t100'; do
  printf '%b\n' "$line" > "$GO_PACKAGE_WEIGHTS"
  expect_error "malformed weight '$line'" "is not valid" aggkit 0 1
done
printf 'm/a\t1\nm/b\t2\nm/a\t1\n' > "$GO_PACKAGE_WEIGHTS"
expect_error "repeated weight" "repeats m/a" aggkit 0 1
rm "$GO_PACKAGE_WEIGHTS"
expect_error "no weights file" "cannot read" aggkit 0 1

if [ "${SKIP_LIVE:-false}" != true ]; then
  unset GO_PACKAGE_WEIGHTS
  for component in aggkit ger_validator_signer; do
    if ! (cd "$ROOT/$component" && go list ./...) | LC_ALL=C sort > "$TMP/all"; then
      fail "$component: go list"
      continue
    fi
    for total in 1 2 3 5; do
      name="$component in $total: every package once"
      : > "$TMP/union"
      for ((index = 0; index < total; index++)); do
        bash "$SHARD" "$component" "$index" "$total" > "$TMP/shard" || fail "$name: shard $index fails"
        [ -s "$TMP/shard" ] || fail "$name: shard $index is empty"
        cat "$TMP/shard" >> "$TMP/union"
      done
      if LC_ALL=C sort "$TMP/union" | cmp -s - "$TMP/all"; then pass "$name"; else fail "$name"; fi
    done
  done
fi

exit "$failed"
