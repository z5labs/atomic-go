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
// entry on every call that needs it. Every generated client is built on a
// [Conn]:
//
//	cc, err := rpc.Dial(dialer, "/run/user/1000/atomic/atomicd.sock")
//	if err != nil {
//		return err
//	}
//	defer cc.Close()
//
//	conn, err := rpc.New(cc)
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
// Deadlines come from the caller's context. Conn sets no timeout and retries
// nothing, because atomicd has no replay protection.
package rpc
