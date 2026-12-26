#!/bin/sh
# The server's Go tests, in three shards for CI (.github/workflows/ci.yml):
#   scripts/ci-go-test.sh 1|2|3
#   scripts/ci-go-test.sh --list 1|2|3   print the shard's packages only
# Shards 1 and 2 name the slowest packages; shard 3 is every other one, so a
# new package is tested without a change here (and a renamed one of the lists
# fails the run). Every test runs: -count=1 keeps a cached result from
# standing in for one.
set -eu
cd "$(dirname "$0")/.."

SHARD_1='./internal/optimize ./internal/library ./internal/channels ./internal/jellyfin'
SHARD_2='./internal/media ./internal/api ./internal/voclean'

list=
if [ "${1:-}" = --list ]; then
	list=1
	shift
fi
# shellcheck disable=SC2086 # the lists are words
case "${1:-}" in
1) pkgs=$(go list $SHARD_1) ;;
2) pkgs=$(go list $SHARD_2) ;;
3)
	named=$(go list $SHARD_1 $SHARD_2)
	all=$(go list ./...)
	pkgs=$(printf '%s\n' "$all" | grep -vxF "$named")
	;;
*) echo "usage: ci-go-test.sh [--list] 1|2|3" >&2; exit 2 ;;
esac
if [ -n "$list" ]; then
	printf '%s\n' "$pkgs"
	exit 0
fi
# -p 2, not one package per core: within a package the tests already run in
# parallel, and many wait on real processes and timeouts.
# shellcheck disable=SC2086
exec go test -count=1 -p 2 $pkgs
