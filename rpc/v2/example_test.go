package rpc_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	rpc "github.com/z5labs/atomic-go/rpc/v2"
	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// ExampleNew wires rpc/v2 together at a program's edge and makes three calls
// through it: ResolveRepository, a Record whose request ID the Conn fills in,
// and a fenced Record that atomicd refuses because the view moved.
//
// atomicd is a fake served on an in-memory listener, and the Dialer hands
// rpc.Dial a connection to that listener where a program would open the
// Unix-domain socket atomicd listens on. The request IDs come from a seeded
// generator where a program would pass crypto/rand.Reader, so the run is the
// same every time.
func ExampleNew() {
	ctx := context.Background()

	// The fake atomicd.
	listener := bufconn.Listen(1 << 20)
	daemon := &exampleAtomicd{}
	srv := grpc.NewServer()
	atomicpb.RegisterDaemonServiceServer(srv, exampleDaemonService{})
	atomicpb.RegisterRepositoryMutationServiceServer(srv, exampleMutationService{a: daemon})
	go func() { _ = srv.Serve(listener) }()
	defer srv.Stop()

	// The program's edge: the Dialer, the connection and the Conn that
	// negotiates contract revision 2 and fills in request IDs.
	cc, err := rpc.Dial(listenerDialer{listener}, "/run/user/1000/atomic/atomicd.sock")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer cc.Close()

	conn, err := rpc.New(cc, rand.NewChaCha8([32]byte{}))
	if err != nil {
		fmt.Println(err)
		return
	}

	// Resolve the working copy to the repository every later call names.
	resolved, err := atomicpb.NewDaemonServiceClient(conn).ResolveRepository(ctx, &atomicpb.ResolveRepositoryRequest{
		Path: "/home/alice/notes",
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	repo := resolved.GetRepository()
	fmt.Printf("resolved %s to workspace %s\n", resolved.GetWorkspace().GetRootPath(), repo.GetWorkspaceId())

	// Record. The request carries no RequestMeta; the Conn adds one, with a
	// request ID, to the request itself, and atomicd echoes it.
	mutations := atomicpb.NewRepositoryMutationServiceClient(conn)
	req := &atomicpb.RecordRequest{Repository: repo, Message: "first draft"}
	recorded, err := mutations.Record(ctx, req)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("recorded with request ID", req.GetMeta().GetRequestId())
	fmt.Println("atomicd echoed it:", recorded.GetMeta().GetRequestId() == req.GetMeta().GetRequestId())

	// Another client records on the same view, so the view state this
	// program last saw is stale, and a Record fenced on it fails.
	daemon.recordElsewhere()
	_, err = mutations.Record(ctx, &atomicpb.RecordRequest{
		Repository: repo,
		Message:    "second draft",
		Expected: &atomicpb.ExpectedState{
			Kind: &atomicpb.ExpectedState_MerkleRoot{MerkleRoot: recorded.GetViewMerkle()},
		},
	})
	fmt.Println(rpc.CodeOf(err))
	fmt.Println(status.Code(err))
	// Output:
	// resolved /home/alice/notes to workspace ws-1
	// recorded with request ID d9877ece-6d36-4aac-9a6f-419ec627c76b
	// atomicd echoed it: true
	// ERROR_CODE_VIEW_STALE
	// FailedPrecondition
}

// listenerDialer is a [rpc.Dialer] that connects every DialUnix to an
// in-memory listener instead of a Unix-domain socket.
type listenerDialer struct {
	listener *bufconn.Listener
}

func (d listenerDialer) DialUnix(ctx context.Context, _ string) (net.Conn, error) {
	return d.listener.DialContext(ctx)
}

// exampleAtomicd is the state of ExampleNew's fake atomicd: one repository
// with one view, whose merkle root changes with every record.
type exampleAtomicd struct {
	mu sync.Mutex
	// records counts the records on the view; the merkle root is derived
	// from it.
	records byte
}

// root returns the view's merkle root. The caller holds mu.
func (a *exampleAtomicd) root() *atomicpb.Hash {
	return &atomicpb.Hash{Value: []byte{a.records}, Algorithm: atomicpb.HashAlgorithm_HASH_ALGORITHM_BLAKE3}
}

// recordElsewhere moves the view as a record by another client would.
func (a *exampleAtomicd) recordElsewhere() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records++
}

type exampleDaemonService struct {
	atomicpb.UnimplementedDaemonServiceServer
}

func (exampleDaemonService) GetCapabilities(context.Context, *atomicpb.GetCapabilitiesRequest) (*atomicpb.GetCapabilitiesResponse, error) {
	return &atomicpb.GetCapabilitiesResponse{ProtocolVersion: 2, ImplementationVersion: "0.22.1"}, nil
}

func (exampleDaemonService) ResolveRepository(_ context.Context, req *atomicpb.ResolveRepositoryRequest) (*atomicpb.ResolveRepositoryResponse, error) {
	return &atomicpb.ResolveRepositoryResponse{
		Repository: &atomicpb.RepositoryRef{
			Authority:    "local",
			RepositoryId: []byte{0x0a, 0x0b, 0x0c, 0x0d},
			WorkspaceId:  proto.String("ws-1"),
		},
		Workspace: &atomicpb.WorkspaceInfo{WorkspaceId: "ws-1", RootPath: req.GetPath()},
	}, nil
}

type exampleMutationService struct {
	atomicpb.UnimplementedRepositoryMutationServiceServer
	a *exampleAtomicd
}

// Record fails with VIEW_STALE, worded as atomicd words it, when the
// request is fenced on a merkle root other than the view's.
func (s exampleMutationService) Record(_ context.Context, req *atomicpb.RecordRequest) (*atomicpb.RecordResponse, error) {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if want := req.GetExpected().GetMerkleRoot(); want != nil && !proto.Equal(want, s.a.root()) {
		return nil, status.Error(codes.FailedPrecondition, "atomic:VIEW_STALE: the view has moved since the expected merkle root")
	}
	s.a.records++
	return &atomicpb.RecordResponse{
		ViewMerkle: s.a.root(),
		Meta:       &atomicpb.ResponseMeta{RequestId: req.GetMeta().GetRequestId()},
	}, nil
}
