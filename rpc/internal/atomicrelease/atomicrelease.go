// Package atomicrelease makes the decisions rpc/propose-update.sh needs when
// Atomic tags a release: which tag is Atomic's newest release, which contract
// revision that release speaks, where rpc/v2's pin is recorded, and what the
// pull request or issue proposing the update says.
//
// It decides and writes text, and nothing else. Fetching tags, cloning Atomic,
// regenerating code, running apidiff and talking to GitHub are the script's.
package atomicrelease

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ErrNoContractVersion is returned by [ContractRevision], wrapped, when no
// .proto file declares a ContractVersion enum with a CONTRACT_VERSION_<N>
// value.
var ErrNoContractVersion = errors.New("no ContractVersion enum with a CONTRACT_VERSION_<N> value")

// ErrPinNotFound is returned by [PinnedTag] and [SetPin], wrapped, when the
// pin README does not hold exactly one Tag row and one Commit row in the
// form rpc/v2/proto/README.md writes them.
var ErrPinNotFound = errors.New("pin table rows not found")

// version is a stable semantic version: vMAJOR.MINOR.PATCH and nothing more.
type version struct {
	major, minor, patch int
}

// stableTag matches a stable semantic version tag. A pre-release such as
// v0.23.0-rc.1, build metadata such as v0.23.0+build.1 and a leading zero
// such as v0.023.0 do not match.
var stableTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func parseStable(tag string) (version, bool) {
	m := stableTag.FindStringSubmatch(tag)
	if m == nil {
		return version{}, false
	}
	var v version
	for i, p := range []*int{&v.major, &v.minor, &v.patch} {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			// The pattern admits only digits, so this is an overflow.
			return version{}, false
		}
		*p = n
	}
	return v, true
}

func (v version) compare(w version) int {
	if c := v.major - w.major; c != 0 {
		return c
	}
	if c := v.minor - w.minor; c != 0 {
		return c
	}
	return v.patch - w.patch
}

// TagsFromLsRemote returns the tag names in the output of
// `git ls-remote --tags`, in the order they appear. Each line is a SHA, a
// tab and a ref; refs outside refs/tags/ are skipped, and so are the peeled
// ^{} entries ls-remote prints for annotated tags without --refs.
func TagsFromLsRemote(r io.Reader) ([]string, error) {
	var tags []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		_, ref, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("ls-remote line %q has no tab between SHA and ref", line)
		}
		tag, ok := strings.CutPrefix(ref, "refs/tags/")
		if !ok || strings.HasSuffix(tag, "^{}") {
			continue
		}
		tags = append(tags, tag)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading ls-remote output: %w", err)
	}
	return tags, nil
}

// LatestStable returns the highest stable semantic version among tags, and
// false when there is none. Pre-releases, tags with build metadata and tags
// that are not semantic versions at all are ignored.
func LatestStable(tags []string) (string, bool) {
	var (
		best    string
		bestVer version
		found   bool
	)
	for _, tag := range tags {
		v, ok := parseStable(tag)
		if !ok {
			continue
		}
		if !found || v.compare(bestVer) > 0 {
			best, bestVer, found = tag, v, true
		}
	}
	return best, found
}

// Newer reports whether tag is a higher stable semantic version than than.
// Both must be stable semantic versions.
func Newer(tag, than string) (bool, error) {
	v, ok := parseStable(tag)
	if !ok {
		return false, fmt.Errorf("%q is not a stable semantic version", tag)
	}
	w, ok := parseStable(than)
	if !ok {
		return false, fmt.Errorf("%q is not a stable semantic version", than)
	}
	return v.compare(w) > 0, nil
}

var (
	contractEnum    = regexp.MustCompile(`\benum\s+ContractVersion\s*\{([^}]*)\}`)
	contractValue   = regexp.MustCompile(`\bCONTRACT_VERSION_([0-9]+)\s*=`)
	lineComment     = regexp.MustCompile(`//[^\n]*`)
	blockComment    = regexp.MustCompile(`(?s)/\*.*?\*/`)
	pinTagRow       = regexp.MustCompile("(?m)^\\| Tag \\| `([^`]+)` \\|$")
	pinCommitRow    = regexp.MustCompile("(?m)^\\| Commit \\| \\[`[0-9a-f]{40}`\\]\\(https://github\\.com/atomicdotdev/atomic/tree/[0-9a-f]{40}/libatomic/proto/atomic\\) \\|$")
	fullCommitSHA   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	apidiffItemLine = regexp.MustCompile(`^- (.+)$`)
)

// ContractRevision returns the highest N among the CONTRACT_VERSION_<N>
// values of the ContractVersion enum in the .proto files under fsys. It
// reads every .proto file, so it keeps working if Atomic moves the enum to
// another file. Values inside comments do not count.
//
// The enum must be declared exactly once: two declarations mean the tree is
// not one contract, and guessing which one counts could propose regenerating
// rpc/v2 from a contract that has moved on.
func ContractRevision(fsys fs.FS) (int, error) {
	var (
		highest  = -1
		declared []string
	)
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path.Ext(name) != ".proto" {
			return nil
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		src := lineComment.ReplaceAll(blockComment.ReplaceAll(b, nil), nil)
		for _, m := range contractEnum.FindAllSubmatch(src, -1) {
			declared = append(declared, name)
			for _, v := range contractValue.FindAllSubmatch(m[1], -1) {
				n, err := strconv.Atoi(string(v[1]))
				if err != nil {
					return fmt.Errorf("%s: CONTRACT_VERSION_%s: %w", name, v[1], err)
				}
				highest = max(highest, n)
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("reading protos: %w", err)
	}
	if len(declared) > 1 {
		return 0, fmt.Errorf("ContractVersion is declared %d times, in %s", len(declared), strings.Join(declared, ", "))
	}
	if highest < 0 {
		return 0, ErrNoContractVersion
	}
	return highest, nil
}

// PinnedTag returns the Atomic tag the pin README names in its Tag row.
func PinnedTag(readme []byte) (string, error) {
	m := pinTagRow.FindAllSubmatch(readme, -1)
	if len(m) != 1 {
		return "", fmt.Errorf("%w: want one Tag row, found %d", ErrPinNotFound, len(m))
	}
	return string(m[0][1]), nil
}

// SetPin returns readme with its Tag row naming tag and its Commit row
// naming sha, both in the link text and in the link to the vendored protos.
// tag must be a stable semantic version and sha a full 40-character
// lowercase commit SHA.
func SetPin(readme []byte, tag, sha string) ([]byte, error) {
	if _, ok := parseStable(tag); !ok {
		return nil, fmt.Errorf("%q is not a stable semantic version", tag)
	}
	if !fullCommitSHA.MatchString(sha) {
		return nil, fmt.Errorf("%q is not a full lowercase commit SHA", sha)
	}
	if n := len(pinTagRow.FindAll(readme, -1)); n != 1 {
		return nil, fmt.Errorf("%w: want one Tag row, found %d", ErrPinNotFound, n)
	}
	if n := len(pinCommitRow.FindAll(readme, -1)); n != 1 {
		return nil, fmt.Errorf("%w: want one Commit row, found %d", ErrPinNotFound, n)
	}
	tagRow := "| Tag | `" + tag + "` |"
	commitRow := "| Commit | [`" + sha + "`](https://github.com/atomicdotdev/atomic/tree/" + sha + "/libatomic/proto/atomic) |"
	out := pinTagRow.ReplaceAllLiteral(readme, []byte(tagRow))
	return pinCommitRow.ReplaceAllLiteral(out, []byte(commitRow)), nil
}

// Change is one change apidiff found in a package's API.
type Change struct {
	// Package is the import path of the package that changed.
	Package string
	// Description is apidiff's description, such as "Foo: removed".
	Description string
}

// APIDiff is every change apidiff found across the packages of one tree,
// split as apidiff splits them.
type APIDiff struct {
	Incompatible []Change
	Compatible   []Change
}

// ParseAPIDiff reads a report rpc/propose-update.sh assembles from apidiff's
// output, one section per package. A section opens with a header line:
//
//	=== <import path>           apidiff's output for the package follows
//	=== <import path> removed   the package no longer exists
//	=== <import path> added     the package is new
//
// apidiff's output is an "Incompatible changes:" and a "Compatible changes:"
// heading, each followed by "- <description>" lines; either may be absent.
// A removed package is an incompatible change and an added one a compatible
// change. Any other line is an error, so a change in apidiff's output format
// stops the update rather than being read as "no changes".
func ParseAPIDiff(r io.Reader) (APIDiff, error) {
	var (
		d    APIDiff
		pkg  string
		into *[]Change
		n    int
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		n++
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "=== "); ok {
			into = nil
			switch fields := strings.Fields(rest); {
			case len(fields) == 1:
				pkg = fields[0]
			case len(fields) == 2 && fields[1] == "removed":
				pkg = ""
				d.Incompatible = append(d.Incompatible, Change{Package: fields[0], Description: "package removed"})
			case len(fields) == 2 && fields[1] == "added":
				pkg = ""
				d.Compatible = append(d.Compatible, Change{Package: fields[0], Description: "package added"})
			default:
				return APIDiff{}, fmt.Errorf("line %d: malformed section header %q", n, line)
			}
			continue
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if pkg == "" {
			return APIDiff{}, fmt.Errorf("line %d: %q is outside a package section", n, line)
		}
		switch line {
		case "Incompatible changes:":
			into = &d.Incompatible
			continue
		case "Compatible changes:":
			into = &d.Compatible
			continue
		}
		m := apidiffItemLine.FindStringSubmatch(line)
		if m == nil || into == nil {
			return APIDiff{}, fmt.Errorf("line %d: unrecognised apidiff output %q", n, line)
		}
		*into = append(*into, Change{Package: pkg, Description: m[1]})
	}
	if err := sc.Err(); err != nil {
		return APIDiff{}, fmt.Errorf("reading apidiff report: %w", err)
	}
	return d, nil
}

// Proposal is a pull request moving a tree's pin to a new Atomic release.
type Proposal struct {
	// Tree is the tree being moved, such as "rpc/v2".
	Tree string
	// OldTag and NewTag are the Atomic releases the pin moves from and to.
	OldTag, NewTag string
	// Commit is the full SHA NewTag points at.
	Commit string
	// Diff is the change to the Go API of every package under Tree.
	Diff APIDiff
	// RunURL links to the workflow run that made the proposal. It may be
	// empty.
	RunURL string
}

// maxBody is the most a proposal body may be. GitHub refuses a pull request
// body over 65,536 characters; the margin covers the text around the lists.
const maxBody = 60000

// Title returns the pull request title. It follows Conventional Commits, and
// carries "!" when the Go API changes incompatibly.
func (p Proposal) Title() string {
	bang := ""
	if len(p.Diff.Incompatible) > 0 {
		bang = "!"
	}
	return fmt.Sprintf("feat(rpc)%s: update %s to atomic %s", bang, p.Tree, p.NewTag)
}

// Body returns the pull request body: what moved, the Go API changes split
// into incompatible and compatible, and, when there are incompatible ones, a
// BREAKING CHANGE footer naming each of them.
//
// When the body would be too long for GitHub, the compatible changes are
// counted rather than listed. If it is still too long, Body returns an error
// rather than leave out an incompatible change.
func (p Proposal) Body() (string, error) {
	body := p.body(true)
	if len(body) <= maxBody {
		return body, nil
	}
	body = p.body(false)
	if len(body) <= maxBody {
		return body, nil
	}
	return "", fmt.Errorf("pull request body is %d bytes even without the compatible changes; GitHub allows 65536", len(body))
}

func (p Proposal) body(listCompatible bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Atomic released [`%s`](https://github.com/atomicdotdev/atomic/releases/tag/%s). ", p.NewTag, p.NewTag)
	fmt.Fprintf(&b, "Its `ContractVersion` enum still tops out at `CONTRACT_VERSION_2`, so this moves `%s`'s pin from `%s` to `%s` ", p.Tree, p.OldTag, p.NewTag)
	fmt.Fprintf(&b, "([`%s`](https://github.com/atomicdotdev/atomic/tree/%s/libatomic/proto/atomic)) and regenerates its code.\n\n", p.Commit, p.Commit)
	b.WriteString("The protos and `LICENSE` under `" + p.Tree + "/proto/` are copied verbatim from that commit, `go generate ./rpc/...` regenerated `" + p.Tree + "/atomicpb`, and the repository's verify list passed on the result.\n\n")

	fmt.Fprintf(&b, "## Go API changes in `%s/...`\n\n", p.Tree)
	b.WriteString("From [`apidiff`](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff), comparing the code before and after regeneration.\n\n")

	b.WriteString("### Incompatible\n\n")
	writeChanges(&b, p.Diff.Incompatible)

	b.WriteString("\n### Compatible\n\n")
	switch {
	case listCompatible:
		writeChanges(&b, p.Diff.Compatible)
	default:
		fmt.Fprintf(&b, "%d compatible changes, too many to list here. The workflow run's log has apidiff's full output.\n", len(p.Diff.Compatible))
	}

	b.WriteString("\n---\n\n")
	b.WriteString("Opened by `.github/workflows/atomic-release.yaml`")
	if p.RunURL != "" {
		fmt.Fprintf(&b, " in [this run](%s)", p.RunURL)
	}
	b.WriteString(". The workflow owns this branch: when Atomic releases again before this merges, it regenerates the branch from the default branch and force-pushes it, so commit fixes to a branch of your own.\n")

	if len(p.Diff.Incompatible) > 0 {
		fmt.Fprintf(&b, "\nBREAKING CHANGE: Atomic %s changes %s's Go API incompatibly:\n", p.NewTag, p.Tree)
		for _, c := range p.Diff.Incompatible {
			fmt.Fprintf(&b, "- %s: %s\n", c.Package, c.Description)
		}
	}
	return b.String()
}

func writeChanges(b *strings.Builder, changes []Change) {
	if len(changes) == 0 {
		b.WriteString("None.\n")
		return
	}
	sorted := slices.Clone(changes)
	slices.SortStableFunc(sorted, func(x, y Change) int { return strings.Compare(x.Package, y.Package) })
	pkg := ""
	for _, c := range sorted {
		if c.Package != pkg {
			if pkg != "" {
				b.WriteString("\n")
			}
			pkg = c.Package
			fmt.Fprintf(b, "`%s`\n\n", pkg)
		}
		fmt.Fprintf(b, "- `%s`\n", c.Description)
	}
}

// RevisionIssue is an issue asking for a new rpc/v<N> tree, opened when an
// Atomic release speaks a contract revision no tree covers.
type RevisionIssue struct {
	// Revision is the highest CONTRACT_VERSION_<N> in the release.
	Revision int
	// Tag is the Atomic release, and Commit the full SHA it points at.
	Tag, Commit string
	// Tree is the tree the workflow keeps up to date, such as "rpc/v2", and
	// PinnedTag the release it is pinned to.
	Tree, PinnedTag string
	// RunURL links to the workflow run that opened the issue. It may be empty.
	RunURL string
}

// IssueMarker returns the hidden line every issue for revision n carries.
// The workflow looks for it, in open and closed issues alike, before opening
// one, so each revision is asked for once.
func IssueMarker(n int) string {
	return fmt.Sprintf("<!-- atomic-release: contract revision %d -->", n)
}

// Title returns the issue title.
func (i RevisionIssue) Title() string {
	return fmt.Sprintf("rpc/v%d: add a client for Atomic contract revision %d", i.Revision, i.Revision)
}

// Body returns the issue body.
func (i RevisionIssue) Body() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Atomic released [`%s`](https://github.com/atomicdotdev/atomic/releases/tag/%s), ", i.Tag, i.Tag)
	fmt.Fprintf(&b, "commit [`%s`](https://github.com/atomicdotdev/atomic/tree/%s/libatomic/proto/atomic). ", i.Commit, i.Commit)
	fmt.Fprintf(&b, "Its `ContractVersion` enum goes up to `CONTRACT_VERSION_%d`.\n\n", i.Revision)
	fmt.Fprintf(&b, "Under [the policy in `rpc/README.md`](https://github.com/z5labs/atomic-go/blob/main/rpc/README.md#a-new-revision-adds-a-tree-and-freezes-the-old-one), ")
	fmt.Fprintf(&b, "that release gets a new `rpc/v%d` tree rather than a regeneration of `%s`, which stays pinned to `%s`. ", i.Revision, i.Tree, i.PinnedTag)
	fmt.Fprintf(&b, "So no pull request was opened for it.\n\n")
	b.WriteString("This issue was opened without the backlog label. Triage it into stories before the backlog loop picks any of it up.\n\n")
	b.WriteString("---\n\nOpened by `.github/workflows/atomic-release.yaml`")
	if i.RunURL != "" {
		fmt.Fprintf(&b, " in [this run](%s)", i.RunURL)
	}
	b.WriteString(".\n\n")
	b.WriteString(IssueMarker(i.Revision))
	b.WriteString("\n")
	return b.String()
}
