package testsupport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/migration"
)

// PostgresEnv names the variable that moves the tests from SQLite onto PostgreSQL (docs/testing.md).
// It holds a postgres:// URL to a server the tests may create and drop databases on; `just test-postgres` starts a throwaway one and sets it.
const PostgresEnv = "TAIGA_TEST_POSTGRES_URL"

// OnPostgres reports whether the tests run against PostgreSQL.
func OnPostgres() bool { return os.Getenv(PostgresEnv) != "" }

// DBConfig is a fresh database with every migration applied, gone when the test ends: a SQLite file, or with PostgresEnv set a database of its own on that server.
// A file rather than :memory: because each pooled connection would otherwise get its own empty database.
func DBConfig(t *testing.T) config.DBConfig {
	t.Helper()
	if !OnPostgres() {
		return config.DBConfig{
			Driver:        "sqlite",
			FilePath:      filepath.Join(t.TempDir(), "test.db"),
			MigrationPath: filepath.Join(RepoRoot(), "migrations-sqlite"),
			AutoMigrateUp: true,
		}
	}
	base := postgresServer(t)
	template, err := postgresTemplate(base)
	if err != nil {
		t.Fatalf("preparing the migrated template database: %v", err)
	}
	return createPostgresDatabase(t, base, template)
}

// EmptyPostgres is a database with no migrations applied, gone when the test ends.
// It skips the test unless PostgresEnv is set.
func EmptyPostgres(t *testing.T) config.DBConfig {
	t.Helper()
	if !OnPostgres() {
		t.Skipf("needs PostgreSQL: set %s to a server's postgres:// URL, or run `just test-postgres`", PostgresEnv)
	}
	return createPostgresDatabase(t, postgresServer(t), "template0")
}

// postgresServer is PostgresEnv as a config, naming the database the URL does; that one is only connected to, to create and drop the others.
func postgresServer(t *testing.T) config.DBConfig {
	t.Helper()
	raw := os.Getenv(PostgresEnv)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		// Not the value itself: it can carry a password.
		t.Fatalf("%s must be a postgres:// URL", PostgresEnv)
	}
	c, err := pgconn.ParseConfig(raw)
	if err != nil {
		t.Fatalf("%s doesn't parse: %v", PostgresEnv, err)
	}
	sslMode := u.Query().Get("sslmode")
	if sslMode == "" {
		sslMode = "disable"
	}
	return config.DBConfig{
		Driver:        "postgres",
		Host:          c.Host,
		Port:          strconv.Itoa(int(c.Port)),
		User:          c.User,
		Password:      c.Password,
		Name:          c.Database,
		SSLMode:       sslMode,
		MigrationPath: filepath.Join(RepoRoot(), "migrations"),
		AutoMigrateUp: true,
	}
}

const postgresTimeout = time.Minute

// onPostgresServer runs fn on one connection to the server's own database.
func onPostgresServer(server config.DBConfig, fn func(ctx context.Context, conn *pgx.Conn) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), postgresTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, server.DSN())
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", PostgresEnv, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	return fn(ctx, conn)
}

func createPostgresDatabase(t *testing.T, server config.DBConfig, template string) config.DBConfig {
	t.Helper()
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("naming a test database: %v", err)
	}
	name := "taiga_test_" + hex.EncodeToString(suffix)
	err := onPostgresServer(server, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE "+pgx.Identifier{template}.Sanitize())
		return err
	})
	if err != nil {
		t.Fatalf("creating a test database: %v", err)
	}
	// Registered before the caller's own cleanups, so it runs after them; FORCE is for a test that leaves a connection open all the same.
	t.Cleanup(func() {
		err := onPostgresServer(server, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
			return err
		})
		if err != nil {
			t.Errorf("dropping test database %s: %v", name, err)
		}
	})
	db := server
	db.Name = name
	return db
}

var template struct {
	once sync.Once
	name string
	err  error
}

// postgresTemplateLock is the advisory lock test processes take to build the template one at a time; any number nothing else on the server uses.
const postgresTemplateLock = 0x7461696761 // "taiga"

// postgresTemplate names a migrated database to copy, which costs a test far less than running every migration.
// It is named for the migrations' content and made by whichever test process gets there first; the others wait on the lock and find it there.
func postgresTemplate(server config.DBConfig) (string, error) {
	template.once.Do(func() {
		template.name, template.err = buildPostgresTemplate(server)
	})
	return template.name, template.err
}

func buildPostgresTemplate(server config.DBConfig) (string, error) {
	sum, err := migrationsHash(server.MigrationPath)
	if err != nil {
		return "", err
	}
	name := "taiga_template_" + sum[:16]
	building := pgx.Identifier{name + "_building"}.Sanitize()

	err = onPostgresServer(server, func(ctx context.Context, conn *pgx.Conn) error {
		// Held until the connection closes.
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", int64(postgresTemplateLock)); err != nil {
			return err
		}
		var exists bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil || exists {
			return err
		}
		// Migrated under another name and renamed when done, so a run that died partway never leaves a half-made template behind.
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)"); err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+building+" TEMPLATE template0"); err != nil {
			return err
		}
		db := server
		db.Name = name + "_building"
		if err := MigrateUp(db); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, "ALTER DATABASE "+building+" RENAME TO "+pgx.Identifier{name}.Sanitize())
		return err
	})
	return name, err
}

// MigrateUp applies every migration at db.MigrationPath to the database.
func MigrateUp(db config.DBConfig) (err error) {
	conn, err := sql.Open(db.Driver, db.DSN())
	if err != nil {
		return err
	}
	migrator, err := migration.New(conn, db.Driver, db.MigrationPath)
	if err != nil {
		return errors.Join(err, conn.Close())
	}
	// Closes conn too.
	defer func() { err = errors.Join(err, migrator.Close()) }()
	return migrator.Up()
}

// migrationsHash is a digest of the names and content of every file in dir.
func migrationsHash(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	h := sha256.New()
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", entry.Name(), len(content))
		_, _ = h.Write(content)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
