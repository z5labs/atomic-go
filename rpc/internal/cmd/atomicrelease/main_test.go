package main

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

const lsRemote = "61d8040ed25508ca00b778ae01d7c32499f1cab3\trefs/tags/v0.22.0\n" +
	"bf9893adb57dccbaa8f7e14277e02d060d74bf53\trefs/tags/v0.22.1\n" +
	"2222222222222222222222222222222222222222\trefs/tags/v0.23.0-rc.1\n"

const readme = "| Tag | `v0.22.1` |\n" +
	"| Commit | [`bf9893adb57dccbaa8f7e14277e02d060d74bf53`](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/proto/atomic) |\n"

const sha = "0123456789abcdef0123456789abcdef01234567"

func noDirs(t *testing.T) func(string) fs.FS {
	return func(dir string) fs.FS {
		t.Fatalf("unexpected directory %q opened", dir)
		return nil
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func runWith(t *testing.T, stdin string, openDir func(string) fs.FS, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(stdin), &stdout, &stderr, openDir)
	return result{code, stdout.String(), stderr.String()}
}

func TestLatest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after string
		want  string
	}{
		{"newer release", "v0.22.0", "v0.22.1\n"},
		{"already pinned to the newest", "v0.22.1", ""},
		{"pinned ahead of the newest", "v0.23.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runWith(t, lsRemote, noDirs(t), "latest", "--after", tc.after)
			require.Equal(t, 0, r.code, r.stderr)
			require.Equal(t, tc.want, r.stdout)
		})
	}
}

func TestLatestFailures(t *testing.T) {
	r := runWith(t, "", noDirs(t), "latest", "--after", "v0.22.1")
	require.Equal(t, 1, r.code)
	require.Contains(t, r.stderr, "no stable release tag")

	r = runWith(t, lsRemote, noDirs(t), "latest")
	require.Equal(t, 2, r.code)

	r = runWith(t, lsRemote, noDirs(t), "latest", "--after", "main")
	require.Equal(t, 1, r.code)
	require.Contains(t, r.stderr, `"main" is not a stable semantic version`)
}

func TestPinnedAndSetPin(t *testing.T) {
	r := runWith(t, readme, noDirs(t), "pinned")
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, "v0.22.1\n", r.stdout)

	r = runWith(t, readme, noDirs(t), "set-pin", "v0.23.0", sha)
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, strings.NewReplacer("v0.22.1", "v0.23.0", "bf9893adb57dccbaa8f7e14277e02d060d74bf53", sha).Replace(readme), r.stdout)

	r = runWith(t, readme, noDirs(t), "set-pin", "v0.23.0")
	require.Equal(t, 2, r.code)
}

func TestRevision(t *testing.T) {
	var opened string
	openDir := func(dir string) fs.FS {
		opened = dir
		return fstest.MapFS{
			"common/common.proto": {Data: []byte("enum ContractVersion {\n  CONTRACT_VERSION_UNSPECIFIED = 0;\n  CONTRACT_VERSION_2 = 2;\n}\n")},
		}
	}
	r := runWith(t, "", openDir, "revision", "/tmp/atomic/libatomic/proto/atomic")
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, "2\n", r.stdout)
	require.Equal(t, "/tmp/atomic/libatomic/proto/atomic", opened)
}

func TestPullRequest(t *testing.T) {
	report := "=== github.com/z5labs/atomic-go/rpc/v2/atomicpb\nIncompatible changes:\n- Foo: removed\n"
	args := []string{"--tree", "rpc/v2", "--old", "v0.22.1", "--new", "v0.23.0", "--commit", sha}

	r := runWith(t, report, noDirs(t), append([]string{"pr-title"}, args...)...)
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, "feat(rpc)!: update rpc/v2 to atomic v0.23.0\n", r.stdout)

	r = runWith(t, report, noDirs(t), append([]string{"pr-body"}, args...)...)
	require.Equal(t, 0, r.code, r.stderr)
	require.Contains(t, r.stdout, "BREAKING CHANGE: Atomic v0.23.0 changes rpc/v2's Go API incompatibly:\n- github.com/z5labs/atomic-go/rpc/v2/atomicpb: Foo: removed\n")

	r = runWith(t, "Breaking:\n", noDirs(t), append([]string{"pr-body"}, args...)...)
	require.Equal(t, 1, r.code)
	require.Contains(t, r.stderr, "outside a package section")

	r = runWith(t, report, noDirs(t), "pr-title", "--tree", "rpc/v2")
	require.Equal(t, 2, r.code)
}

func TestIssue(t *testing.T) {
	args := []string{"--revision", "3", "--tag", "v0.30.0", "--commit", sha, "--tree", "rpc/v2", "--pinned", "v0.22.1"}

	r := runWith(t, "", noDirs(t), append([]string{"issue-title"}, args...)...)
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, "rpc/v3: add a client for Atomic contract revision 3\n", r.stdout)

	r = runWith(t, "", noDirs(t), append([]string{"issue-body"}, args...)...)
	require.Equal(t, 0, r.code, r.stderr)
	require.True(t, strings.HasSuffix(r.stdout, "<!-- atomic-release: contract revision 3 -->\n"))

	r = runWith(t, "", noDirs(t), "issue-marker", "--revision", "3")
	require.Equal(t, 0, r.code, r.stderr)
	require.Equal(t, "<!-- atomic-release: contract revision 3 -->\n", r.stdout)

	r = runWith(t, "", noDirs(t), "issue-marker", "--revision", "three")
	require.Equal(t, 2, r.code)

	r = runWith(t, "", noDirs(t), "issue-body", "--revision", "3")
	require.Equal(t, 2, r.code)
}

func TestUsage(t *testing.T) {
	r := runWith(t, "", noDirs(t))
	require.Equal(t, 2, r.code)
	require.Contains(t, r.stderr, "no subcommand")

	r = runWith(t, "", noDirs(t), "merge")
	require.Equal(t, 2, r.code)
	require.Contains(t, r.stderr, `unknown subcommand "merge"`)

	r = runWith(t, "", noDirs(t), "pinned", "extra")
	require.Equal(t, 2, r.code)
}
