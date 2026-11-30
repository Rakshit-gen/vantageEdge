package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/jmoiron/sqlx"

	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/database"
	"github.com/vantageedge/backend/pkg/logger"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("Usage: migrator <up|down>")
		os.Exit(1)
	}

	command := os.Args[1]

	// Load config
	cfg, err := config.Load()
	if err != nil {
		fmt.Printf("Failed to load config: %v\n", err)
		os.Exit(1)
	}

	// Initialize logger
	log := logger.New("info", "json")

	// Connect to database
	db, err := database.New(&cfg.Database, log)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to database")
	}
	defer db.Close()

	if err := migrate(db, log, command, os.Args[2:]); err != nil {
		log.Fatal().Err(err).Msg("Migration failed")
	}
	log.Info().Msg("Migration completed successfully")
}

func migrate(db *database.DB, log *logger.Logger, command string, args []string) error {
	if command != "up" && command != "down" {
		return fmt.Errorf("unknown migration command %q", command)
	}
	steps := 1
	if command == "down" && len(args) > 0 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 {
			return fmt.Errorf("usage: migrator down [positive step count]")
		}
		steps = n
	}

	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize schema and ledger changes across concurrent migrator jobs.
	if _, err := tx.Exec("SELECT pg_advisory_xact_lock(861027340848125724)"); err != nil {
		return err
	}
	if err := createMigrationsTable(tx); err != nil {
		return err
	}
	if command == "up" {
		err = runMigrationsUp(tx, log)
	} else {
		err = runMigrationsDown(tx, log, steps)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func createMigrationsTable(db *sqlx.Tx) error {
	query := `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version VARCHAR(255) PRIMARY KEY,
			applied_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
		)
	`
	_, err := db.Exec(query)
	return err
}

func getAppliedMigrations(db *sqlx.Tx) (map[string]bool, error) {
	rows, err := db.Query("SELECT version FROM schema_migrations")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	applied := make(map[string]bool)
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		applied[version] = true
	}
	return applied, rows.Err()
}

func getMigrationFiles(dir string) ([]string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var migrations []string
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".up.sql") {
			migrations = append(migrations, file.Name())
		}
	}

	sort.Strings(migrations)
	return migrations, nil
}

func runMigrationsUp(db *sqlx.Tx, log *logger.Logger) error {
	migrationsDir := "./migrations"
	if dir := os.Getenv("MIGRATIONS_DIR"); dir != "" {
		migrationsDir = dir
	}

	// Get list of migration files
	migrationFiles, err := getMigrationFiles(migrationsDir)
	if err != nil {
		return fmt.Errorf("failed to read migrations directory: %w", err)
	}

	if len(migrationFiles) == 0 {
		return fmt.Errorf("no up migrations in %s", migrationsDir)
	}

	// Get applied migrations
	applied, err := getAppliedMigrations(db)
	if err != nil {
		return fmt.Errorf("failed to get applied migrations: %w", err)
	}

	// Run pending migrations
	for _, file := range migrationFiles {
		version := strings.TrimSuffix(file, ".up.sql")

		if applied[version] {
			log.Info().Str("version", version).Msg("Migration already applied, skipping")
			continue
		}

		log.Info().Str("version", version).Msg("Running migration")

		// Read migration file
		path := filepath.Join(migrationsDir, file)
		sql, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read migration file %s: %w", file, err)
		}

		// Execute migration
		if _, err := db.Exec(string(sql)); err != nil {
			return fmt.Errorf("failed to execute migration %s: %w", version, err)
		}

		// Record migration
		if _, err := db.Exec("INSERT INTO schema_migrations (version) VALUES ($1)", version); err != nil {
			return fmt.Errorf("failed to record migration %s: %w", version, err)
		}

		log.Info().Str("version", version).Msg("Migration staged")
	}

	return nil
}

// runMigrationsDown rolls back up to `steps` applied migrations, most
// recent first, executing each corresponding .down.sql file. This was
// previously a no-op ("handle manually") despite every migration already
// shipping a .down.sql file, so `make migrate-down` silently did nothing —
// a real hazard if someone ran it expecting an actual rollback (e.g.
// during a bad deploy) and got no error, just no effect.
func runMigrationsDown(db *sqlx.Tx, log *logger.Logger, steps int) error {
	migrationsDir := "./migrations"
	if dir := os.Getenv("MIGRATIONS_DIR"); dir != "" {
		migrationsDir = dir
	}

	rows, err := db.Query("SELECT version FROM schema_migrations ORDER BY version DESC LIMIT $1", steps)
	if err != nil {
		return fmt.Errorf("failed to query applied migrations: %w", err)
	}
	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return err
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(versions) == 0 {
		log.Warn().Msg("No applied migrations to roll back")
		return nil
	}

	for _, version := range versions {
		downFile := filepath.Join(migrationsDir, version+".down.sql")
		sql, err := os.ReadFile(downFile)
		if err != nil {
			return fmt.Errorf("failed to read down migration for %s: %w", version, err)
		}

		log.Info().Str("version", version).Msg("Rolling back migration")

		if _, err := db.Exec(string(sql)); err != nil {
			return fmt.Errorf("failed to execute down migration %s: %w", version, err)
		}

		if _, err := db.Exec("DELETE FROM schema_migrations WHERE version = $1", version); err != nil {
			return fmt.Errorf("failed to unrecord migration %s: %w", version, err)
		}

		log.Info().Str("version", version).Msg("Rollback staged")
	}

	return nil
}
