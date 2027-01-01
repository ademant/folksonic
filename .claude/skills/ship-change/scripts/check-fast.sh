#!/bin/bash
# The same checks as "make check" (build, vet, gofmt, all tests), run side by
# side, with the tests of internal/server split into shards. For a machine with
# plenty of memory; on a small one it hands over to "make check".
#
#   check-fast.sh           prints ALL-OK, or FAILED with the failing output
#   SHARDS=4 check-fast.sh  number of shards, default 6
set -u
cd "$(git rev-parse --show-toplevel)" || exit 1
[ -x "$HOME/.local/go/bin/go" ] && export PATH="$HOME/.local/go/bin:$PATH"

avail=$(awk '/^MemAvailable/ {print int($2 / 1024)}' /proc/meminfo)
if [ "$avail" -lt 8000 ]; then
	echo "only ${avail} MB available: running make check"
	exec make check
fi
export GOFLAGS= GOGC=

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fail=0
go build ./... || exit 1
bad=$(gofmt -l .)
[ -n "$bad" ] && { echo "gofmt needed: $bad"; fail=1; }

go vet ./... >"$T/vet" 2>&1 & vet=$!
go test $(go list ./... | grep -v '/internal/server$') >"$T/rest" 2>&1 & rest=$!
go test -c -o "$T/server.test" ./internal/server || exit 1
mapfile -t names < <(cd internal/server && "$T/server.test" -test.list '.*')
[ "${#names[@]}" -gt 0 ] || { echo "no server tests found"; exit 1; }

n=${SHARDS:-6}
pids=()
for ((s = 0; s < n; s++)); do
	pat=$(printf '%s\n' "${names[@]}" | awk -v n="$n" -v s="$s" 'NR % n == s' | paste -sd'|')
	[ -n "$pat" ] || continue
	(cd internal/server && "$T/server.test" -test.run "^($pat)\$" -test.timeout 5m >"$T/shard$s" 2>&1) &
	pids[s]=$!
done

wait "$vet" || { fail=1; cat "$T/vet"; }
wait "$rest" || { fail=1; grep -vE '^ok|no test files' "$T/rest" | tail -80; }
for s in "${!pids[@]}"; do
	wait "${pids[$s]}" || { fail=1; grep -vE ' (INFO|WARN|ERROR) ' "$T/shard$s" | tail -60; }
done
echo "server tests: ${#names[@]}; other packages ok: $(grep -c '^ok' "$T/rest")"
if [ "$fail" = 0 ]; then echo ALL-OK; else echo FAILED; fi
exit "$fail"
