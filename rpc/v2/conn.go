package rpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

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
// Before every unary call, Conn gives each top-level field of the request
// whose type is atomic.RequestMeta a request ID, as AIP-4235 describes: an
// unset field is set to a RequestMeta holding a new ID, and an empty
// request_id is filled in. A request_id the caller set is never changed,
// and no other field is touched, observed_at included. The ID is a
// version-4 UUID read from the reader passed to [New], and it is written
// into the caller's own request message. Streaming calls are not touched.
//
// Every call that fails with a gRPC status, unary or streaming, negotiation
// included, fails with an [*Error]; see [Error] for how it is decoded. On a
// stream that covers SendMsg, RecvMsg, CloseSend and Header. io.EOF at the
// end of a stream, and errors that are not statuses, are returned
// unchanged.
//
// A Conn is safe for concurrent use, but a request message is not: don't
// share one between concurrent calls. A Conn has no Close and never closes
// the connection it wraps: whoever dialled that connection closes it.
type Conn struct {
	cc grpc.ClientConnInterface

	// randomMu serialises reads from random, which need not be safe for
	// concurrent use.
	randomMu sync.Mutex
	random   io.Reader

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
// *grpc.ClientConn from [Dial], and reads the randomness for request IDs
// from random, usually crypto/rand.Reader. Reads from random are
// serialised, so it need not be safe for concurrent use. New never closes
// conn.
func New(conn grpc.ClientConnInterface, random io.Reader) (*Conn, error) {
	var errs []error
	if conn == nil {
		errs = append(errs, errors.New("rpc: New: nil connection"))
	}
	if random == nil {
		errs = append(errs, errors.New("rpc: New: nil random reader"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &Conn{cc: conn, random: random}, nil
}

// Invoke performs a unary call, filling in the request's request IDs and
// negotiating first if it must. A failure to read a request ID fails the
// call before anything is sent.
func (c *Conn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if err := c.fillRequestIDs(args); err != nil {
		return err
	}
	if !negotiates(method) {
		if _, err := c.negotiate(ctx); err != nil {
			return err
		}
		ctx = withContractVersion(ctx)
	}
	var trailer metadata.MD
	opts = append(slices.Clip(opts), grpc.Trailer(&trailer))
	return decodeError(c.cc.Invoke(ctx, method, args, reply, opts...), trailer)
}

// NewStream begins a streaming call, negotiating first if it must. It
// fills in no request IDs. The stream it returns fails with an [*Error]
// wherever the stream it wraps fails with a gRPC status.
func (c *Conn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if !negotiates(method) {
		if _, err := c.negotiate(ctx); err != nil {
			return nil, err
		}
		ctx = withContractVersion(ctx)
	}
	cs, err := c.cc.NewStream(ctx, desc, method, opts...)
	if err != nil {
		return nil, decodeError(err, nil)
	}
	return &clientStream{cs: cs}, nil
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

// fillRequestIDs gives every top-level atomic.RequestMeta field of args a
// request ID, unless the field already holds a non-empty one. args that is
// not a protobuf message is left alone. Every ID is read before any field is
// changed, so a failed read leaves args as it was.
func (c *Conn) fillRequestIDs(args any) error {
	m, ok := args.(proto.Message)
	if !ok || m == nil {
		return nil
	}
	msg := m.ProtoReflect()
	if !msg.IsValid() {
		return nil
	}

	type fill struct {
		meta, requestID protoreflect.FieldDescriptor
		id              string
	}
	var fills []fill
	fields := msg.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		requestID := requestIDField(fd)
		if requestID == nil {
			continue
		}
		if od := fd.ContainingOneof(); od != nil {
			if set := msg.WhichOneof(od); set != nil && set != fd {
				// Setting fd would clear the oneof member the
				// caller chose.
				continue
			}
		}
		if msg.Has(fd) && msg.Get(fd).Message().Get(requestID).String() != "" {
			continue
		}
		id, err := c.newRequestID()
		if err != nil {
			return err
		}
		fills = append(fills, fill{meta: fd, requestID: requestID, id: id})
	}
	for _, f := range fills {
		msg.Mutable(f.meta).Message().Set(f.requestID, protoreflect.ValueOfString(f.id))
	}
	return nil
}

// requestIDField returns the request_id field of fd's message when fd is a
// singular field of type atomic.RequestMeta, and nil otherwise.
func requestIDField(fd protoreflect.FieldDescriptor) protoreflect.FieldDescriptor {
	if fd.Kind() != protoreflect.MessageKind || fd.Cardinality() == protoreflect.Repeated {
		return nil
	}
	want := (*atomicpb.RequestMeta)(nil).ProtoReflect().Descriptor()
	if fd.Message().FullName() != want.FullName() {
		return nil
	}
	requestID := fd.Message().Fields().ByName("request_id")
	if requestID == nil || requestID.Kind() != protoreflect.StringKind || requestID.Cardinality() == protoreflect.Repeated {
		return nil
	}
	return requestID
}

// newRequestID returns a version-4 UUID in canonical form, read from
// c.random.
func (c *Conn) newRequestID() (string, error) {
	c.randomMu.Lock()
	id, err := uuid.NewRandomFromReader(c.random)
	c.randomMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("rpc: generate request ID: %w", err)
	}
	return id.String(), nil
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
				return nil, decodeError(status.FromContextError(ctx.Err()).Err(), nil)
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
	var trailer metadata.MD
	caps, err := atomicpb.NewDaemonServiceClient(c.cc).GetCapabilities(ctx, &atomicpb.GetCapabilitiesRequest{}, grpc.Trailer(&trailer))
	if err != nil {
		return nil, fmt.Errorf("rpc: negotiate contract revision: %w", decodeError(err, trailer))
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
