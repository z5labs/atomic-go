// Package rpc is atomic-go's client for revision 2 of the gRPC contract that
// atomicd serves. Its generated types and stubs are in package atomicpb; see
// rpc/README.md for how the rpc/vN trees track Atomic's contract revisions.
package rpc

// Regenerate atomicpb from the protos vendored under proto/. Every *.pb.go is
// removed first so that a file Atomic no longer generates is deleted rather
// than left behind.
//go:generate sh -c "rm -f atomicpb/*.pb.go"
//go:generate go tool -modfile=../tools.mod buf generate
