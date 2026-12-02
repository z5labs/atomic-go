package atomicrelease_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/z5labs/atomic-go/rpc/internal/atomicrelease"
)

func TestTagsFromLsRemote(t *testing.T) {
	out := strings.Join([]string{
		"61d8040ed25508ca00b778ae01d7c32499f1cab3\trefs/tags/v0.22.0",
		"0000000000000000000000000000000000000001\trefs/tags/v0.22.0^{}",
		"bf9893adb57dccbaa8f7e14277e02d060d74bf53\trefs/tags/v0.22.1",
		"",
		"1111111111111111111111111111111111111111\trefs/heads/main",
	}, "\n")

	tags, err := atomicrelease.TagsFromLsRemote(strings.NewReader(out))
	require.NoError(t, err)
	require.Equal(t, []string{"v0.22.0", "v0.22.1"}, tags)
}

func TestTagsFromLsRemoteRejectsALineWithoutATab(t *testing.T) {
	_, err := atomicrelease.TagsFromLsRemote(strings.NewReader("bf9893a refs/tags/v0.22.1\n"))
	require.ErrorContains(t, err, "no tab")
}

func TestLatestStable(t *testing.T) {
	for _, tc := range []struct {
		name string
		tags []string
		want string
		ok   bool
	}{
		{"compares numerically, not as text", []string{"v0.9.1", "v0.22.1", "v0.5.5"}, "v0.22.1", true},
		{"major outranks minor and patch", []string{"v0.99.99", "v1.0.0"}, "v1.0.0", true},
		{"ignores a pre-release above the newest release", []string{"v0.22.1", "v0.23.0-rc.1"}, "v0.22.1", true},
		{"ignores build metadata", []string{"v0.22.1", "v0.23.0+build.5"}, "v0.22.1", true},
		{"ignores tags that are not versions", []string{"nightly", "v0.22.1", "release-1", "0.30.0", "v0.30"}, "v0.22.1", true},
		{"ignores a leading zero", []string{"v0.22.1", "v0.023.0"}, "v0.22.1", true},
		{"nothing stable", []string{"v0.23.0-beta", "nightly"}, "", false},
		{"no tags", nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := atomicrelease.LatestStable(tc.tags)
			require.Equal(t, tc.ok, ok)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestNewer(t *testing.T) {
	newer, err := atomicrelease.Newer("v0.23.0", "v0.22.1")
	require.NoError(t, err)
	require.True(t, newer)

	newer, err = atomicrelease.Newer("v0.22.1", "v0.22.1")
	require.NoError(t, err)
	require.False(t, newer)

	newer, err = atomicrelease.Newer("v0.22.0", "v0.22.1")
	require.NoError(t, err)
	require.False(t, newer)

	_, err = atomicrelease.Newer("v0.23.0", "v0.22.1-rc.1")
	require.ErrorContains(t, err, "not a stable semantic version")
}

const commonProto = `syntax = "proto3";

package atomic;

// Shared generated constant for GetCapabilities and x-atomic-contract-version.
enum ContractVersion {
  CONTRACT_VERSION_UNSPECIFIED = 0;
  reserved 1;
  CONTRACT_VERSION_2 = 2;
}

message RepositoryRef {
  string repository_id = 1;
}
`

func TestContractRevision(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proto string
		want  int
	}{
		{"revision 2", commonProto, 2},
		{"a third value", strings.Replace(commonProto, "CONTRACT_VERSION_2 = 2;", "CONTRACT_VERSION_2 = 2;\n  CONTRACT_VERSION_3 = 3;", 1), 3},
		{"a line comment does not count", strings.Replace(commonProto, "CONTRACT_VERSION_2 = 2;", "CONTRACT_VERSION_2 = 2;\n  // CONTRACT_VERSION_3 = 3;", 1), 2},
		{"a block comment does not count", strings.Replace(commonProto, "CONTRACT_VERSION_2 = 2;", "CONTRACT_VERSION_2 = 2;\n  /* CONTRACT_VERSION_3 = 3; */", 1), 2},
		{"a value with options", strings.Replace(commonProto, "CONTRACT_VERSION_2 = 2;", "CONTRACT_VERSION_2 = 2 [deprecated = true];\n  CONTRACT_VERSION_3 = 3;", 1), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"common/common.proto":   {Data: []byte(tc.proto)},
				"services/daemon.proto": {Data: []byte("syntax = \"proto3\";\n// mentions CONTRACT_VERSION_9 = 9 outside the enum\nmessage X { int32 CONTRACT_VERSION_7 = 1; }\n")},
				"README.md":             {Data: []byte("enum ContractVersion { CONTRACT_VERSION_8 = 8; }")},
			}
			got, err := atomicrelease.ContractRevision(fsys)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestContractRevisionFindsTheEnumInAnyFile(t *testing.T) {
	fsys := fstest.MapFS{
		"common/common.proto":           {Data: []byte("syntax = \"proto3\";\n")},
		"versioning/contract.proto":     {Data: []byte("enum ContractVersion { CONTRACT_VERSION_UNSPECIFIED = 0; CONTRACT_VERSION_4 = 4; }")},
		"services/daemon_service.proto": {Data: []byte("service DaemonService {}")},
	}
	got, err := atomicrelease.ContractRevision(fsys)
	require.NoError(t, err)
	require.Equal(t, 4, got)
}

func TestContractRevisionWithoutTheEnum(t *testing.T) {
	_, err := atomicrelease.ContractRevision(fstest.MapFS{
		"common/common.proto": {Data: []byte("syntax = \"proto3\";\nenum Other { OTHER_UNSPECIFIED = 0; }\n")},
	})
	require.ErrorIs(t, err, atomicrelease.ErrNoContractVersion)
}

func TestContractRevisionWithOnlyUnspecified(t *testing.T) {
	_, err := atomicrelease.ContractRevision(fstest.MapFS{
		"common/common.proto": {Data: []byte("enum ContractVersion { CONTRACT_VERSION_UNSPECIFIED = 0; }")},
	})
	require.ErrorIs(t, err, atomicrelease.ErrNoContractVersion)
}

func TestContractRevisionDeclaredTwice(t *testing.T) {
	_, err := atomicrelease.ContractRevision(fstest.MapFS{
		"a.proto": {Data: []byte("enum ContractVersion { CONTRACT_VERSION_2 = 2; }")},
		"b.proto": {Data: []byte("enum ContractVersion { CONTRACT_VERSION_3 = 3; }")},
	})
	require.ErrorContains(t, err, "declared 2 times")
}

const readme = "# Atomic's contract, revision 2\n\n" +
	"| | |\n" +
	"|---|---|\n" +
	"| Repository | [atomicdotdev/atomic](https://github.com/atomicdotdev/atomic) |\n" +
	"| Tag | `v0.22.1` |\n" +
	"| Commit | [`bf9893adb57dccbaa8f7e14277e02d060d74bf53`](https://github.com/atomicdotdev/atomic/tree/bf9893adb57dccbaa8f7e14277e02d060d74bf53/libatomic/proto/atomic) |\n" +
	"| Source path | `libatomic/proto/atomic/` |\n\n" +
	"Only move it to a libatomic commit whose highest value is still 2.\n"

func TestPinnedTag(t *testing.T) {
	tag, err := atomicrelease.PinnedTag([]byte(readme))
	require.NoError(t, err)
	require.Equal(t, "v0.22.1", tag)
}

func TestPinnedTagWithoutATagRow(t *testing.T) {
	_, err := atomicrelease.PinnedTag([]byte("# nothing here\n"))
	require.ErrorIs(t, err, atomicrelease.ErrPinNotFound)
}

func TestSetPin(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	got, err := atomicrelease.SetPin([]byte(readme), "v0.23.0", sha)
	require.NoError(t, err)

	want := strings.NewReplacer(
		"`v0.22.1`", "`v0.23.0`",
		"bf9893adb57dccbaa8f7e14277e02d060d74bf53", sha,
	).Replace(readme)
	require.Equal(t, want, string(got))

	tag, err := atomicrelease.PinnedTag(got)
	require.NoError(t, err)
	require.Equal(t, "v0.23.0", tag)
}

func TestSetPinRejectsBadInput(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name   string
		readme string
		tag    string
		sha    string
		want   string
	}{
		{"pre-release tag", readme, "v0.23.0-rc.1", sha, "not a stable semantic version"},
		{"short sha", readme, "v0.23.0", "0123456", "not a full lowercase commit SHA"},
		{"no commit row", strings.Replace(readme, "| Commit |", "| Revision |", 1), "v0.23.0", sha, "want one Commit row, found 0"},
		{"two tag rows", readme + "| Tag | `v0.1.0` |\n", "v0.23.0", sha, "want one Tag row, found 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := atomicrelease.SetPin([]byte(tc.readme), tc.tag, tc.sha)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

const (
	pkgRPC      = "github.com/z5labs/atomic-go/rpc/v2"
	pkgAtomicpb = "github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

func TestParseAPIDiff(t *testing.T) {
	report := strings.Join([]string{
		"=== " + pkgRPC,
		"=== " + pkgAtomicpb,
		"Incompatible changes:",
		"- Foo: removed",
		"- (*Bar).Baz: changed from func() string to func() int32",
		"Compatible changes:",
		"- Qux: added",
		"=== " + pkgRPC + "/gone removed",
		"=== " + pkgRPC + "/fresh added",
		"",
	}, "\n")

	got, err := atomicrelease.ParseAPIDiff(strings.NewReader(report))
	require.NoError(t, err)
	require.Equal(t, atomicrelease.APIDiff{
		Incompatible: []atomicrelease.Change{
			{Package: pkgAtomicpb, Description: "Foo: removed"},
			{Package: pkgAtomicpb, Description: "(*Bar).Baz: changed from func() string to func() int32"},
			{Package: pkgRPC + "/gone", Description: "package removed"},
		},
		Compatible: []atomicrelease.Change{
			{Package: pkgAtomicpb, Description: "Qux: added"},
			{Package: pkgRPC + "/fresh", Description: "package added"},
		},
	}, got)
}

func TestParseAPIDiffWithNoChanges(t *testing.T) {
	got, err := atomicrelease.ParseAPIDiff(strings.NewReader("=== " + pkgRPC + "\n=== " + pkgAtomicpb + "\n"))
	require.NoError(t, err)
	require.Empty(t, got.Incompatible)
	require.Empty(t, got.Compatible)
}

func TestParseAPIDiffRejectsUnknownOutput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		report string
		want   string
	}{
		{"an item before any heading", "=== " + pkgRPC + "\n- Foo: removed\n", "unrecognised apidiff output"},
		{"a heading apidiff does not print", "=== " + pkgRPC + "\nBreaking changes:\n- Foo: removed\n", "unrecognised apidiff output"},
		{"output before any section", "Incompatible changes:\n", "outside a package section"},
		{"output after a removed package", "=== " + pkgRPC + " removed\nCompatible changes:\n", "outside a package section"},
		{"a malformed header", "=== " + pkgRPC + " renamed\n", "malformed section header"},
		{"an empty header", "=== \n", "malformed section header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := atomicrelease.ParseAPIDiff(strings.NewReader(tc.report))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func proposal(diff atomicrelease.APIDiff) atomicrelease.Proposal {
	return atomicrelease.Proposal{
		Tree:   "rpc/v2",
		OldTag: "v0.22.1",
		NewTag: "v0.23.0",
		Commit: "0123456789abcdef0123456789abcdef01234567",
		Diff:   diff,
		RunURL: "https://github.com/z5labs/atomic-go/actions/runs/1",
	}
}

func TestProposalCompatible(t *testing.T) {
	p := proposal(atomicrelease.APIDiff{
		Compatible: []atomicrelease.Change{{Package: pkgAtomicpb, Description: "Qux: added"}},
	})

	require.Equal(t, "feat(rpc): update rpc/v2 to atomic v0.23.0", p.Title())

	body, err := p.Body()
	require.NoError(t, err)
	require.Contains(t, body, "from `v0.22.1` to `v0.23.0`")
	require.Contains(t, body, "0123456789abcdef0123456789abcdef01234567")
	require.Contains(t, body, "### Incompatible\n\nNone.\n")
	require.Contains(t, body, "### Compatible\n\n`"+pkgAtomicpb+"`\n\n- `Qux: added`\n")
	require.Contains(t, body, "[this run](https://github.com/z5labs/atomic-go/actions/runs/1)")
	require.NotContains(t, body, "BREAKING CHANGE")
}

func TestProposalIncompatible(t *testing.T) {
	p := proposal(atomicrelease.APIDiff{
		Incompatible: []atomicrelease.Change{
			{Package: pkgAtomicpb, Description: "Foo: removed"},
			{Package: pkgRPC, Description: "Dial: changed from func() to func(int)"},
		},
	})

	require.Equal(t, "feat(rpc)!: update rpc/v2 to atomic v0.23.0", p.Title())

	body, err := p.Body()
	require.NoError(t, err)
	require.Contains(t, body, "### Incompatible\n\n`"+pkgRPC+"`\n\n- `Dial: changed from func() to func(int)`\n\n`"+pkgAtomicpb+"`\n\n- `Foo: removed`\n")
	require.Contains(t, body, "### Compatible\n\nNone.\n")
	require.True(t, strings.HasSuffix(body,
		"\nBREAKING CHANGE: Atomic v0.23.0 changes rpc/v2's Go API incompatibly:\n"+
			"- "+pkgAtomicpb+": Foo: removed\n"+
			"- "+pkgRPC+": Dial: changed from func() to func(int)\n"), body)
}

func TestProposalWithoutRunURL(t *testing.T) {
	p := proposal(atomicrelease.APIDiff{})
	p.RunURL = ""
	body, err := p.Body()
	require.NoError(t, err)
	require.Contains(t, body, "Opened by `.github/workflows/atomic-release.yaml`. ")
}

func TestProposalCountsCompatibleChangesWhenTheyDoNotFit(t *testing.T) {
	var compatible []atomicrelease.Change
	for i := range 2000 {
		compatible = append(compatible, atomicrelease.Change{Package: pkgAtomicpb, Description: strings.Repeat("x", 40) + string(rune('a'+i%26)) + ": added"})
	}
	p := proposal(atomicrelease.APIDiff{
		Incompatible: []atomicrelease.Change{{Package: pkgAtomicpb, Description: "Foo: removed"}},
		Compatible:   compatible,
	})

	body, err := p.Body()
	require.NoError(t, err)
	require.LessOrEqual(t, len(body), 65536)
	require.Contains(t, body, "2000 compatible changes, too many to list here.")
	require.Contains(t, body, "- "+pkgAtomicpb+": Foo: removed\n")
}

func TestProposalTooManyIncompatibleChanges(t *testing.T) {
	var incompatible []atomicrelease.Change
	for range 2000 {
		incompatible = append(incompatible, atomicrelease.Change{Package: pkgAtomicpb, Description: strings.Repeat("x", 40) + ": removed"})
	}
	_, err := proposal(atomicrelease.APIDiff{Incompatible: incompatible}).Body()
	require.ErrorContains(t, err, "even without the compatible changes")
}

func TestRevisionIssue(t *testing.T) {
	i := atomicrelease.RevisionIssue{
		Revision:  3,
		Tag:       "v0.30.0",
		Commit:    "0123456789abcdef0123456789abcdef01234567",
		Tree:      "rpc/v2",
		PinnedTag: "v0.22.1",
		RunURL:    "https://github.com/z5labs/atomic-go/actions/runs/1",
	}

	require.Equal(t, "rpc/v3: add a client for Atomic contract revision 3", i.Title())

	body := i.Body()
	require.Contains(t, body, "`v0.30.0`")
	require.Contains(t, body, "`0123456789abcdef0123456789abcdef01234567`")
	require.Contains(t, body, "`CONTRACT_VERSION_3`")
	require.Contains(t, body, "`rpc/v2`, which stays pinned to `v0.22.1`")
	require.True(t, strings.HasSuffix(body, atomicrelease.IssueMarker(3)+"\n"))
}

func TestIssueMarkerIsPerRevision(t *testing.T) {
	require.Equal(t, "<!-- atomic-release: contract revision 3 -->", atomicrelease.IssueMarker(3))
	require.NotEqual(t, atomicrelease.IssueMarker(3), atomicrelease.IssueMarker(4))
}
