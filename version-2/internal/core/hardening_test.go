package core_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestFloodedKindDoesNotLockOutAnother(t *testing.T) {
	env := coretest.New(t)
	start := time.Now()
	env.SetNow(start)
	for i := range 10000 {
		env.Allow("flood:"+strconv.Itoa(i), 1, time.Minute)
	}
	if env.Allow("flood:one-more", 1, time.Minute) {
		t.Error("a full kind took another key")
	}
	if !env.Allow("other:1", 1, time.Minute) {
		t.Error("one full kind locked out another")
	}
	if visit(env).askCode(t, "mira@example.com", "") == "" {
		t.Error("one full kind stopped sign-in")
	}
	// Another kind's long window must not keep these keys alive.
	env.Allow("daily:1", 1, 24*time.Hour)
	env.SetNow(start.Add(2 * time.Minute))
	if !env.Allow("flood:later", 1, time.Minute) {
		t.Error("expired keys were kept because another kind has a longer window")
	}
}

func TestCodeChecksAreLimitedPerIP(t *testing.T) {
	env := coretest.New(t)
	stranger := visit(env)
	stranger.askCode(t, "nobody@example.com", "")
	for range 60 {
		if got := stranger.enter("000000").Code; got != http.StatusUnauthorized {
			t.Fatalf("within the limit: %d", got)
		}
	}
	mira := visit(env) // same address on the network
	code := mira.askCode(t, "mira@example.com", "")
	if got := mira.enter(code).Code; got != http.StatusTooManyRequests {
		t.Fatalf("61st check from one IP: %d", got)
	}
	// Refused before any write: the attempt was not counted, the code not spent.
	if n := count(t, env, `SELECT count(*) FROM login_codes WHERE email = 'mira@example.com' AND attempts = 0`); n != 1 {
		t.Error("a refused check still wrote to the database")
	}
	mira.ip = "203.0.113.99"
	if got := mira.enter(code).Code; got != http.StatusSeeOther {
		t.Fatalf("from another address: %d", got)
	}
}

func TestClientIPForLimits(t *testing.T) {
	env := coretest.New(t)
	for _, c := range []struct{ remote, forwarded, want string }{
		{"[::ffff:10.0.1.5]:44", "203.0.113.4", "203.0.113.4"},       // IPv4-mapped proxy
		{"10.0.1.5:44", "::ffff:203.0.113.4", "203.0.113.4"},         // IPv4-mapped caller
		{"[::ffff:203.0.113.50]:44", "1.2.3.4", "203.0.113.50"},      // no proxy
		{"10.0.1.5:44", "2001:db8:1:2:aaaa::1", "2001:db8:1:2::/64"}, // one household, one key
		{"10.0.1.5:44", "2001:db8:1:2:ffff::9", "2001:db8:1:2::/64"},
		{"[2001:db8:5:6::7]:44", "1.2.3.4", "2001:db8:5:6::/64"},
	} {
		r := env.Request(nil, "GET", "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.forwarded)
		if got := env.ClientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

func TestOversizedFormWithOddlyCasedType(t *testing.T) {
	env := coretest.New(t)
	ran := false
	env.Page("POST /save", func(w http.ResponseWriter, r *http.Request, u *core.User) { ran = true })
	r := env.Request(env.Member, "POST", "/save", strings.NewReader(url.Values{"text": {strings.Repeat("a", 2<<20)}}.Encode()))
	r.Header.Set("Content-Type", "Application/X-WWW-Form-Urlencoded")
	if got := env.Serve(r).Code; got != http.StatusRequestEntityTooLarge || ran {
		t.Fatalf("2 MB form: %d, handler ran: %v", got, ran)
	}
}

// Two programs on one data directory (the server and "updesk backup").
func TestBackupsDoNotOverlap(t *testing.T) {
	env := coretest.New(t)
	second, err := core.New(env.Config)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	now := time.Now()
	env.SetNow(now) // the same file name for both, the worst case
	second.Now = env.Now
	var wg sync.WaitGroup
	for i := range 8 {
		app := env.App
		if i%2 == 1 {
			app = second
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := app.Backup(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}

func TestBackupClearsHalfWrittenFiles(t *testing.T) {
	env := coretest.New(t)
	dir := filepath.Join(env.Config.DataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// What a killed process leaves behind.
	for _, name := range []string{"updesk-20200101-000000.000.db.tmp", "updesk-20200101-000000.000.db.tmp-journal"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path, err := env.Backup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(path) {
		t.Fatalf("left in backups: %v %v", files, err)
	}
}

// A new container starts while the old one is in a long write.
func TestStartupWaitsForABusyDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 6 seconds")
	}
	env := coretest.New(t)
	tx, err := env.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan error, 1)
	go func() {
		time.Sleep(6 * time.Second)
		release <- tx.Commit()
	}()
	second, err := core.New(env.Config)
	if e := <-release; e != nil {
		t.Fatal(e)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var timeout int
	if err := second.DB.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("busy_timeout after startup: %d %v", timeout, err)
	}
}

func TestBaseURLIsRequiredOutsideDevMode(t *testing.T) {
	if c, err := core.LoadConfig(func(string) string { return "" }); err == nil {
		t.Errorf("started with a guessed address %q", c.BaseURL)
	}
}

// Claimed: '#' or '%' in the data directory drops the pragmas.
func TestOddDataDirectoryName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a#b%20c")
	app, err := core.New(core.Config{BaseURL: coretest.BaseURL, DataDir: dir, Port: "0"})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var mode, fk string
	if err := app.RDB.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	if err := app.DB.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != "1" {
		t.Fatal(fk, err)
	}
	if _, err := app.RDB.Exec("DELETE FROM users"); err == nil {
		t.Fatal("reader could write")
	}
	if _, err := os.Stat(filepath.Join(dir, "updesk.db")); err != nil {
		t.Fatal(err)
	}
}

// Switching a new database to WAL ignores busy_timeout, so opening retries.
func TestFirstStartsAtOnce(t *testing.T) {
	for range 20 {
		cfg := core.Config{BaseURL: coretest.BaseURL, DataDir: t.TempDir(), Port: "0"}
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				app, err := core.New(cfg)
				if err != nil {
					t.Error(err)
					return
				}
				app.Close()
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}
}
