package core

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// pragmas run on every new connection, reader or writer.
var pragmas = []string{
	"busy_timeout(5000)",
	"journal_mode(WAL)",
	"foreign_keys(ON)",
	"synchronous(FULL)",
	"cache_size(-1024)",
	"mmap_size(0)",
	"soft_heap_limit(16777216)",
}

func openDB(path string, readOnly bool, conns int) (*sql.DB, error) {
	if strings.ContainsRune(path, '?') {
		return nil, errors.New("the data directory path must not contain '?'")
	}
	q := url.Values{"_pragma": pragmas}
	if readOnly {
		q.Set("_query_only", "1")
	} else {
		q.Set("_txlock", "immediate")
	}
	db, err := sql.Open("sqlite", path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	// busy_timeout does not cover switching a new database to WAL, so programs
	// started together on an empty directory must try again.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err := db.Ping()
		if err == nil {
			break
		}
		if !isBusy(err) || time.Now().After(deadline) {
			db.Close()
			return nil, fmt.Errorf("open database: %w", err)
		}
	}
	return db, nil
}

// migrate applies the embedded SQL files that the database has not seen, in
// name order, in one transaction. PRAGMA user_version counts them.
func migrate(ctx context.Context, db *sql.DB) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&done); err != nil {
		return err
	}
	if done >= len(files) {
		return nil
	}
	for _, name := range files[done:] {
		script, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(script)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(files))); err != nil {
		return err
	}
	return tx.Commit()
}

// Tx runs fn in an immediate write transaction on the single writer connection.
// It commits when fn returns nil. Inside fn use only tx: calling app.DB there
// would wait for itself forever.
func (a *App) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func isBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == 5 // SQLITE_BUSY and its kinds
}

// IsUnique reports a UNIQUE or PRIMARY KEY violation.
func IsUnique(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code() == 2067 || e.Code() == 1555)
}

// IsForeignKey reports a foreign-key violation, including ON DELETE RESTRICT
// (for example deleting a task that has logged hours).
func IsForeignKey(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && strings.Contains(e.Error(), "FOREIGN KEY constraint failed")
}

// FTSQuery turns whatever a person typed into a safe FTS5 MATCH string: every
// word as a quoted prefix, all required. It returns "" when there is nothing to
// search for; do not run MATCH with "".
func FTSQuery(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool { return !isWordRune(r) })
	if len(words) > 10 {
		words = words[:10]
	}
	for i, w := range words {
		words[i] = `"` + w + `"*`
	}
	return strings.Join(words, " ")
}
