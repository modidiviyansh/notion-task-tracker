package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const keepBackups = 28

// Backup writes a consistent copy of the database into <data>/backups with
// VACUUM INTO, keeps the newest 28, and returns the new file's path. It uses
// its own connection, so writes carry on. One backup runs at a time, across
// every program using the data directory; a second one waits its turn.
func (a *App) Backup(ctx context.Context) (string, error) {
	dir := filepath.Join(a.Config.DataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	unlock, err := lockFile(ctx, filepath.Join(a.Config.DataDir, "backup.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	// Half-written copies never carry the .db name. Holding the lock, any there
	// are belong to nobody: a killed process left them.
	sweep := func() {
		junk, _ := filepath.Glob(filepath.Join(dir, "updesk-*.tmp*")) // the pattern is valid
		for _, f := range junk {
			os.Remove(f)
		}
	}
	sweep()
	defer sweep()
	// The name sorts by time.
	path := filepath.Join(dir, "updesk-"+a.Now().UTC().Format("20060102-150405.000")+".db")
	db, err := openDB(a.dbPath(), false, 1)
	if err != nil {
		return "", err
	}
	defer db.Close()
	tmp := path + ".tmp"
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		return "", err
	}
	// On disk before it takes the .db name, so a power cut cannot leave half.
	if err := syncPrivate(tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	old, err := filepath.Glob(filepath.Join(dir, "updesk-*.db"))
	if err != nil {
		return path, err
	}
	slices.Sort(old)
	for _, f := range old[:max(0, len(old)-keepBackups)] {
		if err := os.Remove(f); err != nil {
			return path, err
		}
	}
	return path, nil
}

// lockFile takes an exclusive lock that the system drops if the process dies.
func lockFile(ctx context.Context, path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func syncPrivate(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	return f.Sync()
}
