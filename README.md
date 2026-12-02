# atomic-go
A client for working with Atomic repositories in Go

## Documentation

- [Atomic RPC API reference](docs/rpc/README.md): the gRPC contract that libatomic defines and serves, method by method, with every statement cited to the libatomic source.
- [RPC client versioning](rpc/README.md): which `rpc/vN` package to import for the `atomicd` you run, what an update can break, and why atomic-go stays on v0.
- [Atomic remote protocol reference](docs/remote/README.md): the HTTP protocol the Atomic client speaks to a hosted server, request by request, and the V3 change-file format byte by byte, with every statement cited to the atomicdotdev/atomic source.

## Wiring a client at the program's edge

Nothing in this module reaches for the network, the clock or a random source
itself: the program's `main` builds each one and passes it in. A push wires
together like this, and
[`syncflow.ExamplePush`](remote/syncflow/authenticated_test.go) runs the same
wiring against in-memory fakes:

```go
// The machine's network, the one place it is named.
network := host.IPNetwork{} // github.com/z5labs/bedrock/host
base := &http.Transport{DialContext: network.DialTCP}

// Credentials: the identities and keys come from the program's own store.
issuer, err := auth.NewIssuer(store, time.Now, rand.Reader) // crypto/rand

// The project protocol (push, pull, clone). Tokens are minted per request
// for auth.ProjectAudience, and auth.Transport attaches them only to
// requests bound for the project's origin.
proj, _, err := serverurl.ParseProject(rawURL)
bearer, err := issuer.ForRemote(ctx, proj, sel, auth.ProjectAudience(proj))
tr, err := auth.NewTransport(base, bearer, proj.Origin())
client, err := project.New(proj, &http.Client{Transport: tr}, logger, version)
res, err := syncflow.Push(ctx, client, chain, src)

// The management API. It always authenticates as a human, and its tokens
// are for auth.ManagementAudience, the server's apex, even when the request
// goes to an org's host.
srv, err := serverurl.ParseServer("https://atomic.storage", false)
human, ok, err := auth.ResolveForManagement(ctx, store, profileIdentity)
mbearer, err := issuer.ForIdentity(ctx, human, auth.ManagementAudience(srv))
mtr, err := auth.NewTransport(base, mbearer, srv.Apex())
mgmt, err := storage.New(srv.Apex(), &http.Client{Transport: mtr}, logger, version)
```

For an org's management API, build the client and its `auth.Transport` on
`srv.OrgBase(org)` instead, with the same `auth.ManagementAudience(srv)`
token. Errors are elided above; every constructor refuses a nil dependency
rather than fall back to a default.

## Calling atomicd over gRPC

[`rpc/v2`](rpc/v2) is the client for the gRPC contract a local `atomicd`
serves. It opens no socket and reads no randomness itself: the program's
`main` passes in a `Dialer` for the Unix-domain socket, and an `io.Reader`
that request IDs are read from. A program wires it together like this, and
[`rpc.ExampleNew`](rpc/v2/example_test.go) runs the same wiring against a fake
`atomicd` on an in-memory listener:

```go
// unixDialer is the program's rpc.Dialer, the one place the machine's
// sockets are named.
type unixDialer struct{}

func (unixDialer) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

// The socket path is the program's to know; atomic-go doesn't guess it.
cc, err := rpc.Dial(unixDialer{}, socketPath) // github.com/z5labs/atomic-go/rpc/v2
if err != nil {
	return err
}
defer cc.Close()

// The Conn negotiates contract revision 2 before the first call, sends the
// version header, and fills in each mutation's request ID from rand.Reader.
conn, err := rpc.New(cc, rand.Reader) // crypto/rand

// Every generated client in rpc/v2/atomicpb is built on the Conn.
daemon := atomicpb.NewDaemonServiceClient(conn)
resolved, err := daemon.ResolveRepository(ctx, &atomicpb.ResolveRepositoryRequest{Path: workdir})

mutations := atomicpb.NewRepositoryMutationServiceClient(conn)
_, err = mutations.Record(ctx, &atomicpb.RecordRequest{
	Repository: resolved.GetRepository(),
	Message:    "first draft",
})
if rpc.CodeOf(err) == atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE {
	// The view moved: refresh it and try again.
}
```

Errors are elided above, except the dial's, which must be checked before the
connection is used or closed, and the one the example branches on. Every call
that fails with a gRPC status fails with an `*rpc.Error` carrying Atomic's
error code. [RPC client versioning](rpc/README.md) says which `rpc/vN` to
import and how to move off stubs you generate yourself, and the
[Atomic RPC API reference](docs/rpc/README.md) describes every method.
