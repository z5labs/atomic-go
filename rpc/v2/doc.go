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
//
// # Errors
//
// Every call through a Conn that fails with a gRPC status fails with an
// [*Error], streams included. It carries the gRPC code and Atomic's
// atomic.ErrorCode, taken from an atomic.ErrorInfo detail, else from the
// "atomic:<NAME>: " prefix atomicd puts on most status messages. Branch on
// the code with [CodeOf]:
//
//	if rpc.CodeOf(err) == atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE {
//		// refresh the view
//	}
//
// status.Code, status.FromError and errors.As still work on an [*Error] and
// on anything that wraps one. Sync failures carry a [RemoteFailure], whose
// URL can hold credentials; no text an [*Error] produces holds them. Every
// URL's userinfo, query and fragment are removed, and a REMOTE error's own
// URL is removed in any form. In text with no known URL, a userinfo that
// holds a space, a quote, a backtick or an angle bracket can't be told
// from the text around it, and is not removed.
//
// MaintenanceService.CompactDatabase is the one method whose failures carry
// an ErrorInfo, and it sends it bare in the grpc-status-details-bin trailer,
// where gRPC expects a google.rpc.Status that wraps its details. grpc-go
// reads those bytes as a google.rpc.Status anyway, taking ErrorInfo's code
// number as a gRPC code and its message as the status message. Conn reads
// the trailer itself, so [Error].Code, [Error].Info and [Error].Message
// come from the ErrorInfo, except in the last case below. What grpc-go does
// to the status decides the rest:
//
//   - When ErrorInfo's code number equals the gRPC code, as for a busy
//     database (gRPC UNAVAILABLE, 14, with ERROR_CODE_RESOURCE_EXHAUSTED, 14),
//     grpc-go keeps the gRPC code but replaces the status message with
//     ErrorInfo's. Nothing an [*Error] reports is lost.
//   - Otherwise grpc-go discards the status and reports codes.Internal, with
//     a message of its own that quotes the original code and message.
//     [Error].GRPCCode is then codes.Internal, and the gRPC code atomicd sent
//     is lost: this package doesn't parse grpc-go's message to recover it.
//   - A bare ErrorInfo with no request_id, whose code number equals the gRPC
//     code, can't be told from a google.rpc.Status and is read as one, so
//     [Error].Info is nil and Code comes from the message. atomicd always
//     echoes the request ID, which Conn always sets.
package rpc
