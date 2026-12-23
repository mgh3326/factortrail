#!/usr/bin/env bash
# Run one shard of a package's tests under the race detector.
# usage: test-shard.sh <package> <shard index from 0> <number of shards>
# The compiled test binary lists its own tests, so a new test always lands in
# exactly one shard. LIST_ONLY=1 prints the shard's tests without running them.
set -euo pipefail
package="$1" shard="$2" shards="$3"
((shard >= 0 && shard < shards))
dir="$(go list -f '{{.Dir}}' "$package")"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
go test -race -c -o "$work/package.test" "$package"
cd "$dir"
"$work/package.test" -test.list '.*' | grep -E '^(Test|Example|Fuzz)' >"$work/all"
awk -v i="$shard" -v n="$shards" '(NR - 1) % n == i' "$work/all" >"$work/mine"
test -s "$work/mine"
if [[ "${LIST_ONLY:-}" == 1 ]]; then
  cat "$work/mine"
  exit 0
fi
echo "shard $shard of $shards: $(wc -l <"$work/mine") of $(wc -l <"$work/all") tests"
# go test passes paniconexit0: without it os.Exit(0) in a test ends the run as a pass.
"$work/package.test" -test.paniconexit0 -test.count=1 -test.timeout=10m -test.run "^($(paste -sd'|' "$work/mine"))\$"
