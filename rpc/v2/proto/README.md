# Atomic's contract, revision 2

`atomic/` here is Atomic's gRPC contract, copied verbatim. Nothing under it is
edited in this repository. `rpc/v2/atomicpb` is generated from it.

## The pin

| | |
|---|---|
| Repository | [atomicdotdev/atomic](https://github.com/atomicdotdev/atomic) |
| Tag | `v0.22.1` |
| Commit | [`bf9893adb57dccbaa8f7e14277e02d060d74bf53`](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/proto/atomic) |
| Source path | `libatomic/proto/atomic/` |
| License | Apache-2.0, [`LICENSE`](LICENSE), copied from the same commit |

This pin is authoritative for `rpc/v2`: it is the contract the generated code
speaks. See [`rpc/README.md`](../../README.md#which-libatomic-commit-is-authoritative).

## Moving the pin

`.github/workflows/atomic-release.yaml` does this for you. Once a day it
compares Atomic's newest stable release with the tag above, and when Atomic is
ahead it runs the steps below in `rpc/propose-update.sh` and opens a pull
request from the `atomic-release/rpc-v2` branch, listing the Go API changes
`apidiff` found. If the release speaks a newer contract revision, it opens an
issue asking for the new tree instead. Run it from the Actions tab with
`dry_run` ticked to see what it would do. The steps below are for moving the
pin by hand.

Only move it to a libatomic commit whose `ContractVersion` enum's highest value
is still `CONTRACT_VERSION_2`. A commit that adds revision 3 gets a new
`rpc/v3` tree instead; see [`rpc/README.md`](../../README.md).

From the repository root:

1. Fetch Atomic at the new tag and note the commit it points at:

   ```sh
   git clone --depth 1 --branch <tag> https://github.com/atomicdotdev/atomic.git /tmp/atomic
   git -C /tmp/atomic rev-parse HEAD
   ```

2. Replace the vendored tree and the license with that commit's:

   ```sh
   rm -rf rpc/v2/proto/atomic
   cp -R /tmp/atomic/libatomic/proto/atomic rpc/v2/proto/atomic
   cp /tmp/atomic/LICENSE rpc/v2/proto/LICENSE
   ```

3. Update the tag and the full commit SHA in the table above.
4. Regenerate: `go generate ./rpc/...`. It deletes every `*.pb.go` in
   `rpc/v2/atomicpb` first, so a file Atomic no longer generates goes too.
5. Run the verify list in CLAUDE.md, including `./rpc/check-generated.sh`.
6. Read the diff of `rpc/v2/atomicpb`. If a generated Go identifier was
   renamed, removed or retyped, the commit takes `!` and a `BREAKING CHANGE:`
   footer, as `rpc/README.md` describes. `apidiff`, pinned in
   `rpc/tools.mod`, lists those changes:

   ```sh
   # before step 2
   go tool -modfile=rpc/tools.mod apidiff -w /tmp/atomicpb.export github.com/z5labs/atomic-go/rpc/v2/atomicpb
   # after step 4
   go tool -modfile=rpc/tools.mod apidiff /tmp/atomicpb.export github.com/z5labs/atomic-go/rpc/v2/atomicpb
   ```

## How it is generated

`rpc/v2/generate.go` holds the `go:generate` directives. They run
[buf](https://buf.build) with `rpc/v2/buf.yaml` and `rpc/v2/buf.gen.yaml`,
and buf runs `protoc-gen-go` and `protoc-gen-go-grpc`. No system-installed
`protoc` or plugin is used: all three are `tool`s pinned in `rpc/tools.mod`,
beside `apidiff`, which moving the pin uses. All four run with
`go tool -modfile=rpc/tools.mod`, so their dependencies stay out of
atomic-go's own `go.mod` and out of every consumer's module graph.

To move a generator's version:

```sh
go get -modfile=rpc/tools.mod -tool <module>/cmd/<tool>@<version>
```

`google.golang.org/protobuf` in `go.mod` should then be at least the version
`protoc-gen-go` comes from in `rpc/tools.mod`, because generated code needs a
runtime at least as new as its generator.
