#!/bin/sh
# Fails when any generated file under rpc/ is stale: regenerates every rpc/vN
# tree with `go generate ./rpc/...` and compares rpc/ with a copy taken first.
# The comparison is of the whole tree, so a generated file that changed, one
# that is missing and one that should have been deleted all fail it.
#
# Run it from the repository root. It leaves the regenerated files in place,
# so after a failure the working tree already holds the fix.
set -eu

before="$(mktemp -d)"
trap 'rm -rf "$before"' EXIT

cp -R rpc "$before/rpc"

# When regeneration deletes a stale file, `go generate` can go on to report
# that file missing as it reaches the generated package; the tree is already
# correct by then, so the comparison below is still made and decides.
generated=0
go generate ./rpc/... || generated=$?

if ! diff -r "$before/rpc" rpc; then
	echo 'check-generated: rpc/ was stale; the regenerated files above are now in the working tree' >&2
	exit 1
fi
if [ "$generated" -ne 0 ]; then
	echo 'check-generated: go generate ./rpc/... failed' >&2
	exit "$generated"
fi
