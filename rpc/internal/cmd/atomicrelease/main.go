// Command atomicrelease is the part of rpc/propose-update.sh that decides
// and writes text. rpc/propose-update.sh runs it; it is not meant to be run
// by hand. Each subcommand reads its input from stdin or a directory and
// writes its answer to stdout:
//
//	latest --after <tag>       < git ls-remote --tags output
//	    prints Atomic's newest stable release tag if it is newer than <tag>,
//	    and nothing otherwise
//	pinned                     < rpc/v2/proto/README.md
//	    prints the tag the pin names
//	set-pin <tag> <sha>        < rpc/v2/proto/README.md
//	    prints the README with its pin moved to <tag> and <sha>
//	revision <dir>
//	    prints the highest CONTRACT_VERSION_<N> in the .proto files under <dir>
//	pr-title | pr-body <proposal flags>  < apidiff report
//	    prints the pull request's title or body
//	issue-title | issue-body | issue-marker <issue flags>
//	    prints the issue's title, its body, or the marker that finds it again
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"

	"github.com/z5labs/atomic-go/rpc/internal/atomicrelease"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.DirFS))
}

// errUsage marks an error in how the command was called, as opposed to one in
// its input.
var errUsage = errors.New("usage")

// run carries out one subcommand. openDir opens a directory named on the
// command line.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer, openDir func(string) fs.FS) int {
	if err := dispatch(args, stdin, stdout, openDir); err != nil {
		fmt.Fprintf(stderr, "atomicrelease: %v\n", err)
		if errors.Is(err, errUsage) {
			return 2
		}
		return 1
	}
	return 0
}

func dispatch(args []string, stdin io.Reader, stdout io.Writer, openDir func(string) fs.FS) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: no subcommand", errUsage)
	}
	name, args := args[0], args[1:]
	switch name {
	case "latest":
		return latest(args, stdin, stdout)
	case "pinned":
		if len(args) != 0 {
			return fmt.Errorf("%w: pinned takes no arguments", errUsage)
		}
		readme, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		tag, err := atomicrelease.PinnedTag(readme)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, tag)
		return err
	case "set-pin":
		if len(args) != 2 {
			return fmt.Errorf("%w: set-pin <tag> <sha>", errUsage)
		}
		readme, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		out, err := atomicrelease.SetPin(readme, args[0], args[1])
		if err != nil {
			return err
		}
		_, err = stdout.Write(out)
		return err
	case "revision":
		if len(args) != 1 {
			return fmt.Errorf("%w: revision <dir>", errUsage)
		}
		n, err := atomicrelease.ContractRevision(openDir(args[0]))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, n)
		return err
	case "pr-title", "pr-body":
		return proposal(name, args, stdin, stdout)
	case "issue-title", "issue-body", "issue-marker":
		return issue(name, args, stdout)
	default:
		return fmt.Errorf("%w: unknown subcommand %q", errUsage, name)
	}
}

func latest(args []string, stdin io.Reader, stdout io.Writer) error {
	fset := flag.NewFlagSet("latest", flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	after := fset.String("after", "", "print the newest release only if it is newer than this tag")
	if err := parseFlags(fset, args); err != nil {
		return err
	}
	if *after == "" {
		return fmt.Errorf("%w: latest --after <tag>", errUsage)
	}
	tags, err := atomicrelease.TagsFromLsRemote(stdin)
	if err != nil {
		return err
	}
	tag, ok := atomicrelease.LatestStable(tags)
	if !ok {
		return errors.New("no stable release tag among the tags read")
	}
	newer, err := atomicrelease.Newer(tag, *after)
	if err != nil || !newer {
		return err
	}
	_, err = fmt.Fprintln(stdout, tag)
	return err
}

func proposal(name string, args []string, stdin io.Reader, stdout io.Writer) error {
	fset := flag.NewFlagSet(name, flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var p atomicrelease.Proposal
	fset.StringVar(&p.Tree, "tree", "", "the tree being moved, such as rpc/v2")
	fset.StringVar(&p.OldTag, "old", "", "the Atomic release the pin moves from")
	fset.StringVar(&p.NewTag, "new", "", "the Atomic release the pin moves to")
	fset.StringVar(&p.Commit, "commit", "", "the full SHA the new release points at")
	fset.StringVar(&p.RunURL, "run-url", "", "the workflow run making the proposal")
	if err := parseFlags(fset, args); err != nil {
		return err
	}
	if p.Tree == "" || p.OldTag == "" || p.NewTag == "" || p.Commit == "" {
		return fmt.Errorf("%w: %s needs --tree, --old, --new and --commit", errUsage, name)
	}
	diff, err := atomicrelease.ParseAPIDiff(stdin)
	if err != nil {
		return err
	}
	p.Diff = diff
	if name == "pr-title" {
		_, err = fmt.Fprintln(stdout, p.Title())
		return err
	}
	body, err := p.Body()
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, body)
	return err
}

func issue(name string, args []string, stdout io.Writer) error {
	fset := flag.NewFlagSet(name, flag.ContinueOnError)
	fset.SetOutput(io.Discard)
	var i atomicrelease.RevisionIssue
	revision := fset.String("revision", "", "the contract revision the release speaks")
	fset.StringVar(&i.Tag, "tag", "", "the Atomic release")
	fset.StringVar(&i.Commit, "commit", "", "the full SHA the release points at")
	fset.StringVar(&i.Tree, "tree", "", "the tree the workflow keeps up to date, such as rpc/v2")
	fset.StringVar(&i.PinnedTag, "pinned", "", "the release that tree is pinned to")
	fset.StringVar(&i.RunURL, "run-url", "", "the workflow run opening the issue")
	if err := parseFlags(fset, args); err != nil {
		return err
	}
	n, err := strconv.Atoi(*revision)
	if err != nil || n < 1 {
		return fmt.Errorf("%w: %s needs --revision <N>, a positive integer", errUsage, name)
	}
	i.Revision = n
	if name == "issue-marker" {
		_, err = fmt.Fprintln(stdout, atomicrelease.IssueMarker(n))
		return err
	}
	if i.Tag == "" || i.Commit == "" || i.Tree == "" || i.PinnedTag == "" {
		return fmt.Errorf("%w: %s needs --tag, --commit, --tree and --pinned", errUsage, name)
	}
	if name == "issue-title" {
		_, err = fmt.Fprintln(stdout, i.Title())
		return err
	}
	_, err = io.WriteString(stdout, i.Body())
	return err
}

func parseFlags(fset *flag.FlagSet, args []string) error {
	if err := fset.Parse(args); err != nil {
		return fmt.Errorf("%w: %s: %v", errUsage, fset.Name(), err)
	}
	if fset.NArg() != 0 {
		return fmt.Errorf("%w: %s: unexpected arguments %q", errUsage, fset.Name(), fset.Args())
	}
	return nil
}
