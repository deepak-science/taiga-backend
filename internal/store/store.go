package store

// this package should wrap the gen results in internal/db.

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	"gitea.deepak.science/deepak/taiga/internal/config"
	"gitea.deepak.science/deepak/taiga/internal/db"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
	"gitea.deepak.science/deepak/taiga/internal/migration"
)

// interface representing a backing store
type Store interface {
	Healthy(ctx context.Context) error // ping the store's connection
	Close() error                      // cleanup resources
	GetQuerier() (db.Querier, error)
	// InTx runs fn in one transaction, committing if it returns nil and rolling back otherwise.
	InTx(ctx context.Context, fn func(db.Querier) error) error
	// InSnapshot runs fn in one read-only transaction whose every query sees the same snapshot.
	InSnapshot(ctx context.Context, fn func(db.Querier) error) error
	// PoolStats is the connection pool as it stands, for metrics.
	PoolStats() metrics.PoolStats
	// SchemaVersion is the migration the database is at, and whether one failed partway.
	SchemaVersion(ctx context.Context) (version int64, dirty bool, err error)
}

func GetStore(cfg *config.Config) (Store, error) {
	var store Store
	var err error
	// Not the whole config: it carries the DB password.
	log.Printf("Getting %s store", cfg.Db.Driver)
	switch cfg.Db.Driver {
	case "postgres":
		store, err = GetPostgresStore(cfg)
		if err != nil {
			return nil, fmt.Errorf("opening postgres store: %w", err)
		}

	case "sqlite":
		store, err = GetSqliteStore(cfg)
		if err != nil {
			return nil, fmt.Errorf("opening sqlite store: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported database driver: %s", cfg.Db.Driver)
	}
	log.Printf("Obtained store, initializing...")
	// init if all good
	err = initDB(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize DB: %w", err)
	}
	return store, nil

}

// initDB initializes the database connection
func initDB(cfg *config.Config) error {
	dsn := cfg.Db.DSN()
	if dsn == "" {
		return fmt.Errorf("invalid database configuration")
	}
	// Use database/sql for SQLite (pgx doesn't support SQLite)
	db, err := sql.Open(cfg.Db.Driver, dsn)
	if err != nil {
		return fmt.Errorf("could not open database: %w", err)
	}

	// Initialize migrations
	migrator, err := migration.New(db, cfg.Db.Driver, cfg.Db.MigrationPath)
	if err != nil {
		if closeErr := db.Close(); closeErr != nil {
			log.Printf("error closing db after migrator init failure: %v", closeErr)
		}
		return fmt.Errorf("failed to initialize migrator: %w", err)
	}
	// Closes db too. The store has its own connections, so leaving these open would hold one on the server for as long as the process runs.
	defer func() {
		if closeErr := migrator.Close(); closeErr != nil {
			log.Printf("error closing migrator: %v", closeErr)
		}
	}()

	// Run down migrations if auto_down is enabled and in development
	if cfg.Db.DropOnStart && cfg.App.IsDevelopment() {
		log.Println("Running down migrations...")
		if err := migrator.Down(); err != nil {
			log.Printf("Warning: failed to run down migrations: %v", err)
		}
	}

	// Run migrations if auto_up is enabled
	if cfg.Db.AutoMigrateUp {
		log.Println("Running database migrations...")
		if err := migrator.Up(); err != nil {
			return fmt.Errorf("failed to run migrations: %w", err)
		}

		// Log current migration version
		if version, dirty, err := migrator.Version(); err == nil {
			log.Printf("Database migration version: %d (dirty: %v)", version, dirty)
		}
	}
	return nil
}
