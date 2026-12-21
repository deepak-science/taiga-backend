#!/usr/bin/env bash
# Checks commit subjects against conventional commits (https://www.conventionalcommits.org).
# Usage: check-commits.sh <rev-range>   e.g. origin/master..HEAD (merge commits are skipped)
#        check-commits.sh --file <path>  a commit message file, as the commit-msg hook passes it (a merge being committed is skipped)
#        check-commits.sh --self-test
set -euo pipefail

types='feat|fix|perf|refactor|docs|test|build|ci|chore|style|revert'
pattern="^(${types})(\([[:alnum:]._/-]+\))?!?: [^[:space:]]"
# git's own subjects for reverts, fixups and squashes, which a rebase or merge resolves.
allowed='^(Revert "|fixup! |squash! |amend! )'

bad=0
check() {
	local sha=$1 subject=$2
	if [[ ! $subject =~ $pattern && ! $subject =~ $allowed ]]; then
		echo "not a conventional commit: ${sha:+$sha }$subject" >&2
		bad=1
	fi
}

check_range() {
	local log sha subject
	# Its own assignment, so a range git can't resolve fails the check instead of passing an empty list.
	log=$(git log --no-merges --format='%h%x09%s' "$1") || return 1
	if [[ -z $log ]]; then
		return 0
	fi
	while IFS=$'\t' read -r sha subject; do
		check "$sha" "$subject"
	done <<<"$log"
}

self_test() {
	local fail=0 s out repo
	# Each in a subshell, so the bad flag doesn't leak between samples.
	for s in "feat: add a thing" "fix(routes)!: drop a field" 'Revert "feat: add a thing"' "fixup! feat: add a thing"; do
		if ! (check "" "$s" 2>/dev/null && ((! bad)) ); then
			echo "self-test: refused: $s" >&2
			fail=1
		fi
	done
	for s in "add a thing" "feat:add a thing" "feature: add a thing" ""; do
		if (check "" "$s" 2>/dev/null && ((! bad)) ); then
			echo "self-test: not refused: $s" >&2
			fail=1
		fi
	done

	# Ranges, in a throwaway repo.
	repo=$(mktemp -d)
	# shellcheck disable=SC2064
	trap "rm -rf '$repo'" RETURN
	g() { git -C "$repo" -c user.name=test -c user.email=test@example.com -c commit.gpgsign=false "$@"; }
	g init -q
	g commit -q --allow-empty -m "chore: base"
	g commit -q --allow-empty -m "feat: good"
	g commit -q --allow-empty -m "bad subject"
	range_ok() { (cd "$repo" && check_range "$1" && ((! bad)) ); }
	if ! range_ok HEAD~2..HEAD~1; then
		echo "self-test: refused a valid range" >&2
		fail=1
	fi
	if range_ok nope..HEAD 2>/dev/null; then
		echo "self-test: passed a range git can't resolve" >&2
		fail=1
	fi
	if out=$(range_ok HEAD~2..HEAD 2>&1); then
		echo "self-test: passed a bad subject" >&2
		fail=1
	elif [[ $out != *"bad subject"* || $out == *"feat: good"* ]]; then
		echo "self-test: wrong subject named: $out" >&2
		fail=1
	fi

	((fail)) && return 1
	echo "self-test passed"
}

case ${1:-} in
--file)
	# MERGE_HEAD is there exactly while a merge is being committed, whatever its message says.
	if git rev-parse -q --verify MERGE_HEAD >/dev/null 2>&1; then
		exit 0
	fi
	check "" "$(grep -v '^#' "$2" | grep -m1 -v '^[[:space:]]*$' || true)"
	;;
--self-test)
	self_test
	exit
	;;
*)
	check_range "${1:?usage: check-commits.sh <rev-range> | --file <path> | --self-test}" || exit 1
	;;
esac

if ((bad)); then
	echo "want <type>[(scope)][!]: <description>, with type one of ${types//|/, }" >&2
	exit 1
fi
