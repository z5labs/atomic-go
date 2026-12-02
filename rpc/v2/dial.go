package rpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// maxMessageBytes is the largest message, in bytes, that a connection from
// [Dial] sends or receives: 64 MiB, the max_message_bytes atomicd advertises
// in GetCapabilities' limits.
const maxMessageBytes = 64 << 20

// Dialer opens a connection to a Unix-domain socket.
type Dialer interface {
	// DialUnix connects to the Unix-domain socket at path. ctx bounds the
	// connect only, not the connection it returns.
	DialUnix(ctx context.Context, path string) (net.Conn, error)
}

// Dial returns a gRPC client connection to the atomicd listening on the
// Unix-domain socket at socket, which must be an absolute path. Each
// connection gRPC makes is opened with d. Pass the result to [New] before
// building a generated client on it.
//
// Dial opens nothing itself: gRPC connects on the first call and reconnects
// through d when it must. The connection uses insecure transport
// credentials, because the socket is local, and allows messages of 64 MiB
// in each direction, the max_message_bytes atomicd advertises. Its target
// uses gRPC's passthrough resolver, so no name is resolved and no proxy is
// consulted.
//
// The caller closes the returned connection.
func Dial(d Dialer, socket string) (*grpc.ClientConn, error) {
	if d == nil {
		return nil, errors.New("rpc: Dial: nil Dialer")
	}
	if !filepath.IsAbs(socket) {
		return nil, fmt.Errorf("rpc: Dial: socket path %q is not absolute", socket)
	}

	dial := func(ctx context.Context, _ string) (net.Conn, error) {
		return d.DialUnix(ctx, socket)
	}
	// The passthrough endpoint is only what gRPC sends as :authority; every
	// connection goes to socket through dial. "localhost" is what gRPC's own
	// unix resolver sends.
	cc, err := grpc.NewClient(
		"passthrough:///localhost",
		grpc.WithContextDialer(dial),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithNoProxy(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMessageBytes),
			grpc.MaxCallSendMsgSize(maxMessageBytes),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("rpc: Dial: %w", err)
	}
	return cc, nil
}
