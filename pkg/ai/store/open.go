package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"gorm.io/gorm"
	_ "modernc.org/sqlite"
)

// SepiLensFormatID is the SQLite PRAGMA application_id ("SEP2") used by
// SepiLens v2 encrypted business databases.
const SepiLensFormatID = 0x53455032

// OpenPostgres creates a PostgreSQL-backed encrypted SQLStore using ai_* tables.
func OpenPostgres(sqlDB *sql.DB, cipher *secure.Cipher) (*SQLStore, error) {
	if sqlDB == nil {
		return nil, fmt.Errorf("postgres sql.DB is required")
	}
	return NewSQLStore(sqlDB, DialectPostgres, "ai_", cipher, false), nil
}

// OpenFromGORM extracts the underlying *sql.DB from a GORM PostgreSQL handle
// and creates a PostgreSQL-backed encrypted SQLStore using ai_* tables.
func OpenFromGORM(db *gorm.DB, cipher *secure.Cipher) (*SQLStore, error) {
	if db == nil {
		return nil, fmt.Errorf("gorm.DB is required")
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	return OpenPostgres(sqlDB, cipher)
}

// OpenSQLite opens (or initializes) a pure-Go SQLite database compatible with
// SepiLens v2 (PRAGMA application_id=0x53455032, WAL mode, single-writer pool)
// and wraps it in an encrypted SQLStore.
func OpenSQLite(dbPath string, cipher *secure.Cipher) (*SQLStore, error) {
	db, err := OpenSQLiteDB(dbPath)
	if err != nil {
		return nil, err
	}
	return NewSQLStore(db, DialectSQLite, "", cipher, true), nil
}

// OpenSQLiteDB opens a SepiLens-v2-compatible SQLite *sql.DB directly, verifying
// PRAGMA application_id before enabling WAL so legacy non-SEP2 databases are
// never silently altered.
func OpenSQLiteDB(dbPath string) (*sql.DB, error) {
	if st, err := os.Stat(dbPath); err == nil && st.Size() > 0 && dbPath != ":memory:" {
		abs, e := filepath.Abs(dbPath)
		if e != nil {
			return nil, e
		}
		path := filepath.ToSlash(abs)
		if len(path) > 1 && path[1] == ':' {
			path = "/" + path
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
		probe, e := sql.Open("sqlite", u.String())
		if e != nil {
			return nil, e
		}
		var id int
		e = probe.QueryRow(`PRAGMA application_id`).Scan(&id)
		_ = probe.Close()
		if e != nil || id != SepiLensFormatID {
			return nil, fmt.Errorf("unsupported legacy business database: specify a new data directory; old files were not modified")
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if dbPath != ":memory:" {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("create sqlite dir: %w", err)
			}
		}
	}

	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", dbPath)
	if dbPath == ":memory:" {
		dsn = "file::memory:?cache=shared&_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	var applicationID, tables int
	if err := db.QueryRow(`PRAGMA application_id`).Scan(&applicationID); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables); err != nil {
		_ = db.Close()
		return nil, err
	}
	if (tables > 0 && applicationID != SepiLensFormatID) || (applicationID != 0 && applicationID != SepiLensFormatID) {
		_ = db.Close()
		return nil, fmt.Errorf("unsupported legacy business database: specify a new data directory; old files were not modified")
	}
	if applicationID == 0 {
		if _, err := db.Exec(fmt.Sprintf(`PRAGMA application_id=%d`, SepiLensFormatID)); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}
