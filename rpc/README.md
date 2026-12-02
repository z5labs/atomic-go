# Atomic RPC clients

`rpc/` holds atomic-go's Go clients for the gRPC contract that `atomicd`
serves. This page says which package to import for the `atomicd` you run, what
an update can break, and why atomic-go stays on major version 0. The contract
itself is described in the [Atomic RPC API reference](../docs/rpc/README.md).

## Two version numbers

Atomic publishes two version numbers:

- **Release tags**, such as `v0.22.1`, version Atomic's software.
- **The contract revision**, the `ContractVersion` enum in `common.proto`,
  versions the gRPC contract. It is 2 today; revision 1 is retired and
  reserved.

Only the contract revision marks wire compatibility. `GetCapabilities`
negotiates it, every other call carries it in the `x-atomic-contract-version`
metadata entry, and a mismatch fails hard in both directions; see
[Version negotiation](../docs/rpc/transport.md#version-negotiation). So
atomic-go names its RPC packages after the contract revision, not after
Atomic's release tags.

## The policy

### `rpc/vN` is the client for contract revision N

`rpc/vN` holds the Go client for Atomic contract revision N. It is generated
from a libatomic commit whose `ContractVersion` enum's highest value is
`CONTRACT_VERSION_N`.

The first tree is `rpc/v2`. There is no `rpc/v1`, because revision 1 is
retired upstream.

### One module, the version in the package path

The version is part of the package path inside the one atomic-go module, as
with [`encoding/json/v2`](https://pkg.go.dev/encoding/json/v2) and
[`math/rand/v2`](https://pkg.go.dev/math/rand/v2). There are no nested
modules and no per-package tags: you import
`github.com/z5labs/atomic-go/rpc/v2` from the same module version as the rest
of atomic-go.

### A revision's code changes in place

Within a revision, each Atomic release moves `rpc/vN`'s pin to a newer
libatomic commit, and its generated code changes in place. That includes
changes that break the Go API: a renamed field, a removed message, a changed
type. Those breaks come from Atomic, not from design choices made here.

The change that brings one in says so, with Conventional Commits' `!` and a
`BREAKING CHANGE:` footer naming what Atomic changed and what it breaks in the
Go API:

```text
feat(<issue>)!: move rpc/v2's pin to atomic <release>

BREAKING CHANGE: <what Atomic changed in the contract, and which generated
Go identifiers it renames, removes or retypes>
```

Nobody has to watch Atomic's tags for this.
[`.github/workflows/atomic-release.yaml`](../.github/workflows/atomic-release.yaml)
checks once a day, and when Atomic releases it opens a pull request that moves
`rpc/v2`'s pin and regenerates it. The pull request lists the Go API changes
`apidiff` found, and its title carries `!` and its body a `BREAKING CHANGE:`
footer when one of them is incompatible. A release that speaks a newer
revision gets an issue asking for the new tree instead.

### atomic-go stays on v0

Because a revision's Go API can break with any Atomic release, atomic-go stays
on major version 0 while it ships `rpc/vN`. Under semantic versioning a v0
module may break its API in any release, which is the promise atomic-go can
actually keep.

Before atomic-go tags v1.0.0, `rpc/` moves to its own module. Import paths
don't change: `github.com/z5labs/atomic-go/rpc/v2` stays
`github.com/z5labs/atomic-go/rpc/v2`.

### A new revision adds a tree and freezes the old one

When Atomic publishes revision N+1, a new `rpc/v(N+1)` tree is added beside
the old one, and `rpc/vN` stops moving at its last pin. It is not updated
again, because no newer libatomic commit speaks revision N.

Removing a frozen tree takes its own story.

### Which libatomic commit is authoritative

Each `rpc/vN` names its own pin: the libatomic commit its code was generated
from. That pin is authoritative for that tree. It is recorded in
`rpc/vN/proto/README.md`, beside the protos vendored from that commit, with
the steps to move it; `go generate ./rpc/...` regenerates every tree's
`atomicpb` package from its vendored protos.

The [Atomic RPC API reference](../docs/rpc/README.md) under `docs/rpc/` is
pinned separately and may describe a different libatomic commit. Where the
two disagree, the tree's pin says what the client speaks, and the reference
is behind or ahead of it.

## Known limitation: one `rpc/vN` per binary

Every revision of Atomic's contract uses the proto package `atomic`, and
protobuf-go registers each generated message in a process-wide registry when
its package initializes, refusing duplicates; see protobuf-go's
[namespace-conflict FAQ](https://protobuf.dev/reference/go/faq/#namespace-conflict).

One binary can therefore link only one `rpc/vN`. It also cannot link any other
generated copy of Atomic's protos, such as one a consumer generated for
itself. A program that needs to speak two revisions has to do so from two
processes.

## Moving from stubs you generate yourself

Some projects, such as the doc editor proof of concept, generate their own Go
stubs from Atomic's protos and talk to `atomicd` through them. To move one onto
`rpc/v2`:

1. **Delete your generated copy in the same change that imports `rpc/v2`.**
   Both register the proto package `atomic`, so a binary that links both
   panics at startup; see the limitation above. There is no build in which
   both can live side by side.
2. **Switch your imports to
   [`rpc/v2/atomicpb`](v2/atomicpb).** It holds the same messages and
   service clients, generated from the libatomic commit named in
   [`rpc/v2/proto/README.md`](v2/proto/README.md). Build each generated client
   on an `*rpc.Conn` from `rpc.New`, as the [top-level
   README](../README.md#calling-atomicd-over-grpc) shows.
3. **Drop what the `Conn` now does for you:**
   - your own `x-atomic-contract-version` header and `GetCapabilities`
     check, because the `Conn` negotiates contract revision 2 before the
     first call and sends the header on every call that needs it;
   - your own request IDs, because the `Conn` fills in every mutation's
     `RequestMeta.request_id` it finds unset on a unary call, and leaves
     alone one you set;
   - your own parsing of the `atomic:<CODE>: ` prefix on status messages.
     Every call that fails with a gRPC status fails with an `*rpc.Error`
     instead; classify it with `rpc.CodeOf(err)`, or with `errors.As` when
     you need its message or `ErrorInfo`.

The package documentation of
[`rpc/v2`](https://pkg.go.dev/github.com/z5labs/atomic-go/rpc/v2) describes each
of these in full, and the [Atomic RPC API reference](../docs/rpc/README.md)
describes the contract they implement.
