package rpc_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rpc "github.com/z5labs/atomic-go/rpc/v2"
	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// uuidV4 matches a version-4 UUID in canonical lower-case form.
const uuidV4 = `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`

// addFiles calls AddFiles through conn with req.
func addFiles(ctx context.Context, conn grpc.ClientConnInterface, req *atomicpb.AddFilesRequest) error {
	_, err := atomicpb.NewRepositoryMutationServiceClient(conn).AddFiles(ctx, req)
	return err
}

// requests returns the requests f received for method.
func (f *fakeAtomicd) requests(method string) []proto.Message {
	var reqs []proto.Message
	for _, c := range f.received() {
		if c.method == method {
			reqs = append(reqs, c.req)
		}
	}
	return reqs
}

func TestConn_request_ID(t *testing.T) {
	t.Run("sets an unset meta", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		req := &atomicpb.AddFilesRequest{Paths: []string{"README.md"}}
		require.NoError(t, addFiles(t.Context(), conn, req))

		id := req.GetMeta().GetRequestId()
		require.Regexp(t, uuidV4, id)
		require.Nil(t, req.GetMeta().GetObservedAt())

		reqs := f.requests(addFilesMethod)
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(&atomicpb.AddFilesRequest{
			Paths: []string{"README.md"},
			Meta:  &atomicpb.RequestMeta{RequestId: id},
		}, reqs[0]), "received %v", reqs[0])
	})

	t.Run("fills an empty ID and keeps observed_at", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		observedAt := &timestamppb.Timestamp{Seconds: 1_700_000_000, Nanos: 5}
		meta := &atomicpb.RequestMeta{ObservedAt: observedAt}
		req := &atomicpb.AddFilesRequest{Meta: meta, DryRun: true}
		require.NoError(t, addFiles(t.Context(), conn, req))

		require.Same(t, meta, req.GetMeta())
		require.Regexp(t, uuidV4, meta.GetRequestId())
		require.Same(t, observedAt, meta.GetObservedAt())
		require.True(t, proto.Equal(&timestamppb.Timestamp{Seconds: 1_700_000_000, Nanos: 5}, observedAt))

		reqs := f.requests(addFilesMethod)
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(&atomicpb.AddFilesRequest{
			Meta: &atomicpb.RequestMeta{
				RequestId:  meta.GetRequestId(),
				ObservedAt: &timestamppb.Timestamp{Seconds: 1_700_000_000, Nanos: 5},
			},
			DryRun: true,
		}, reqs[0]), "received %v", reqs[0])
	})

	t.Run("keeps an ID the caller set and observed_at", func(t *testing.T) {
		f := &fakeAtomicd{}
		// A reader that fails proves no ID was generated.
		_, conn := connectRandom(t, f, iotest.ErrReader(errors.New("no randomness")))

		req := &atomicpb.AddFilesRequest{Meta: &atomicpb.RequestMeta{
			RequestId:  "caller-chosen-id",
			ObservedAt: &timestamppb.Timestamp{Seconds: 42},
		}}
		want := proto.Clone(req)
		require.NoError(t, addFiles(t.Context(), conn, req))

		require.True(t, proto.Equal(want, req), "request changed to %v", req)
		reqs := f.requests(addFilesMethod)
		require.Len(t, reqs, 1)
		require.True(t, proto.Equal(want, reqs[0]), "received %v", reqs[0])
	})

	t.Run("reads a known ID from a seeded reader", func(t *testing.T) {
		f := &fakeAtomicd{}
		seed := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f}
		_, conn := connectRandom(t, f, bytes.NewReader(seed))

		req := &atomicpb.AddFilesRequest{}
		require.NoError(t, addFiles(t.Context(), conn, req))

		// The version nibble of byte 6 becomes 4 and the variant bits of
		// byte 8 become 10.
		require.Equal(t, "00010203-0405-4607-8809-0a0b0c0d0e0f", req.GetMeta().GetRequestId())
		reqs := f.requests(addFilesMethod)
		require.Len(t, reqs, 1)
		require.Equal(t, "00010203-0405-4607-8809-0a0b0c0d0e0f", reqs[0].(*atomicpb.AddFilesRequest).GetMeta().GetRequestId())
	})

	t.Run("reuses the ID when the same request is resent", func(t *testing.T) {
		f := &fakeAtomicd{}
		_, conn := connect(t, f)

		req := &atomicpb.AddFilesRequest{}
		require.NoError(t, addFiles(t.Context(), conn, req))
		require.NoError(t, addFiles(t.Context(), conn, req))

		reqs := f.requests(addFilesMethod)
		require.Len(t, reqs, 2)
		first := reqs[0].(*atomicpb.AddFilesRequest).GetMeta().GetRequestId()
		require.Regexp(t, uuidV4, first)
		require.Equal(t, first, reqs[1].(*atomicpb.AddFilesRequest).GetMeta().GetRequestId())
		require.Equal(t, first, req.GetMeta().GetRequestId())
	})

	t.Run("a reader that fails stops the call before anything is sent", func(t *testing.T) {
		f := &fakeAtomicd{}
		errNoRandomness := errors.New("no randomness")
		_, conn := connectRandom(t, f, iotest.ErrReader(errNoRandomness))

		req := &atomicpb.AddFilesRequest{Paths: []string{"README.md"}}
		err := addFiles(t.Context(), conn, req)
		require.ErrorIs(t, err, errNoRandomness)
		require.Empty(t, f.received())
		require.Nil(t, req.GetMeta())

		// A short read fails the call in the same way.
		g := &fakeAtomicd{}
		_, conn = connectRandom(t, g, bytes.NewReader(make([]byte, 15)))
		err = addFiles(t.Context(), conn, &atomicpb.AddFilesRequest{})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Empty(t, g.received())
	})

	t.Run("a request without RequestMeta reaches atomicd unchanged", func(t *testing.T) {
		f := &fakeAtomicd{}
		// A reader that fails proves no ID was generated.
		_, conn := connectRandom(t, f, iotest.ErrReader(errors.New("no randomness")))

		capsReq := &atomicpb.GetCapabilitiesRequest{}
		_, err := atomicpb.NewDaemonServiceClient(conn).GetCapabilities(t.Context(), capsReq)
		require.NoError(t, err)

		statusReq := &atomicpb.StatusRequest{Repository: &atomicpb.RepositoryRef{RepositoryId: []byte{1, 2, 3}}}
		wantStatus := proto.Clone(statusReq)
		_, err = atomicpb.NewRepositoryQueryServiceClient(conn).Status(t.Context(), statusReq)
		require.NoError(t, err)
		require.True(t, proto.Equal(wantStatus, statusReq))

		calls := f.received()
		require.Equal(t, []string{getCapabilitiesMethod, getCapabilitiesMethod, statusMethod}, f.methods())
		require.True(t, proto.Equal(&atomicpb.GetCapabilitiesRequest{}, calls[0].req))
		require.True(t, proto.Equal(&atomicpb.GetCapabilitiesRequest{}, calls[1].req))
		require.True(t, proto.Equal(wantStatus, calls[2].req))
	})

	t.Run("concurrent calls get distinct IDs", func(t *testing.T) {
		f := &fakeAtomicd{}
		// The seeded source is not safe for concurrent use, so the race
		// detector catches reads that are not serialised.
		_, conn := connect(t, f)

		// Negotiate first, so the callers are not serialised behind it.
		_, err := conn.Capabilities(t.Context())
		require.NoError(t, err)

		const callers = 50
		release := make(chan struct{})
		errs := make(chan error, callers)
		for range callers {
			go func() {
				<-release
				errs <- addFiles(t.Context(), conn, &atomicpb.AddFilesRequest{})
			}()
		}
		close(release)
		for range callers {
			require.NoError(t, <-errs)
		}

		ids := make(map[string]bool)
		for _, req := range f.requests(addFilesMethod) {
			id := req.(*atomicpb.AddFilesRequest).GetMeta().GetRequestId()
			require.Regexp(t, uuidV4, id)
			ids[id] = true
		}
		require.Len(t, ids, callers)
	})
}

// recordingConn is a grpc.ClientConnInterface that answers GetCapabilities
// with protocol_version 2 and records the request of every other call
// without sending it anywhere.
type recordingConn struct {
	mu   sync.Mutex
	reqs map[string]proto.Message
	sent []any
}

func (c *recordingConn) Invoke(_ context.Context, method string, args, reply any, _ ...grpc.CallOption) error {
	if method == getCapabilitiesMethod {
		proto.Merge(reply.(proto.Message), capabilities(2))
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reqs == nil {
		c.reqs = make(map[string]proto.Message)
	}
	c.reqs[method] = proto.Clone(args.(proto.Message))
	return nil
}

func (c *recordingConn) NewStream(ctx context.Context, _ *grpc.StreamDesc, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	return &recordingStream{ctx: ctx, conn: c}, nil
}

// recordingStream records every message sent on it in its conn.
type recordingStream struct {
	ctx  context.Context
	conn *recordingConn
}

func (s *recordingStream) Header() (metadata.MD, error) { return nil, nil }
func (s *recordingStream) Trailer() metadata.MD         { return nil }
func (s *recordingStream) CloseSend() error             { return nil }
func (s *recordingStream) Context() context.Context     { return s.ctx }
func (s *recordingStream) RecvMsg(any) error            { return io.EOF }

func (s *recordingStream) SendMsg(m any) error {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()
	s.conn.sent = append(s.conn.sent, proto.Clone(m.(proto.Message)))
	return nil
}

// requestMetaFields returns the top-level fields of md whose type is
// atomic.RequestMeta.
func requestMetaFields(md protoreflect.MessageDescriptor) []protoreflect.FieldDescriptor {
	want := (&atomicpb.RequestMeta{}).ProtoReflect().Descriptor().FullName()
	var fields []protoreflect.FieldDescriptor
	for i := range md.Fields().Len() {
		fd := md.Fields().Get(i)
		if fd.Message() != nil && fd.Message().FullName() == want {
			fields = append(fields, fd)
		}
	}
	return fields
}

func TestConn_request_ID_covers_every_generated_request(t *testing.T) {
	cc := &recordingConn{}
	conn, err := rpc.New(cc, seededRandom())
	require.NoError(t, err)

	// Every request type of a unary method in the generated descriptors
	// whose message has a top-level RequestMeta field.
	type unary struct {
		method string
		input  protoreflect.MessageDescriptor
		output protoreflect.MessageDescriptor
	}
	var unaries []unary
	var streamed int
	protoregistry.GlobalFiles.RangeFilesByPackage("atomic", func(fd protoreflect.FileDescriptor) bool {
		for i := range fd.Services().Len() {
			sd := fd.Services().Get(i)
			for j := range sd.Methods().Len() {
				m := sd.Methods().Get(j)
				if len(requestMetaFields(m.Input())) == 0 {
					continue
				}
				if m.IsStreamingClient() || m.IsStreamingServer() {
					streamed++
					continue
				}
				unaries = append(unaries, unary{
					method: "/" + string(sd.FullName()) + "/" + string(m.Name()),
					input:  m.Input(),
					output: m.Output(),
				})
			}
		}
		return true
	})
	require.Zero(t, streamed, "a streaming method's request carries RequestMeta")

	// Every message in the generated descriptors with a top-level
	// RequestMeta field is the request of some unary method, so the calls
	// below cover them all. At Atomic v0.22.1 there are 61 such messages;
	// the count is not pinned, so a regeneration needs no change here.
	inputs := make(map[protoreflect.FullName]bool)
	for _, u := range unaries {
		inputs[u.input.FullName()] = true
	}
	withMeta := make(map[protoreflect.FullName]bool)
	var walk func(protoreflect.MessageDescriptors)
	walk = func(mds protoreflect.MessageDescriptors) {
		for i := range mds.Len() {
			md := mds.Get(i)
			if len(requestMetaFields(md)) > 0 {
				withMeta[md.FullName()] = true
			}
			walk(md.Messages())
		}
	}
	protoregistry.GlobalFiles.RangeFilesByPackage("atomic", func(fd protoreflect.FileDescriptor) bool {
		walk(fd.Messages())
		return true
	})
	require.NotEmpty(t, withMeta)
	require.Equal(t, withMeta, inputs)

	ids := make(map[string]string)
	for _, u := range unaries {
		mt, err := protoregistry.GlobalTypes.FindMessageByName(u.input.FullName())
		require.NoError(t, err, "method %s", u.method)
		output, err := protoregistry.GlobalTypes.FindMessageByName(u.output.FullName())
		require.NoError(t, err, "method %s", u.method)

		req := mt.New().Interface()
		require.NoError(t, conn.Invoke(t.Context(), u.method, req, output.New().Interface()), "method %s", u.method)

		cc.mu.Lock()
		sent, ok := cc.reqs[u.method]
		cc.mu.Unlock()
		require.True(t, ok, "method %s was not sent", u.method)
		for _, fd := range requestMetaFields(u.input) {
			require.True(t, sent.ProtoReflect().Has(fd), "method %s: %s is unset", u.method, fd.Name())
			meta := sent.ProtoReflect().Get(fd).Message().Interface().(*atomicpb.RequestMeta)
			require.Regexp(t, uuidV4, meta.GetRequestId(), "method %s", u.method)
			require.Nil(t, meta.GetObservedAt(), "method %s", u.method)
			require.NotContains(t, ids, meta.GetRequestId(), "method %s reused an ID", u.method)
			ids[meta.GetRequestId()] = u.method

			// Clearing the meta leaves the empty request that was sent:
			// nothing else was touched.
			cleared := proto.Clone(sent)
			cleared.ProtoReflect().Clear(fd)
			require.True(t, proto.Equal(mt.New().Interface(), cleared), "method %s changed another field", u.method)
		}
	}
}

// twoMetaRequest returns the descriptor of a message, not in the contract,
// with two top-level RequestMeta fields, first and second.
func twoMetaRequest(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	common := atomicpb.File_atomic_common_common_proto
	meta := func(name string, number int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(name),
			Number:   proto.Int32(number),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".atomic.RequestMeta"),
		}
	}
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("rpc_test/two_meta.proto"),
		Package:    proto.String("rpc_test"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{common.Path()},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:  proto.String("TwoMetaRequest"),
			Field: []*descriptorpb.FieldDescriptorProto{meta("first", 1), meta("second", 2)},
		}},
	}, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return fd.Messages().Get(0)
}

func TestConn_request_ID_with_two_meta_fields(t *testing.T) {
	md := twoMetaRequest(t)
	first, second := md.Fields().ByName("first"), md.Fields().ByName("second")

	t.Run("fills each with its own ID", func(t *testing.T) {
		conn, err := rpc.New(&recordingConn{}, seededRandom())
		require.NoError(t, err)

		req := dynamicpb.NewMessage(md)
		require.NoError(t, conn.Invoke(t.Context(), addFilesMethod, req, &atomicpb.AddFilesResponse{}))

		ids := make(map[string]bool)
		for _, fd := range []protoreflect.FieldDescriptor{first, second} {
			require.True(t, req.Has(fd), "%s is unset", fd.Name())
			id := req.Get(fd).Message().Get(fd.Message().Fields().ByName("request_id")).String()
			require.Regexp(t, uuidV4, id)
			ids[id] = true
		}
		require.Len(t, ids, 2)
	})

	t.Run("a read that fails on the second leaves the request untouched", func(t *testing.T) {
		errNoRandomness := errors.New("no randomness")
		// Enough for one ID, then an error.
		random := io.MultiReader(bytes.NewReader(make([]byte, 16)), iotest.ErrReader(errNoRandomness))
		cc := &recordingConn{}
		conn, err := rpc.New(cc, random)
		require.NoError(t, err)

		req := dynamicpb.NewMessage(md)
		err = conn.Invoke(t.Context(), addFilesMethod, req, &atomicpb.AddFilesResponse{})
		require.ErrorIs(t, err, errNoRandomness)
		require.False(t, req.Has(first))
		require.False(t, req.Has(second))
		require.Empty(t, cc.reqs)
	})
}

func TestConn_request_ID_leaves_streaming_calls_alone(t *testing.T) {
	cc := &recordingConn{}
	// A reader that fails proves no ID was generated.
	conn, err := rpc.New(cc, iotest.ErrReader(errors.New("no randomness")))
	require.NoError(t, err)

	desc := &grpc.StreamDesc{StreamName: "Diff", ServerStreams: true}
	stream, err := conn.NewStream(t.Context(), desc, diffMethod)
	require.NoError(t, err)

	// No generated streaming request carries RequestMeta, so send one that
	// does to show the stream does not fill it.
	req := &atomicpb.AddFilesRequest{}
	require.NoError(t, stream.SendMsg(req))
	require.Nil(t, req.GetMeta())

	cc.mu.Lock()
	defer cc.mu.Unlock()
	require.Len(t, cc.sent, 1)
	require.True(t, proto.Equal(&atomicpb.AddFilesRequest{}, cc.sent[0].(proto.Message)))
}
