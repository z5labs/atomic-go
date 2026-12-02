package rpc

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// ContractVersionKey is the gRPC metadata key that carries the contract
// revision on every call other than the negotiation pair.
const ContractVersionKey = "x-atomic-contract-version"

// contractVersion is the contract revision this package speaks.
const contractVersion = atomicpb.ContractVersion_CONTRACT_VERSION_2

// ContractMismatchError reports that atomicd negotiated a contract revision
// other than the one this package speaks. The call that negotiated was not
// sent.
type ContractMismatchError struct {
	// Client is the contract revision this package speaks.
	Client uint32

	// Daemon is the protocol_version atomicd returned from GetCapabilities.
	Daemon uint32
}

func (e *ContractMismatchError) Error() string {
	return fmt.Sprintf("rpc: atomicd speaks contract revision %d, but this client speaks revision %d", e.Daemon, e.Client)
}

// Conn is a connection to atomicd that speaks contract revision 2. It
// implements grpc.ClientConnInterface, so every generated client in package
// atomicpb is built on it.
//
// Before the first call other than DaemonService's Health and
// GetCapabilities, Conn calls GetCapabilities with that call's context and
// fails the call with a [*ContractMismatchError] unless atomicd speaks
// revision 2. Only a successful negotiation is remembered: after any failure
// the next call negotiates again. Every call other than Health and
// GetCapabilities carries exactly one [ContractVersionKey] metadata entry.
//
// The negotiation belongs to the Conn, not to a transport: Conn sees calls,
// not the connections gRPC makes beneath them, so it doesn't negotiate again
// when gRPC reconnects. A daemon restarted behind the same socket with
// another revision is left to the header, which the contract requires
// atomicd to check before dispatching a call. To negotiate afresh, build a
// new Conn with [New].
//
// A Conn is safe for concurrent use. It has no Close and never closes the
// connection it wraps: whoever dialled that connection closes it.
type Conn struct {
	cc grpc.ClientConnInterface

	mu sync.Mutex
	// caps is the response of the successful negotiation, or nil.
	caps *atomicpb.GetCapabilitiesResponse
	// pending is the negotiation in flight, or nil.
	pending *negotiation
}

// negotiation is one GetCapabilities call that concurrent callers share.
type negotiation struct {
	done chan struct{}

	// Set before done is closed.
	caps *atomicpb.GetCapabilitiesResponse
	err  error
	// abandoned reports that err came from the context of the caller that
	// ran the negotiation, which says nothing about the callers waiting on
	// it.
	abandoned bool
}

// New returns a Conn that sends its calls through conn, usually a
// *grpc.ClientConn from [Dial]. It never closes conn.
func New(conn grpc.ClientConnInterface) (*Conn, error) {
	if conn == nil {
		return nil, errors.New("rpc: New: nil connection")
	}
	return &Conn{cc: conn}, nil
}

// Invoke performs a unary call, negotiating first if it must.
func (c *Conn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if !negotiates(method) {
		if _, err := c.negotiate(ctx); err != nil {
			return err
		}
		ctx = withContractVersion(ctx)
	}
	return c.cc.Invoke(ctx, method, args, reply, opts...)
}

// NewStream begins a streaming call, negotiating first if it must.
func (c *Conn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if !negotiates(method) {
		if _, err := c.negotiate(ctx); err != nil {
			return nil, err
		}
		ctx = withContractVersion(ctx)
	}
	return c.cc.NewStream(ctx, desc, method, opts...)
}

// Capabilities returns a copy of atomicd's response to the negotiation,
// negotiating first if no negotiation has succeeded yet.
func (c *Conn) Capabilities(ctx context.Context) (*atomicpb.GetCapabilitiesResponse, error) {
	caps, err := c.negotiate(ctx)
	if err != nil {
		return nil, err
	}
	return proto.CloneOf(caps), nil
}

// negotiates reports whether method is one of the negotiation pair, which
// is called without negotiating and without the contract version header.
func negotiates(method string) bool {
	return method == atomicpb.DaemonService_Health_FullMethodName ||
		method == atomicpb.DaemonService_GetCapabilities_FullMethodName
}

// negotiate returns the remembered negotiation, or runs one with ctx. When
// another caller's negotiation is already in flight it waits for that one
// instead.
func (c *Conn) negotiate(ctx context.Context) (*atomicpb.GetCapabilitiesResponse, error) {
	for {
		c.mu.Lock()
		if c.caps != nil {
			caps := c.caps
			c.mu.Unlock()
			return caps, nil
		}
		if n := c.pending; n != nil {
			c.mu.Unlock()
			select {
			case <-n.done:
			case <-ctx.Done():
				return nil, status.FromContextError(ctx.Err()).Err()
			}
			if n.abandoned {
				// The caller that ran it gave up; that is no
				// answer for this one.
				continue
			}
			return n.caps, n.err
		}
		n := &negotiation{done: make(chan struct{})}
		c.pending = n
		c.mu.Unlock()

		n.caps, n.err = c.getCapabilities(ctx)
		n.abandoned = n.err != nil && ctx.Err() != nil

		c.mu.Lock()
		if n.err == nil {
			c.caps = n.caps
		}
		c.pending = nil
		c.mu.Unlock()
		close(n.done)
		return n.caps, n.err
	}
}

// getCapabilities calls GetCapabilities and checks its protocol_version.
func (c *Conn) getCapabilities(ctx context.Context) (*atomicpb.GetCapabilitiesResponse, error) {
	caps, err := atomicpb.NewDaemonServiceClient(c.cc).GetCapabilities(ctx, &atomicpb.GetCapabilitiesRequest{})
	if err != nil {
		return nil, fmt.Errorf("rpc: negotiate contract revision: %w", err)
	}
	if v := caps.GetProtocolVersion(); v != uint32(contractVersion) {
		return nil, &ContractMismatchError{Client: uint32(contractVersion), Daemon: v}
	}
	return caps, nil
}

// withContractVersion returns ctx with exactly one ContractVersionKey entry
// in its outgoing metadata, replacing any the caller set. The caller's
// other entries are kept, and the caller's metadata is not changed.
func withContractVersion(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(ContractVersionKey, strconv.Itoa(int(contractVersion)))
	return metadata.NewOutgoingContext(ctx, md)
}
