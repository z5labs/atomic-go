// Package rpc is atomic-go's client for revision 2 of the gRPC contract that
// atomicd serves.
//
// The generated message types and service stubs are in package atomicpb. They
// are generated from Atomic tag v0.22.1, whose contract revision is 2; the
// exact libatomic commit is recorded in rpc/v2/proto/README.md. See
// rpc/README.md for how the rpc/vN trees track Atomic's contract revisions.
//
// This package holds what the generated stubs leave out. [Dial] builds a
// connection to atomicd's Unix-domain socket, and [New] wraps any connection
// in a [Conn] that negotiates the contract revision with GetCapabilities
// before the first call and sends the x-atomic-contract-version metadata
// entry on every call that needs it. A [Conn] also fills in the request ID
// that the contract requires on every mutation. Every generated client is
// built on a [Conn]:
//
//	cc, err := rpc.Dial(dialer, "/run/user/1000/atomic/atomicd.sock")
//	if err != nil {
//		return err
//	}
//	defer cc.Close()
//
//	conn, err := rpc.New(cc, rand.Reader) // crypto/rand
//	if err != nil {
//		return err
//	}
//
//	daemon := atomicpb.NewDaemonServiceClient(conn)
//	health, err := daemon.Health(ctx, &atomicpb.HealthRequest{})
//
// The dialer is any [Dialer]; this package never opens a socket of its own.
// A daemon that speaks another contract revision fails the first call with a
// [*ContractMismatchError], and that call is never sent.
//
// # Request IDs
//
// Each request message with an atomic.RequestMeta field needs a version-4
// UUID request_id. Before every unary call, Conn sets an unset meta field to
// a RequestMeta holding a new ID, and fills in an empty request_id, following
// AIP-4235. It never changes an ID the caller set, and it touches no other
// field, so observed_at stays the caller's. The ID is read from the reader
// passed to [New], and is written into the caller's own request message, so
// resending the same message reuses its ID. Because Conn writes into the
// request, a request message must not be shared by concurrent calls.
// Streaming calls are not touched.
//
// Resending a mutation is not yet safe. The contract promises that atomicd
// replays a request whose ID it has seen instead of running it again, but
// atomicd doesn't implement replay yet, so a resent mutation runs twice.
//
// Deadlines come from the caller's context. Conn sets no timeout and retries
// nothing, because atomicd has no replay protection.
package rpc
