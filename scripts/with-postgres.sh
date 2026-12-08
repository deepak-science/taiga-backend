#!/usr/bin/env bash
# Runs a command with TAIGA_TEST_POSTGRES_URL pointing at a throwaway PostgreSQL (docs/testing.md).
# The server lives in a temporary directory, listens on a unix socket there and nowhere else, and is stopped and deleted when the command ends.
set -euo pipefail

if [[ $# -eq 0 ]]; then
	echo "usage: $0 command [args...]" >&2
	exit 2
fi
for tool in initdb pg_ctl; do
	if ! command -v "$tool" >/dev/null; then
		echo "$0: $tool not found; run inside \`nix develop\`" >&2
		exit 1
	fi
done

dir=$(mktemp -d "${TMPDIR:-/tmp}/taiga-pg.XXXXXX")
# A unix socket's path can't be much over 100 bytes, and the socket's name is added to this one.
if ((${#dir} > 80)); then
	rmdir "$dir"
	dir=$(mktemp -d /tmp/taiga-pg.XXXXXX)
fi

cleanup() {
	pg_ctl -D "$dir/data" -m immediate -w stop >/dev/null 2>&1 || true
	rm -rf "$dir"
}
trap cleanup EXIT

initdb -D "$dir/data" -U taiga -A trust -E UTF8 --no-locale --no-sync >/dev/null
# Nothing here outlives the run, so durability is traded for speed.
# Each test's store opens a pool of its own and packages run side by side, hence the connections.
options="-c listen_addresses='' -c unix_socket_directories='$dir' -c max_connections=300 -c fsync=off -c synchronous_commit=off -c full_page_writes=off"
if ! pg_ctl -D "$dir/data" -l "$dir/log" -w -o "$options" start >/dev/null; then
	cat "$dir/log" >&2
	exit 1
fi

export TAIGA_TEST_POSTGRES_URL="postgres://taiga@/postgres?host=$dir"
"$@"
