package rpc

// Regenerate atomicpb from the protos vendored under proto/. Every *.pb.go is
// removed first so that a file Atomic no longer generates is deleted rather
// than left behind.
//go:generate sh -c "rm -f atomicpb/*.pb.go"
//go:generate go tool -modfile=../tools.mod buf generate
