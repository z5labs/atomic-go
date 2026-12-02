package rpc_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/z5labs/bedrock/host/hosttest"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	rpc "github.com/z5labs/atomic-go/rpc/v2"
	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

const (
	recordMethod  = atomicpb.RepositoryMutationService_Record_FullMethodName
	compactMethod = atomicpb.MaintenanceService_CompactDatabase_FullMethodName
)

// failingQuery fails Status with statusErr, and fails Diff with diffErr
// after sending one chunk; a nil diffErr ends Diff normally.
type failingQuery struct {
	atomicpb.UnimplementedRepositoryQueryServiceServer
	statusErr error
	diffErr   error
}

func (s failingQuery) Status(context.Context, *atomicpb.StatusRequest) (*atomicpb.StatusResponse, error) {
	return nil, s.statusErr
}

func (s failingQuery) Diff(_ *atomicpb.DiffRequest, stream grpc.ServerStreamingServer[atomicpb.DiffChunk]) error {
	if err := stream.Send(&atomicpb.DiffChunk{Path: "README.md"}); err != nil {
		return err
	}
	return s.diffErr
}

// failingMutation fails Record with recordErr after setting recordTrailer.
type failingMutation struct {
	atomicpb.UnimplementedRepositoryMutationServiceServer
	recordErr     error
	recordTrailer metadata.MD
}

func (s failingMutation) Record(ctx context.Context, _ *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
	if err := grpc.SetTrailer(ctx, s.recordTrailer); err != nil {
		return nil, err
	}
	return nil, s.recordErr
}

// serveFailing serves query and mutation, with a DaemonService that
// negotiates revision 2, and returns a Conn that reaches them.
func serveFailing(t *testing.T, query failingQuery, mutation failingMutation) *rpc.Conn {
	t.Helper()
	h := hosttest.New(t)
	ln, err := h.ListenTCP(t.Context(), "tcp", address)
	require.NoError(t, err)

	srv := grpc.NewServer()
	atomicpb.RegisterDaemonServiceServer(srv, daemonServer{f: &fakeAtomicd{}})
	atomicpb.RegisterRepositoryQueryServiceServer(srv, query)
	atomicpb.RegisterRepositoryMutationServiceServer(srv, mutation)

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Stop()
		require.NoError(t, <-done)
	})

	cc, err := rpc.Dial(&dialer{h: h}, socket)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cc.Close()) })
	conn, err := rpc.New(cc, seededRandom())
	require.NoError(t, err)
	return conn
}

func record(ctx context.Context, conn grpc.ClientConnInterface) error {
	_, err := atomicpb.NewRepositoryMutationServiceClient(conn).Record(ctx, &atomicpb.RecordRequest{})
	return err
}

// requireError requires err to be an *rpc.Error and returns it.
func requireError(t *testing.T, err error) *rpc.Error {
	t.Helper()
	var e *rpc.Error
	require.ErrorAs(t, err, &e)
	return e
}

func TestError_shapes(t *testing.T) {
	const remoteURL = "https://user:secret@host/p?token=x"
	withInfo, err := status.New(codes.FailedPrecondition, "atomic:NOT_FOUND: the view moved").WithDetails(&atomicpb.ErrorInfo{
		Code:    atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE,
		Message: "the view moved after a pull from " + remoteURL,
		Context: map[string]string{"view": "main", "remote": remoteURL},
	})
	require.NoError(t, err)
	remoteJSON := `{"stage":"connect","variant":"remote_error","url":"` + remoteURL + `","message":"cannot reach ` + remoteURL + `#frag"}`

	testCases := []struct {
		name     string
		query    failingQuery
		mutation failingMutation
		call     func(context.Context, grpc.ClientConnInterface) error
		check    func(t *testing.T, err error)
	}{
		{
			name:  "REPOSITORY_NOT_FOUND as NotFound",
			query: failingQuery{statusErr: status.Error(codes.NotFound, "atomic:REPOSITORY_NOT_FOUND: repository is not registered with this daemon; resolve it by path first")},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.NotFound, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_REPOSITORY_NOT_FOUND, e.Code)
				require.Equal(t, "REPOSITORY_NOT_FOUND", e.Name)
				require.Equal(t, "repository is not registered with this daemon; resolve it by path first", e.Message)
				require.Nil(t, e.Info)
				require.Nil(t, e.Remote)
				require.Equal(t, "rpc: NotFound: REPOSITORY_NOT_FOUND: repository is not registered with this daemon; resolve it by path first", e.Error())
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_REPOSITORY_NOT_FOUND, rpc.CodeOf(err))
				require.Equal(t, codes.NotFound, status.Code(err))
				require.Equal(t, "atomic:REPOSITORY_NOT_FOUND: repository is not registered with this daemon; resolve it by path first", e.GRPCStatus().Message())
			},
		},
		{
			name:  "a plain status with no prefix",
			query: failingQuery{statusErr: status.Error(codes.Internal, "background task failed")},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.Internal, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, e.Code)
				require.Empty(t, e.Name)
				require.Equal(t, "background task failed", e.Message)
				require.Equal(t, "rpc: Internal: background task failed", e.Error())
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, rpc.CodeOf(err))
			},
		},
		{
			name:  "an unknown name",
			query: failingQuery{statusErr: status.Error(codes.InvalidArgument, "atomic:SOMETHING_NEW: a code from a later revision")},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.InvalidArgument, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, e.Code)
				require.Equal(t, "SOMETHING_NEW", e.Name)
				require.Equal(t, "a code from a later revision", e.Message)
				require.Equal(t, "rpc: InvalidArgument: SOMETHING_NEW: a code from a later revision", e.Error())
			},
		},
		{
			name:  "ERROR_CODE_UNSPECIFIED in full",
			query: failingQuery{statusErr: status.Error(codes.InvalidArgument, "atomic:ERROR_CODE_UNSPECIFIED: no code")},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, e.Code)
				require.Equal(t, "ERROR_CODE_UNSPECIFIED", e.Name)
				require.Equal(t, "no code", e.Message)
			},
		},
		{
			name:  "REMOTE with credentials in its URL",
			query: failingQuery{statusErr: status.Error(codes.InvalidArgument, "atomic:REMOTE: "+remoteJSON)},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.InvalidArgument, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_REMOTE, e.Code)
				require.Equal(t, "REMOTE", e.Name)
				require.Equal(t, &rpc.RemoteFailure{
					Stage:   "connect",
					Variant: "remote_error",
					URL:     remoteURL,
					Message: "cannot reach https://host/p",
				}, e.Remote)
				require.Equal(t, `{"stage":"connect","variant":"remote_error","url":"https://host/p","message":"cannot reach https://host/p"}`, e.Message)

				texts := map[string]string{
					"Error()":                     e.Error(),
					"Message":                     e.Message,
					"RemoteFailure.Message":       e.Remote.Message,
					"GRPCStatus().Message()":      e.GRPCStatus().Message(),
					"status.Convert of a wrapper": status.Convert(fmt.Errorf("push: %w", err)).Message(),
				}
				for what, text := range texts {
					for _, secret := range []string{"user", "secret", "token", "frag"} {
						require.NotContains(t, text, secret, "%s holds %q", what, secret)
					}
				}
			},
		},
		{
			name:  "REMOTE with bad JSON",
			query: failingQuery{statusErr: status.Error(codes.InvalidArgument, `atomic:REMOTE: {"stage": "connect", "url": `)},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_REMOTE, e.Code)
				require.Nil(t, e.Remote)
				require.Equal(t, `{"stage": "connect", "url": `, e.Message)
			},
		},
		{
			name: "Record's trailer",
			mutation: failingMutation{
				recordErr: status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: big.bin is larger than the limit"),
				recordTrailer: metadata.Pairs(
					"atomic-record-error", "file-too-large",
					"atomic-file-path-bin", "big.bin",
					"atomic-file-size", "2048",
					"atomic-file-limit", "1024",
				),
			},
			call: record,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.FailedPrecondition, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_CHANGE_REJECTED, e.Code)
				require.Equal(t, []string{"file-too-large"}, e.Trailer.Get("atomic-record-error"))
				require.Equal(t, []string{"big.bin"}, e.Trailer.Get("atomic-file-path-bin"))
				require.Equal(t, []string{"2048"}, e.Trailer.Get("atomic-file-size"))
				require.Equal(t, []string{"1024"}, e.Trailer.Get("atomic-file-limit"))
			},
		},
		{
			name:  "a Diff stream whose RecvMsg fails",
			query: failingQuery{diffErr: status.Error(codes.PermissionDenied, "atomic:VIEW: view is not visible to the caller")},
			call: func(ctx context.Context, conn grpc.ClientConnInterface) error {
				_, err := diff(ctx, conn)
				return err
			},
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, codes.PermissionDenied, e.GRPCCode)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW, e.Code)
				require.Equal(t, "view is not visible to the caller", e.Message)
			},
		},
		{
			name: "io.EOF unchanged",
			call: func(ctx context.Context, conn grpc.ClientConnInterface) error {
				stream, err := atomicpb.NewRepositoryQueryServiceClient(conn).Diff(ctx, &atomicpb.DiffRequest{})
				if err != nil {
					return err
				}
				if _, err := stream.Recv(); err != nil {
					return err
				}
				_, err = stream.Recv()
				return err
			},
			check: func(t *testing.T, err error) {
				require.True(t, err == io.EOF, "got %v, want io.EOF itself", err)
			},
		},
		{
			name:  "status.Code and errors.As on a wrapped *Error",
			query: failingQuery{statusErr: status.Error(codes.FailedPrecondition, "atomic:VIEW_STALE: the view moved")},
			call: func(ctx context.Context, conn grpc.ClientConnInterface) error {
				if err := callStatus(ctx, conn); err != nil {
					return fmt.Errorf("refresh view: %w", err)
				}
				return nil
			},
			check: func(t *testing.T, err error) {
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
				st, ok := status.FromError(err)
				require.True(t, ok)
				require.Equal(t, codes.FailedPrecondition, st.Code())
				e := requireError(t, err)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE, e.Code)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE, rpc.CodeOf(err))
				require.Equal(t, codes.FailedPrecondition, status.Code(errors.Unwrap(e)))
			},
		},
		{
			name:  "an ErrorInfo detail before the prefix",
			query: failingQuery{statusErr: withInfo.Err()},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE, e.Code)
				require.Equal(t, "NOT_FOUND", e.Name)
				require.Equal(t, "the view moved", e.Message)
				require.NotNil(t, e.Info)
				require.Equal(t, "the view moved after a pull from https://host/p", e.Info.GetMessage())
				require.Equal(t, map[string]string{"view": "main", "remote": "https://host/p"}, e.Info.GetContext())

				details := e.GRPCStatus().Details()
				require.Len(t, details, 1)
				info, ok := details[0].(*atomicpb.ErrorInfo)
				require.True(t, ok, "detail is %T", details[0])
				require.True(t, proto.Equal(e.Info, info))
			},
		},
	}

	for _, tc := range append(testCases, remoteCredentialCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			conn := serveFailing(t, tc.query, tc.mutation)
			tc.check(t, tc.call(t.Context(), conn))
		})
	}
}

// remoteCredentialCases are REMOTE errors whose password holds a character
// that used to defeat redactURLs.
func remoteCredentialCases() []struct {
	name     string
	query    failingQuery
	mutation failingMutation
	call     func(context.Context, grpc.ClientConnInterface) error
	check    func(t *testing.T, err error)
} {
	const (
		user  = "creduser"
		left  = "halfone"
		right = "halftwo"
	)
	chars := []struct {
		name string
		char string
	}{
		{"space", " "},
		{"tab", "\t"},
		{"double quote", `"`},
		{"single quote", "'"},
		{"backtick", "`"},
		{"less than", "<"},
		{"greater than", ">"},
		{"slash", "/"},
		{"question mark", "?"},
		{"hash", "#"},
		{"at sign", "@"},
	}
	var cases []struct {
		name     string
		query    failingQuery
		mutation failingMutation
		call     func(context.Context, grpc.ClientConnInterface) error
		check    func(t *testing.T, err error)
	}
	for _, c := range chars {
		password := left + c.char + right
		remoteURL := "https://" + user + ":" + password + "@atomic.storage/w/p"
		payload, err := json.Marshal(map[string]string{
			"stage":   "connect",
			"variant": "remote_error",
			"url":     remoteURL,
			"message": "cannot reach " + remoteURL,
		})
		if err != nil {
			panic(err)
		}
		msg := "atomic:REMOTE: " + string(payload)
		name := "REMOTE password with " + c.name
		url := remoteURL
		cases = append(cases, struct {
			name     string
			query    failingQuery
			mutation failingMutation
			call     func(context.Context, grpc.ClientConnInterface) error
			check    func(t *testing.T, err error)
		}{
			name:  name,
			query: failingQuery{statusErr: status.Error(codes.InvalidArgument, msg)},
			call:  callStatus,
			check: func(t *testing.T, err error) {
				e := requireError(t, err)
				require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_REMOTE, e.Code)
				require.NotNil(t, e.Remote)
				require.Equal(t, url, e.Remote.URL)

				texts := []string{
					e.Error(),
					e.Message,
					e.Remote.Message,
					e.GRPCStatus().Message(),
					e.Unwrap().Error(),
				}
				if e.Info != nil {
					texts = append(texts, e.Info.GetMessage())
					for _, v := range e.Info.GetContext() {
						texts = append(texts, v)
					}
					for _, d := range e.GRPCStatus().Details() {
						info, ok := d.(*atomicpb.ErrorInfo)
						if !ok {
							continue
						}
						texts = append(texts, info.GetMessage())
						for _, v := range info.GetContext() {
							texts = append(texts, v)
						}
					}
				}
				for _, text := range texts {
					for _, secret := range []string{user, left, right} {
						require.NotContains(t, text, secret)
					}
				}
			},
		})
	}
	return cases
}

func TestRedactURLs(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"slash in password", "reach https://alice:aa/bb@atomic.storage/w/p now", "reach https://atomic.storage/w/p now"},
		{"question mark in password", "reach https://alice:aa?bb@atomic.storage/w/p now", "reach https://atomic.storage/w/p now"},
		{"hash in password", "reach https://alice:aa#bb@atomic.storage/w/p now", "reach https://atomic.storage/w/p now"},
		{"at sign in password", "reach https://alice:aa@bb@atomic.storage/w/p now", "reach https://atomic.storage/w/p now"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, rpc.RedactURLs(tt.in))
		})
	}
}

func TestError_negotiation(t *testing.T) {
	f := &fakeAtomicd{
		capabilities: func(context.Context, int) (*atomicpb.GetCapabilitiesResponse, error) {
			return nil, status.Error(codes.Internal, "atomic:INTERNAL: atomicd is starting")
		},
	}
	_, conn := connect(t, f)

	err := callStatus(t.Context(), conn)
	e := requireError(t, err)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_INTERNAL, e.Code)
}

func TestCodeOf(t *testing.T) {
	require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, rpc.CodeOf(nil))
	require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, rpc.CodeOf(errors.New("not an rpc error")))
	require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED, rpc.CodeOf(status.Error(codes.NotFound, "atomic:NOT_FOUND: x")))
	err := fmt.Errorf("outer: %w", &rpc.Error{Code: atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE})
	require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW_STALE, rpc.CodeOf(err))
}

// failingConn is a grpc.ClientConnInterface that answers GetCapabilities
// with protocol_version 2, fails every other unary call with invokeErr,
// fails NewStream with newStreamErr, and otherwise returns stream.
type failingConn struct {
	invokeErr    error
	newStreamErr error
	stream       *failingStream
}

func (c *failingConn) Invoke(_ context.Context, method string, _, reply any, _ ...grpc.CallOption) error {
	if method == getCapabilitiesMethod {
		proto.Merge(reply.(proto.Message), capabilities(2))
		return nil
	}
	return c.invokeErr
}

func (c *failingConn) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	if c.newStreamErr != nil {
		return nil, c.newStreamErr
	}
	return c.stream, nil
}

// failingStream fails each method with the error set for it.
type failingStream struct {
	ctx                 context.Context
	headerErr, closeErr error
	sendErr, recvErr    error
	trailer             metadata.MD
	mu                  sync.Mutex
	trailerReads        int
}

func (s *failingStream) Header() (metadata.MD, error) { return nil, s.headerErr }
func (s *failingStream) CloseSend() error             { return s.closeErr }
func (s *failingStream) Context() context.Context     { return s.ctx }
func (s *failingStream) SendMsg(any) error            { return s.sendErr }
func (s *failingStream) RecvMsg(any) error            { return s.recvErr }

func (s *failingStream) Trailer() metadata.MD {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trailerReads++
	return s.trailer
}

func TestConn_stream_errors(t *testing.T) {
	desc := &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}
	errLocal := errors.New("not a status")

	t.Run("every stream method returns an *Error for a status", func(t *testing.T) {
		fs := &failingStream{
			ctx:       t.Context(),
			headerErr: status.Error(codes.Unavailable, "atomic:INTERNAL: header"),
			closeErr:  status.Error(codes.Canceled, "atomic:NOT_FOUND: close"),
			sendErr:   status.Error(codes.ResourceExhausted, "atomic:RESOURCE_EXHAUSTED: send"),
			recvErr:   status.Error(codes.FailedPrecondition, "atomic:CHANGE_REJECTED: recv"),
			trailer:   metadata.Pairs("atomic-record-error", "file-too-large"),
		}
		conn, err := rpc.New(&failingConn{stream: fs}, seededRandom())
		require.NoError(t, err)
		stream, err := conn.NewStream(t.Context(), desc, diffMethod)
		require.NoError(t, err)

		_, err = stream.Header()
		e := requireError(t, err)
		require.Equal(t, codes.Unavailable, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_INTERNAL, e.Code)

		e = requireError(t, stream.CloseSend())
		require.Equal(t, codes.Canceled, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_NOT_FOUND, e.Code)

		e = requireError(t, stream.SendMsg(&atomicpb.DiffRequest{}))
		require.Equal(t, codes.ResourceExhausted, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_RESOURCE_EXHAUSTED, e.Code)

		e = requireError(t, stream.RecvMsg(&atomicpb.DiffChunk{}))
		require.Equal(t, codes.FailedPrecondition, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_CHANGE_REJECTED, e.Code)
		require.Equal(t, []string{"file-too-large"}, e.Trailer.Get("atomic-record-error"))

		require.Equal(t, t.Context(), stream.Context())
		require.Equal(t, fs.trailer, stream.Trailer())
	})

	t.Run("errors that aren't statuses pass through unchanged", func(t *testing.T) {
		fs := &failingStream{
			ctx:       t.Context(),
			headerErr: errLocal,
			closeErr:  errLocal,
			sendErr:   io.EOF,
			recvErr:   io.EOF,
		}
		conn, err := rpc.New(&failingConn{stream: fs, invokeErr: errLocal}, seededRandom())
		require.NoError(t, err)
		stream, err := conn.NewStream(t.Context(), desc, diffMethod)
		require.NoError(t, err)

		_, err = stream.Header()
		require.True(t, err == errLocal, "Header returned %v", err)
		require.True(t, stream.CloseSend() == errLocal)
		require.True(t, stream.SendMsg(&atomicpb.DiffRequest{}) == io.EOF)
		require.True(t, stream.RecvMsg(&atomicpb.DiffChunk{}) == io.EOF)
		require.Zero(t, fs.trailerReads, "the trailer was read at the end of a stream")

		err = callStatus(t.Context(), conn)
		require.True(t, err == errLocal, "Invoke returned %v", err)
	})

	t.Run("a wrapped status is decoded", func(t *testing.T) {
		wrapped := fmt.Errorf("interceptor: %w", status.Error(codes.NotFound, "atomic:VIEW: no view main"))
		conn, err := rpc.New(&failingConn{invokeErr: wrapped}, seededRandom())
		require.NoError(t, err)

		e := requireError(t, callStatus(t.Context(), conn))
		require.Equal(t, codes.NotFound, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_VIEW, e.Code)
		require.Equal(t, "no view main", e.Message)
	})

	t.Run("NewStream returns an *Error for a status", func(t *testing.T) {
		conn, err := rpc.New(&failingConn{newStreamErr: status.Error(codes.Unavailable, "connection refused")}, seededRandom())
		require.NoError(t, err)
		stream, err := conn.NewStream(t.Context(), desc, diffMethod)
		require.Nil(t, stream)
		e := requireError(t, err)
		require.Equal(t, codes.Unavailable, e.GRPCCode)
		require.Equal(t, "connection refused", e.Message)
	})
}

// compactFailure is how a fake atomicd fails CompactDatabase: as libatomic
// does, with a bare atomic.ErrorInfo in grpc-status-details-bin rather than
// a google.rpc.Status.
type compactFailure struct {
	code    codes.Code
	message string
	info    *atomicpb.ErrorInfo
}

// serveHTTP2 serves CompactDatabase failures with a hand-written HTTP/2
// handler, answering GetCapabilities with protocol_version 2, and returns a
// Conn that reaches it.
func serveHTTP2(t *testing.T, failure compactFailure) *rpc.Conn {
	t.Helper()
	caps, err := proto.Marshal(capabilities(2))
	require.NoError(t, err)
	details, err := proto.Marshal(failure.info)
	require.NoError(t, err)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		switch r.URL.Path {
		case getCapabilitiesMethod:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(grpcFrame(caps))
			w.Header().Set(http.TrailerPrefix+"Grpc-Status", "0")
		case compactMethod:
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			w.Header().Set(http.TrailerPrefix+"Grpc-Status", strconv.Itoa(int(failure.code)))
			w.Header().Set(http.TrailerPrefix+"Grpc-Message", failure.message)
			w.Header().Set(http.TrailerPrefix+"Grpc-Status-Details-Bin", base64.RawStdEncoding.EncodeToString(details))
		default:
			w.WriteHeader(http.StatusOK)
			w.Header().Set(http.TrailerPrefix+"Grpc-Status", strconv.Itoa(int(codes.Unimplemented)))
		}
	})

	h := hosttest.New(t)
	ln, err := h.ListenTCP(t.Context(), "tcp", address)
	require.NoError(t, err)
	var wg sync.WaitGroup
	wg.Go(func() {
		srv := &http2.Server{}
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				srv.ServeConn(c, &http2.ServeConnOpts{Context: context.Background(), Handler: handler})
			})
		}
	})
	t.Cleanup(func() {
		require.NoError(t, ln.Close())
		wg.Wait()
	})

	cc, err := rpc.Dial(&dialer{h: h}, socket)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cc.Close()) })
	conn, err := rpc.New(cc, seededRandom())
	require.NoError(t, err)
	return conn
}

// grpcFrame is msg as one uncompressed gRPC length-prefixed message.
func grpcFrame(msg []byte) []byte {
	frame := make([]byte, 5, 5+len(msg))
	frame[1] = byte(len(msg) >> 24)
	frame[2] = byte(len(msg) >> 16)
	frame[3] = byte(len(msg) >> 8)
	frame[4] = byte(len(msg))
	return append(frame, msg...)
}

// requireInfoDetail requires e's status to carry e.Info as its only detail,
// in place of whatever gRPC made of the bare ErrorInfo, and e.Trailer not to
// carry the raw details.
func requireInfoDetail(t *testing.T, e *rpc.Error) {
	t.Helper()
	details := e.GRPCStatus().Details()
	require.Len(t, details, 1)
	info, ok := details[0].(*atomicpb.ErrorInfo)
	require.True(t, ok, "detail is %T", details[0])
	require.True(t, proto.Equal(e.Info, info))
	require.Empty(t, e.Trailer.Get("grpc-status-details-bin"))
}

func compact(ctx context.Context, conn grpc.ClientConnInterface) error {
	_, err := atomicpb.NewMaintenanceServiceClient(conn).CompactDatabase(ctx, &atomicpb.CompactDatabaseRequest{})
	return err
}

func TestError_CompactDatabase_bare_ErrorInfo(t *testing.T) {
	requestID := "0b9a1c2d-3e4f-4a5b-8c6d-7e8f9a0b1c2d"

	t.Run("with a code number that matches the gRPC code", func(t *testing.T) {
		// A busy database: gRPC UNAVAILABLE (14) with an ErrorInfo coded
		// ERROR_CODE_RESOURCE_EXHAUSTED (14).
		conn := serveHTTP2(t, compactFailure{
			code:    codes.Unavailable,
			message: "database is busy; retry later",
			info: &atomicpb.ErrorInfo{
				Code:      atomicpb.ErrorCode_ERROR_CODE_RESOURCE_EXHAUSTED,
				Message:   "database is busy; retry later",
				RequestId: &requestID,
			},
		})

		err := compact(t.Context(), conn)
		e := requireError(t, err)
		require.Equal(t, codes.Unavailable, e.GRPCCode)
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_RESOURCE_EXHAUSTED, e.Code)
		require.Equal(t, "RESOURCE_EXHAUSTED", e.Name)
		require.Equal(t, "database is busy; retry later", e.Message)
		require.NotNil(t, e.Info)
		require.Equal(t, requestID, e.Info.GetRequestId())
		requireInfoDetail(t, e)
	})

	t.Run("with a code number that doesn't match the gRPC code", func(t *testing.T) {
		// grpc-go refuses a details trailer whose code differs from
		// grpc-status, and reports codes.Internal in place of the code
		// atomicd sent: the package documentation says so.
		conn := serveHTTP2(t, compactFailure{
			code:    codes.FailedPrecondition,
			message: "atomic:PRECONDITION_FAILED: compaction needs an idle database",
			info: &atomicpb.ErrorInfo{
				Code:      atomicpb.ErrorCode_ERROR_CODE_PRECONDITION_FAILED,
				Message:   "atomic:PRECONDITION_FAILED: compaction needs an idle database",
				RequestId: &requestID,
			},
		})

		err := compact(t.Context(), conn)
		e := requireError(t, err)
		require.Equal(t, codes.Internal, e.GRPCCode)
		require.Equal(t, atomicpb.ErrorCode_ERROR_CODE_PRECONDITION_FAILED, e.Code)
		require.Equal(t, "PRECONDITION_FAILED", e.Name)
		require.Equal(t, "compaction needs an idle database", e.Message)
		require.Equal(t, requestID, e.Info.GetRequestId())
		requireInfoDetail(t, e)
	})

	t.Run("with credentials in its message and context", func(t *testing.T) {
		const url = "https://user:secret@host/p?token=x"
		conn := serveHTTP2(t, compactFailure{
			code:    codes.Unavailable,
			message: "database is busy",
			info: &atomicpb.ErrorInfo{
				Code:      atomicpb.ErrorCode_ERROR_CODE_INTERNAL,
				Message:   "compaction of " + url + " failed",
				Context:   map[string]string{"remote": url},
				RequestId: &requestID,
			},
		})

		e := requireError(t, compact(t.Context(), conn))
		require.Equal(t, "compaction of https://host/p failed", e.Message)
		require.Equal(t, "compaction of https://host/p failed", e.Info.GetMessage())
		require.Equal(t, map[string]string{"remote": "https://host/p"}, e.Info.GetContext())
		requireInfoDetail(t, e)
		texts := []string{e.Error(), e.GRPCStatus().Message(), fmt.Sprint(e.GRPCStatus().Proto())}
		for _, text := range texts {
			for _, secret := range []string{"user", "secret", "token"} {
				require.NotContains(t, text, secret)
			}
		}
	})
}
