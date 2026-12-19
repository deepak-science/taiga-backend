#!/usr/bin/env bash
# Refuses AI attribution lines: a Co-Authored-By trailer naming Claude or Anthropic, a Claude-Session trailer, "Generated with Claude Code" and claude.ai/code links.
# Ordinary mentions of Claude are fine.
# Usage: check-attribution.sh commits <rev-range>   every commit message in the range, e.g. origin/master..HEAD
#        check-attribution.sh body [<file>]         a PR description, from the file or stdin
#        check-attribution.sh self-test
set -euo pipefail

pattern='^[[:space:]]*co-authored-by:.*(claude|anthropic)|^[[:space:]]*claude-session:|generated with \[?claude code|claude\.ai/code'

# Prints each offending line of stdin as "<label>:<line number>: <text>"; fails when there is one.
scan() {
	local label=$1 hits
	hits=$(grep -inE -- "$pattern" || true)
	[[ -z $hits ]] && return 0
	while IFS= read -r hit; do
		echo "attribution line in ${label}:${hit}" >&2
	done <<<"$hits"
	return 1
}

check_commits() {
	local range=${1:?usage: check-attribution.sh commits <rev-range>} bad=0 sha shas
	# Its own assignment, so a range git can't resolve fails the check instead of passing an empty list.
	shas=$(git rev-list "$range") || return 1
	for sha in $shas; do
		git log -1 --format=%B "$sha" | scan "commit ${sha:0:12}" || bad=1
	done
	return "$bad"
}

check_body() {
	if [[ -n ${1:-} ]]; then
		scan "PR description" <"$1"
	else
		scan "PR description"
	fi
}

self_test() {
	local fail=0 s
	local -a bad_samples=(
		"Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
		"co-authored-by: claude <noreply@example.com>"
		"Co-authored-by: Someone <bot@anthropic.com>"
		"  Co-Authored-By: CLAUDE"
		"Claude-Session: https://example.com/session/123"
		"🤖 Generated with [Claude Code](https://claude.com/claude-code)"
		"Generated with Claude Code"
		"See https://claude.ai/code/session_abc"
	)
	local -a good_samples=(
		"fix: handle Claude's API errors"
		"Co-Authored-By: Jane Doe <jane@example.com>"
		"docs: mention that Claude Code can run the tests"
		"Reviewed with claude, then by hand"
		"The claude.ai website"
	)
	for s in "${bad_samples[@]}"; do
		if printf '%s\n' "$s" | scan sample 2>/dev/null; then
			echo "self-test: not refused: $s" >&2
			fail=1
		fi
	done
	for s in "${good_samples[@]}"; do
		if ! printf '%s\n' "$s" | scan sample 2>/dev/null; then
			echo "self-test: refused: $s" >&2
			fail=1
		fi
	done
	local out
	if out=$(printf 'Summary\n\nline two\n%s\n' "${bad_samples[5]}" | check_body 2>&1); then
		echo "self-test: body check passed a generated-with line" >&2
		fail=1
	elif [[ $out != *"PR description:4:"* ]]; then
		echo "self-test: body check doesn't name the line: $out" >&2
		fail=1
	fi

	# End to end, in a throwaway repo.
	local repo
	repo=$(mktemp -d)
	# shellcheck disable=SC2064
	trap "rm -rf '$repo'" RETURN
	g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false "$@"; }
	g init -q
	g commit -q --allow-empty -m "chore: base"
	g commit -q --allow-empty -m "feat: good" -m "Mentions Claude in passing."
	local good_sha bad_sha
	good_sha=$(g rev-parse HEAD)
	g commit -q --allow-empty -m "fix: bad" -m "${bad_samples[0]}"
	bad_sha=$(g rev-parse HEAD)
	if ! (cd "$repo" && check_commits HEAD~2..HEAD~1); then
		echo "self-test: refused a clean commit" >&2
		fail=1
	fi
	if (cd "$repo" && check_commits nope..HEAD 2>/dev/null); then
		echo "self-test: passed a range git can't resolve" >&2
		fail=1
	fi
	if out=$(cd "$repo" && check_commits HEAD~2..HEAD 2>&1); then
		echo "self-test: passed a commit with a trailer" >&2
		fail=1
	elif [[ $out != *"commit ${bad_sha:0:12}:3:"* || $out == *"${good_sha:0:12}"* ]]; then
		echo "self-test: wrong commit or line named: $out" >&2
		fail=1
	fi

	((fail)) && return 1
	echo "self-test passed"
}

case ${1:-} in
commits) check_commits "${2:-}" ;;
body) check_body "${2:-}" ;;
self-test) self_test ;;
*)
	echo "usage: check-attribution.sh commits <rev-range> | body [<file>] | self-test" >&2
	exit 2
	;;
esac
