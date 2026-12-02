#!/bin/sh
# Proposes moving rpc/v2 to Atomic's newest release.
# .github/workflows/atomic-release.yaml runs it daily; see that file for when
# and with which token.
#
# It finds Atomic's highest stable release tag and compares it with the tag
# rpc/v2/proto/README.md pins. When the release is newer:
#
#   - and its ContractVersion enum still tops out at CONTRACT_VERSION_2, it
#     vendors the release's protos and LICENSE, moves the pin, regenerates,
#     runs the verify list from .claude/backlog.json, diffs rpc/v2/...'s Go API
#     with apidiff, and opens a pull request from the atomic-release/rpc-v2
#     branch, or updates the one already open;
#   - and the enum goes higher, it opens an issue asking for rpc/v<N>, unless
#     an issue for that revision already exists, open or closed.
#
# The decisions and the text are rpc/internal/cmd/atomicrelease's; this
# script fetches, runs and talks to GitHub.
#
# Run it from the repository root, on a clean checkout of the default branch:
# the pull request path rewrites the working tree. Environment:
#
#   REPO      owner/name of this repository on GitHub (required)
#   GH_TOKEN  token for `gh` and for the push. Required unless DRY_RUN is
#             "true", when `gh`'s own login will do for its reads
#   DRY_RUN   "true" to report what it would do and change nothing on GitHub:
#             no push, no pull request, no issue, no comment. Default "false"
#   APP_SLUG  the GitHub App GH_TOKEN belongs to. Required unless DRY_RUN is
#             "true": the pull request has to trigger CI, and one pushed with
#             the workflow's GITHUB_TOKEN would not
#   RUN_URL   link to the workflow run, quoted in what it opens (optional)
#   ATOMIC_REMOTE  where Atomic is fetched from
#             (default https://github.com/atomicdotdev/atomic.git)
set -eu

tree=rpc/v2
revision_of_tree=2
pin_readme="$tree/proto/README.md"
branch=atomic-release/rpc-v2
remote="${ATOMIC_REMOTE:-https://github.com/atomicdotdev/atomic.git}"
dry_run="${DRY_RUN:-false}"
run_url="${RUN_URL:-}"

: "${REPO:?REPO must name this repository, as owner/name}"
case "$dry_run" in
true | false) ;;
*)
	echo "propose-update: DRY_RUN must be true or false, not '$dry_run'" >&2
	exit 2
	;;
esac
if [ "$dry_run" = false ] && [ -z "${GH_TOKEN:-}" ]; then
	echo 'propose-update: GH_TOKEN must be set unless DRY_RUN is true' >&2
	exit 2
fi
if [ "$dry_run" = false ] && [ -z "${APP_SLUG:-}" ]; then
	echo 'propose-update: APP_SLUG is unset, so GH_TOKEN is not a GitHub App token. A pull request pushed with GITHUB_TOKEN triggers no CI; refusing to write' >&2
	exit 2
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# say prints a line to the log and, in Actions, to the run's summary page.
say() {
	printf '%s\n' "$*"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
		printf '%s\n\n' "$*" >>"$GITHUB_STEP_SUMMARY"
	fi
}

# show prints a titled file to the log and, in Actions, to the summary.
show() {
	printf '::group::%s\n' "$1"
	cat "$2"
	printf '::endgroup::\n'
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
		{
			printf '<details><summary>%s</summary>\n\n````markdown\n' "$1"
			cat "$2"
			printf '\n````\n\n</details>\n\n'
		} >>"$GITHUB_STEP_SUMMARY"
	fi
}

tool="$work/atomicrelease"
go build -o "$tool" ./rpc/internal/cmd/atomicrelease

pinned="$("$tool" pinned <"$pin_readme")"
git ls-remote --tags --refs "$remote" >"$work/tags"
latest="$("$tool" latest --after "$pinned" <"$work/tags")"
if [ -z "$latest" ]; then
	say "$tree is pinned to \`$pinned\`, which is Atomic's newest release. Nothing to do."
	exit 0
fi
say "Atomic released \`$latest\`; $tree is pinned to \`$pinned\`."

git -c advice.detachedHead=false clone --quiet --depth 1 --branch "$latest" "$remote" "$work/atomic"
sha="$(git -C "$work/atomic" rev-parse HEAD)"
revision="$("$tool" revision "$work/atomic/libatomic/proto/atomic")"
say "\`$latest\` is commit \`$sha\`, and its ContractVersion enum tops out at CONTRACT_VERSION_$revision."

propose_issue() {
	marker="$("$tool" issue-marker --revision "$revision")"
	# Every GitHub read is a command of its own, never the head of a pipeline:
	# sh has no pipefail, so a failed read piped into jq would look like "no
	# such issue" and open a duplicate. --paginate prints one JSON array per
	# page; jq reads them in turn.
	gh api --paginate "repos/$REPO/issues?state=all&per_page=100" >"$work/issues.json"
	existing="$(jq -r --arg marker "$marker" '.[] | select(.pull_request == null) | select((.body // "") | contains($marker)) | .html_url' "$work/issues.json" |
		head -n 1)"
	if [ -n "$existing" ]; then
		say "Contract revision $revision is already asked for in $existing. Nothing to do."
		return
	fi

	set -- --revision "$revision" --tag "$latest" --commit "$sha" --tree "$tree" --pinned "$pinned" --run-url "$run_url"
	title="$("$tool" issue-title "$@")"
	"$tool" issue-body "$@" >"$work/issue.md"

	if [ "$dry_run" = true ]; then
		say "Dry run: would open an issue titled \"$title\", with no labels."
		show 'Issue body' "$work/issue.md"
		return
	fi
	url="$(gh api --method POST "repos/$REPO/issues" -f title="$title" -F body=@"$work/issue.md" --jq .html_url)"
	say "Opened $url, asking for rpc/v$revision."
}

# export_api writes the export data of every package under $tree to dir $1,
# and their import paths to $1/packages.
export_api() {
	mkdir -p "$1"
	go list "./$tree/..." >"$1/packages"
	while IFS= read -r pkg; do
		go tool -modfile=rpc/tools.mod apidiff -w "$1/$(printf '%s' "$pkg" | tr / _).export" "$pkg"
	done <"$1/packages"
}

propose_pull_request() {
	owner="${REPO%%/*}"
	pr="$(gh api "repos/$REPO/pulls?state=open&head=$owner:$branch" --jq '.[0].number // empty')"
	if [ -n "$pr" ]; then
		gh api "repos/$REPO/contents/$pin_readme?ref=$branch" -H 'Accept: application/vnd.github.raw' >"$work/proposed-README.md"
		proposed="$("$tool" pinned <"$work/proposed-README.md")"
		if [ "$proposed" = "$latest" ]; then
			say "Pull request #$pr already proposes \`$latest\`. Nothing to do."
			return
		fi
		say "Pull request #$pr proposes \`$proposed\`; updating it to \`$latest\`."
	fi

	export_api "$work/old"

	rm -rf "$tree/proto/atomic"
	cp -R "$work/atomic/libatomic/proto/atomic" "$tree/proto/atomic"
	cp "$work/atomic/LICENSE" "$tree/proto/LICENSE"
	"$tool" set-pin "$latest" "$sha" <"$pin_readme" >"$work/README.md"
	cp "$work/README.md" "$pin_readme"
	go generate ./rpc/...

	# The verify list is .claude/backlog.json's, the one the backlog loop
	# runs before it opens a pull request, so this job cannot drift from it.
	jq -r '.verify[]' .claude/backlog.json >"$work/verify"
	while IFS= read -r cmd; do
		printf '::group::%s\n' "$cmd"
		sh -c "$cmd"
		printf '::endgroup::\n'
	done <"$work/verify"
	say 'The verify list passed on the regenerated code.'

	export_api "$work/new"
	while IFS= read -r pkg; do
		if grep -qxF "$pkg" "$work/new/packages"; then
			printf '=== %s\n' "$pkg"
			go tool -modfile=rpc/tools.mod apidiff "$work/old/$(printf '%s' "$pkg" | tr / _).export" "$pkg"
		else
			printf '=== %s removed\n' "$pkg"
		fi
	done <"$work/old/packages" >"$work/apidiff"
	grep -vxFf "$work/old/packages" "$work/new/packages" | sed 's/$/ added/; s/^/=== /' >>"$work/apidiff" || true
	show 'apidiff' "$work/apidiff"

	set -- --tree "$tree" --old "$pinned" --new "$latest" --commit "$sha" --run-url "$run_url"
	title="$("$tool" pr-title "$@" <"$work/apidiff")"
	"$tool" pr-body "$@" <"$work/apidiff" >"$work/pr.md"

	if [ "$dry_run" = true ]; then
		if [ -n "$pr" ]; then
			say "Dry run: would force-push $branch and retitle pull request #$pr \"$title\"."
		else
			say "Dry run: would push $branch and open a pull request titled \"$title\"."
		fi
		show 'Pull request body' "$work/pr.md"
		git status --short
		return
	fi

	bot="$APP_SLUG[bot]"
	bot_id="$(gh api "users/$(printf '%s' "$bot" | sed 's/\[/%5B/; s/\]/%5D/')" --jq .id)"
	git add -A rpc
	{
		printf '%s\n\n' "$title"
		cat "$work/pr.md"
	} >"$work/message"
	git -c user.name="$bot" -c user.email="$bot_id+$bot@users.noreply.github.com" \
		commit --quiet --file "$work/message"

	# The branch is this workflow's alone: it is rebuilt from the default
	# branch on every update, so the push replaces whatever it held.
	auth="$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 | tr -d '\n')"
	git -c http.https://github.com/.extraheader="AUTHORIZATION: basic $auth" \
		push --quiet --force "https://github.com/$REPO.git" "HEAD:refs/heads/$branch"

	if [ -n "$pr" ]; then
		url="$(gh api --method PATCH "repos/$REPO/pulls/$pr" -f title="$title" -F body=@"$work/pr.md" --jq .html_url)"
		say "Updated $url to \`$latest\`."
	else
		base="$(gh api "repos/$REPO" --jq .default_branch)"
		url="$(gh api --method POST "repos/$REPO/pulls" -f title="$title" -f head="$branch" -f base="$base" -F body=@"$work/pr.md" --jq .html_url)"
		say "Opened $url."
	fi
}

if [ "$revision" -gt "$revision_of_tree" ]; then
	propose_issue
elif [ "$revision" -eq "$revision_of_tree" ]; then
	propose_pull_request
else
	echo "propose-update: Atomic $latest tops out at contract revision $revision, below $tree's $revision_of_tree; a person has to look at this" >&2
	exit 1
fi
