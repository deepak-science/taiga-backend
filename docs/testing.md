# Testing

`go test ./...` runs everything on SQLite, a database file per test.
Production runs PostgreSQL, whose migrations, locking and SQL differ, so the same tests also run against a real PostgreSQL.
`just test` does both: `nix flake check`, which has a check for each, then `go test ./...` on SQLite for the coverage report.

## The PostgreSQL lane

```bash
just test-postgres                       # every package
just test-postgres ./internal/models     # or only some
```

`scripts/with-postgres.sh` does the work: `initdb` into a temporary directory, a server listening on a unix socket there and nowhere else, the command run with `TAIGA_TEST_POSTGRES_URL` set, then the server stopped and the directory deleted.
It needs `initdb` and `pg_ctl`, which the dev shell has (`nix develop`).
Any command can go through it, e.g. `scripts/with-postgres.sh go test -race ./internal/store`.

`nix flake check` runs the lane too, as the `go-test-postgres` check, so CI needs no database service; `nix build .#checks.x86_64-linux.go-test-postgres -L` runs it alone.

### Another server

Set `TAIGA_TEST_POSTGRES_URL` to a `postgres://` URL and run `go test` as usual:

```bash
TAIGA_TEST_POSTGRES_URL='postgres://postgres:secret@localhost:5432/postgres' go test ./...
```

- The role must be allowed to create and drop databases. The database the URL names is only connected to for that; no test writes to it.
- `sslmode` is `disable` unless the URL says otherwise.
- Each test's store keeps a pool of up to 25 connections and packages run side by side, so the server's `max_connections` should be a few hundred (the script sets 300).
- PostgreSQL 13 or newer, for `DROP DATABASE ... WITH (FORCE)`.

### What a test gets

`testsupport.NewModel`, `NewStore` and `DBConfig` hand each test a migrated database of its own, on either database:

- On SQLite it's a file in the test's temporary directory.
- On PostgreSQL it's a database `taiga_test_<random>`, dropped when the test ends.
  It's copied from a template, `taiga_template_<hash of migrations/>`, which the first test process to need it migrates once under an advisory lock.
  A throwaway server takes its templates with it; on a server that stays, an old template is left behind each time the migrations change, and `DROP DATABASE` clears it.

`testsupport.EmptyPostgres` is a database with nothing applied, for tests of the migrations themselves; it skips the test when the variable isn't set.
`testsupport.OnPostgres()` says which database the run is on, for the rare test that only makes sense on one.

### What runs on PostgreSQL

- `internal/migration`: every migration in `migrations/` goes up, down and up again one at a time, then all the way down to an empty database and back up. The same runs on `migrations-sqlite/` in the default lane, along with a check that both directories hold the same files.
- `internal/store`, `internal/models`, `internal/jobs`, `internal/routes`, `internal/server` and the `cmd/` tests that use `testsupport`.

What still runs on SQLite, or on no database, whatever the variable says:

- Tests that build their own SQLite store on purpose: `store_test.go`'s checks of what can't be opened, `routes_test.go`'s unmigrated `:memory:` model behind the health and routing checks, and `server_test.go`'s boot on a made-up migration.
- Packages that never touch a database (`internal/workouts`, `internal/coros`, `internal/backup` and so on); they run again unchanged.

The throwaway server is initialised with `--no-locale`, so text sorts by byte (the `C` collation).
A deployment with another collation can order text differently; no test covers that.

## Keeping users apart

`TestEveryRouteKeepsUsersApart` (`internal/routes/isolation_test.go`) is the check that one account never reaches another's things.
Alice gets one of everything an id can name (a file, workouts from a sync and by hand, a route, a stretch, a job, a CLI session, a linked sign-in, a COROS connection, weather and COROS's figures), and Bob some workouts and a route of his own.
It walks the router with `chi.Walk`, and every route it finds must be in exactly one of three tables:

- `scoped`: routes that take an id. Bob calls them with Alice's ids, in the path or the body, and must get `404` (an unknown id in a body is `422` where the route says so), with none of her markers in the answer: her names, her file's hash or bytes, or her email. Alice makes each `GET` too, so a `404` that everyone gets doesn't pass for isolation. Bob isn't an admin, so all of `/admin` is here as `404`.
- `own`: routes that read the caller's own things and take no id. Bob's answer must hold none of her markers. Each path says whether Alice's own answer holds one (`aliceHas`), and where it does the test checks that it does, so a window that misses her workouts or a field that goes away can't leave the check proving nothing; the rest, such as `/segments` and `/jobs`, carry none on purpose.
- `exempt`: public routes, and those whose credential isn't an account's (a refresh token, a device code, a flow cookie) or that only make the caller's own things, each with the reason.

A route in none of them, or classified but no longer mounted, fails the test, so a new route is classified before it lands.
Afterwards Alice must still have everything Bob tried to change or delete.
