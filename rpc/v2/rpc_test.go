package rpc_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/host/hosttest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	rpc "github.com/z5labs/atomic-go/rpc/v2"
	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// socket is the path every test dials. The test dialer ignores it beyond
// recording it, and connects to the fake atomicd on the in-memory network.
const socket = "/run/atomic/atomicd.sock"

// address is where the fake atomicd listens on the in-memory network.
const address = "127.0.0.1:7700"

const (
	healthMethod          = atomicpb.DaemonService_Health_FullMethodName
	getCapabilitiesMethod = atomicpb.DaemonService_GetCapabilities_FullMethodName
	statusMethod          = atomicpb.RepositoryQueryService_Status_FullMethodName
	diffMethod            = atomicpb.RepositoryQueryService_Diff_FullMethodName
	addFilesMethod        = atomicpb.RepositoryMutationService_AddFiles_FullMethodName
)

// call is one call the fake atomicd received.
type call struct {
	method string
	md     metadata.MD
	// req is a copy of a unary call's request; nil for a streaming call.
	req proto.Message
}

// fakeAtomicd records every call it receives, through its interceptors, and
// answers GetCapabilities through capabilities.
type fakeAtomicd struct {
	// capabilities answers the n-th GetCapabilities call, counting from 1.
	// Nil answers every call with protocol_version 2.
	capabilities func(ctx context.Context, n int) (*atomicpb.GetCapabilitiesResponse, error)

	// view is the view Status returns.
	view string

	mu    sync.Mutex
	calls []call
	n     int
}

func (f *fakeAtomicd) record(ctx context.Context, method string, req proto.Message) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{method: method, md: md, req: req})
}

func (f *fakeAtomicd) unary(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	var msg proto.Message
	if m, ok := req.(proto.Message); ok {
		msg = proto.Clone(m)
	}
	f.record(ctx, info.FullMethod, msg)
	return handler(ctx, req)
}

func (f *fakeAtomicd) stream(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	f.record(ss.Context(), info.FullMethod, nil)
	return handler(srv, ss)
}

// received returns the calls received so far.
func (f *fakeAtomicd) received() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// methods returns the method of every call received so far.
func (f *fakeAtomicd) methods() []string {
	var methods []string
	for _, c := range f.received() {
		methods = append(methods, c.method)
	}
	return methods
}

func (f *fakeAtomicd) getCapabilities(ctx context.Context) (*atomicpb.GetCapabilitiesResponse, error) {
	f.mu.Lock()
	f.n++
	n := f.n
	f.mu.Unlock()
	if f.capabilities == nil {
		return capabilities(2), nil
	}
	return f.capabilities(ctx, n)
}

func capabilities(version uint32) *atomicpb.GetCapabilitiesResponse {
	return &atomicpb.GetCapabilitiesResponse{
		ProtocolVersion:       version,
		ImplementationVersion: "0.22.1",
		Features:              []string{"harness_reflection"},
		Limits:                &atomicpb.Limits{MaxMessageBytes: 64 << 20},
	}
}

type daemonServer struct {
	atomicpb.UnimplementedDaemonServiceServer
	f *fakeAtomicd
}

func (s daemonServer) Health(context.Context, *atomicpb.HealthRequest) (*atomicpb.HealthResponse, error) {
	return &atomicpb.HealthResponse{Pid: 42}, nil
}

func (s daemonServer) GetCapabilities(ctx context.Context, _ *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
	return s.f.getCapabilities(ctx)
}

type queryServer struct {
	atomicpb.UnimplementedRepositoryQueryServiceServer
	f *fakeAtomicd
}

func (s queryServer) Status(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
	return &atomicpb.StatusResponse{View: s.f.view}, nil
}

func (s queryServer) Diff(_ *atomicpb.DiffRequest, stream grpc.ServerStreamingServer[atomicpb.DiffChunk]) error {
	return stream.Send(&atomicpb.DiffChunk{Path: "README.md"})
}

type mutationServer struct {
	atomicpb.UnimplementedRepositoryMutationServiceServer
}

func (mutationServer) AddFiles(context.Context, *atomicpb.AddFilesRequest) (*atomicpb.AddFilesResponse, error) {
	return &atomicpb.AddFilesResponse{}, nil
}

// dialer connects every DialUnix to the fake atomicd on h, and records the
// paths it was asked for.
type dialer struct {
	h *hosttest.Host

	mu    sync.Mutex
	paths []string
}

func (d *dialer) DialUnix(ctx context.Context, path string) (net.Conn, error) {
	d.mu.Lock()
	d.paths = append(d.paths, path)
	d.mu.Unlock()
	return d.h.DialTCP(ctx, "tcp", address)
}

func (d *dialer) dialled() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.paths...)
}

// serve starts f on an in-memory network and returns a dialer that reaches
// it. The server stops when the test ends.
func serve(t *testing.T, f *fakeAtomicd) *dialer {
	t.Helper()
	h := hosttest.New(t)
	ln, err := h.ListenTCP(t.Context(), "tcp", address)
	require.NoError(t, err)

	srv := grpc.NewServer(
		grpc.UnaryInterceptor(f.unary),
		grpc.StreamInterceptor(f.stream),
		grpc.MaxRecvMsgSize(128<<20),
		grpc.MaxSendMsgSize(128<<20),
	)
	atomicpb.RegisterDaemonServiceServer(srv, daemonServer{f: f})
	atomicpb.RegisterRepositoryQueryServiceServer(srv, queryServer{f: f})
	atomicpb.RegisterRepositoryMutationServiceServer(srv, mutationServer{})

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Stop()
		require.NoError(t, <-done)
	})
	return &dialer{h: h}
}

// seededRandom returns a deterministic random source. It is not safe for
// concurrent use, and the race detector reports concurrent reads from it.
func seededRandom() io.Reader {
	return &seededReader{r: rand.NewChaCha8([32]byte{})}
}

// seededReader reads from a seeded ChaCha8 source. reads is plain Go state,
// so the race detector sees concurrent reads, which it might not see inside
// ChaCha8 itself.
type seededReader struct {
	r     *rand.ChaCha8
	reads int
}

func (s *seededReader) Read(p []byte) (int, error) {
	s.reads++
	return s.r.Read(p)
}

// connect serves f and returns a connection to it from rpc.Dial, closed
// when the test ends, and a Conn built on that connection that reads its
// request IDs from a seeded random source.
func connect(t *testing.T, f *fakeAtomicd) (*grpc.ClientConn, *rpc.Conn) {
	t.Helper()
	return connectRandom(t, f, seededRandom())
}

// connectRandom is connect with the Conn reading its request IDs from
// random.
func connectRandom(t *testing.T, f *fakeAtomicd, random io.Reader) (*grpc.ClientConn, *rpc.Conn) {
	t.Helper()
	d := serve(t, f)
	cc, err := rpc.Dial(d, socket)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cc.Close()) })

	conn, err := rpc.New(cc, random)
	require.NoError(t, err)
	return cc, conn
}

// callStatus calls Status through conn.
func callStatus(ctx context.Context, conn grpc.ClientConnInterface) error {
	_, err := atomicpb.NewRepositoryQueryServiceClient(conn).Status(ctx, &atomicpb.StatusRequest{})
	return err
}

// diff calls Diff through conn and reads the stream to its end.
func diff(ctx context.Context, conn grpc.ClientConnInterface) ([]*atomicpb.DiffChunk, error) {
	stream, err := atomicpb.NewRepositoryQueryServiceClient(conn).Diff(ctx, &atomicpb.DiffRequest{})
	if err != nil {
		return nil, err
	}
	var chunks []*atomicpb.DiffChunk
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return chunks, nil
		}
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
	}
}

func TestDial(t *testing.T) {
	t.Run("refuses a nil dialer", func(t *testing.T) {
		cc, err := rpc.Dial(nil, socket)
		require.Error(t, err)
		require.Nil(t, cc)
	})

	t.Run("refuses a relative socket path", func(t *testing.T) {
		for _, path := range []string{"", "atomicd.sock", "run/atomic/atomicd.sock", "./atomicd.sock"} {
			cc, err := rpc.Dial(&dialer{}, path)
			require.Error(t, err, "path %q", path)
			require.Nil(t, cc, "path %q", path)
		}
	})

	t.Run("opens nothing until the first call", func(t *testing.T) {
		d := serve(t, &fakeAtomicd{})
		cc, err := rpc.Dial(d, socket)
		require.NoError(t, err)
		defer func() { require.NoError(t, cc.Close()) }()
		require.Empty(t, d.dialled())
		require.Equal(t, connectivity.Idle, cc.GetState())

		_, err = atomicpb.NewDaemonServiceClient(cc).Health(t.Context(), &atomicpb.HealthRequest{})
		require.NoError(t, err)
		require.Equal(t, []string{socket}, d.dialled())
	})

	t.Run("allows messages of 64 MiB each way", func(t *testing.T) {
		f := &fakeAtomicd{view: strings.Repeat("v", 8<<20)}
		_, conn := connect(t, f)

		resp, err := atomicpb.NewRepositoryQueryServiceClient(conn).Status(t.Context(), &atomicpb.StatusRequest{
			Repository: &atomicpb.RepositoryRef{RepositoryId: make([]byte, 8<<20)},
		})
		require.NoError(t, err)
		require.Len(t, resp.GetView(), 8<<20)

		_, err = atomicpb.NewRepositoryQueryServiceClient(conn).Status(t.Context(), &atomicpb.StatusRequest{
			Repository: &atomicpb.RepositoryRef{RepositoryId: make([]byte, 64<<20)},
		})
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
	})
}

func TestNew(t *testing.T) {
	cc, err := rpc.Dial(&dialer{}, socket)
	require.NoError(t, err)
	defer func() { require.NoError(t, cc.Close()) }()

	t.Run("refuses a nil connection", func(t *testing.T) {
		conn, err := rpc.New(nil, seededRandom())
		require.ErrorContains(t, err, "nil connection")
		require.NotContains(t, err.Error(), "nil random reader")
		require.Nil(t, conn)
	})

	t.Run("refuses a nil random reader", func(t *testing.T) {
		conn, err := rpc.New(cc, nil)
		require.ErrorContains(t, err, "nil random reader")
		require.NotContains(t, err.Error(), "nil connection")
		require.Nil(t, conn)
	})

	t.Run("names both when both are nil", func(t *testing.T) {
		conn, err := rpc.New(nil, nil)
		require.ErrorContains(t, err, "nil connection")
		require.ErrorContains(t, err, "nil random reader")
		joined, ok := err.(interface{ Unwrap() []error })
		require.True(t, ok, "error is not from errors.Join")
		require.Len(t, joined.Unwrap(), 2)
		require.Nil(t, conn)
	})
}

func TestConn_contract_version_header(t *testing.T) {
	t.Run("is sent on unary and streaming calls but not the negotiation pair", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		require.NoError(t, callStatus(t.Context(), conn))
		chunks, err := diff(t.Context(), conn)
		require.NoError(t, err)
		require.Len(t, chunks, 1)
		_, err = atomicpb.NewDaemonServiceClient(conn).Health(t.Context(), &atomicpb.HealthRequest{})
		require.NoError(t, err)
		_, err = atomicpb.NewDaemonServiceClient(conn).GetCapabilities(t.Context(), &atomicpb.GetCapabilitiesRequest{})
		require.NoError(t, err)

		calls := f.received()
		require.Equal(t, []string{getCapabilitiesMethod, statusMethod, diffMethod, healthMethod, getCapabilitiesMethod}, f.methods())
		want := map[string][]string{
			getCapabilitiesMethod: nil,
			statusMethod:          {"2"},
			diffMethod:            {"2"},
			healthMethod:          nil,
		}
		for _, c := range calls {
			require.Equal(t, want[c.method], c.md.Get(rpc.ContractVersionKey), "method %s", c.method)
		}
	})

	t.Run("replaces a value the caller set and keeps the caller's other metadata", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		ctx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs(rpc.ContractVersionKey, "9", "x-request-id", "abc"))
		ctx = metadata.AppendToOutgoingContext(ctx, rpc.ContractVersionKey, "1", "x-trace", "def")

		require.NoError(t, callStatus(ctx, conn))
		chunks, err := diff(ctx, conn)
		require.NoError(t, err)
		require.Len(t, chunks, 1)

		calls := f.received()
		require.Equal(t, []string{getCapabilitiesMethod, statusMethod, diffMethod}, f.methods())
		for _, c := range calls[1:] {
			require.Equal(t, []string{"2"}, c.md.Get(rpc.ContractVersionKey), "method %s", c.method)
			require.Equal(t, []string{"abc"}, c.md.Get("x-request-id"), "method %s", c.method)
			require.Equal(t, []string{"def"}, c.md.Get("x-trace"), "method %s", c.method)
		}

		md, ok := metadata.FromOutgoingContext(ctx)
		require.True(t, ok)
		require.Equal(t, []string{"9", "1"}, md.Get(rpc.ContractVersionKey))
		require.Equal(t, []string{"abc"}, md.Get("x-request-id"))
		require.Equal(t, []string{"def"}, md.Get("x-trace"))
	})
}

func TestConn_negotiation(t *testing.T) {
	t.Run("fails on another contract revision without sending the call", func(t *testing.T) {
		for _, version := range []uint32{3, 0} {
			t.Run(fmt.Sprintf("revision %d", version), func(t *testing.T) {
				f := &fakeAtomicd{
					capabilities: func(context.Context, int) (*atomicpb.GetCapabilitiesResponse, error) {
						return capabilities(version), nil
					},
				}
				_, conn := connect(t, f)

				err := callStatus(t.Context(), conn)
				var mismatch *rpc.ContractMismatchError
				require.ErrorAs(t, err, &mismatch)
				require.Equal(t, rpc.ContractMismatchError{Client: 2, Daemon: version}, *mismatch)

				_, err = diff(t.Context(), conn)
				require.ErrorAs(t, err, &mismatch)
				require.Equal(t, rpc.ContractMismatchError{Client: 2, Daemon: version}, *mismatch)

				_, err = conn.Capabilities(t.Context())
				require.ErrorAs(t, err, &mismatch)

				// A mismatch is not remembered, so each call negotiated
				// again, and nothing else reached the daemon.
				require.Equal(t, []string{getCapabilitiesMethod, getCapabilitiesMethod, getCapabilitiesMethod}, f.methods())
			})
		}
	})

	t.Run("negotiates again after a failure", func(t *testing.T) {
		f := &fakeAtomicd{
			capabilities: func(_ context.Context, n int) (*atomicpb.GetCapabilitiesResponse, error) {
				if n == 1 {
					return nil, status.Error(codes.Unavailable, "atomicd is starting")
				}
				return capabilities(2), nil
			},
		}
		_, conn := connect(t, f)

		err := callStatus(t.Context(), conn)
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.Equal(t, []string{getCapabilitiesMethod}, f.methods())

		require.NoError(t, callStatus(t.Context(), conn))
		require.NoError(t, callStatus(t.Context(), conn))
		require.Equal(t, []string{getCapabilitiesMethod, getCapabilitiesMethod, statusMethod, statusMethod}, f.methods())
	})

	t.Run("is shared by concurrent first calls", func(t *testing.T) {
		const callers = 10
		started := make(chan struct{}, callers)
		release := make(chan struct{})
		f := &fakeAtomicd{
			capabilities: func(ctx context.Context, _ int) (*atomicpb.GetCapabilitiesResponse, error) {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return capabilities(2), nil
			},
		}
		_, conn := connect(t, f)

		errs := make(chan error, callers)
		for range callers {
			go func() {
				started <- struct{}{}
				errs <- callStatus(t.Context(), conn)
			}()
		}
		for range callers {
			<-started
		}
		close(release)
		for range callers {
			require.NoError(t, <-errs)
		}

		var negotiations, statuses int
		for _, m := range f.methods() {
			switch m {
			case getCapabilitiesMethod:
				negotiations++
			case statusMethod:
				statuses++
			}
		}
		require.Equal(t, 1, negotiations)
		require.Equal(t, callers, statuses)
	})

	t.Run("uses the call's context", func(t *testing.T) {
		entered := make(chan struct{})
		f := &fakeAtomicd{
			capabilities: func(ctx context.Context, n int) (*atomicpb.GetCapabilitiesResponse, error) {
				if n == 1 {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return capabilities(2), nil
			},
		}
		_, conn := connect(t, f)

		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error, 1)
		go func() { first <- callStatus(ctx, conn) }()
		<-entered

		// A caller waiting on the cancelled negotiation, or arriving
		// after it, negotiates for itself and succeeds.
		second := make(chan error, 1)
		go func() { second <- callStatus(t.Context(), conn) }()
		cancel()

		require.Equal(t, codes.Canceled, status.Code(<-first))
		require.NoError(t, <-second)
	})
}

func TestConn_Capabilities(t *testing.T) {
	t.Run("negotiates and returns a copy", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		caps, err := conn.Capabilities(t.Context())
		require.NoError(t, err)
		require.Equal(t, uint32(2), caps.GetProtocolVersion())
		require.Equal(t, []string{"harness_reflection"}, caps.GetFeatures())
		require.Equal(t, uint64(64<<20), caps.GetLimits().GetMaxMessageBytes())

		caps.ProtocolVersion = 3
		caps.Features[0] = "changed"
		caps.Limits.MaxMessageBytes = 1

		again, err := conn.Capabilities(t.Context())
		require.NoError(t, err)
		require.Equal(t, uint32(2), again.GetProtocolVersion())
		require.Equal(t, []string{"harness_reflection"}, again.GetFeatures())
		require.Equal(t, uint64(64<<20), again.GetLimits().GetMaxMessageBytes())

		require.NoError(t, callStatus(t.Context(), conn))
		require.Equal(t, []string{getCapabilitiesMethod, statusMethod}, f.methods())
	})
}

func TestConn_does_not_own_the_connection(t *testing.T) {
	f := &fakeAtomicd{}
	cc, conn := connect(t, f)

	require.NoError(t, callStatus(t.Context(), conn))

	// Drop the Conn and let the collector have it; the connection it
	// wrapped is the caller's and must still work.
	conn = nil
	runtime.GC()

	require.NotEqual(t, connectivity.Shutdown, cc.GetState())
	_, err := atomicpb.NewDaemonServiceClient(cc).Health(t.Context(), &atomicpb.HealthRequest{})
	require.NoError(t, err)

	again, err := rpc.New(cc, seededRandom())
	require.NoError(t, err)
	require.NoError(t, callStatus(t.Context(), again))
}
