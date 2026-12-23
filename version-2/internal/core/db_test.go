package core_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestPragmasOnEveryConnection(t *testing.T) {
	env := coretest.New(t)
	ctx := context.Background()
	want := map[string]string{"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000",
		"synchronous": "2", "cache_size": "-1024", "mmap_size": "0"}
	check := func(name string, q func(string, *string) error) {
		for pragma, value := range want {
			var got string
			// mmap_size returns no row when memory mapping is compiled out or zero.
			if err := q("PRAGMA "+pragma, &got); err != nil && pragma != "mmap_size" {
				t.Fatalf("%s %s: %v", name, pragma, err)
			} else if err == nil && got != value {
				t.Errorf("%s %s = %s, want %s", name, pragma, got, value)
			}
		}
	}
	check("writer", func(q string, s *string) error { return env.DB.QueryRow(q).Scan(s) })
	for range 4 { // hold each reader so the next is a new connection
		c, err := env.RDB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		check("reader", func(q string, s *string) error { return c.QueryRowContext(ctx, q).Scan(s) })
		if _, err := c.ExecContext(ctx, `DELETE FROM users`); err == nil {
			t.Fatal("a reader connection could write")
		}
	}
}

func TestSchemaAndSearch(t *testing.T) {
	env := coretest.New(t)
	for _, table := range []string{"users", "login_codes", "sessions", "projects", "tasks", "task_assignees", "comments",
		"task_links", "docs", "doc_revisions", "doc_tasks", "docs_fts", "tasks_fts", "time_entries", "timesheets",
		"leave_requests", "notices", "app_links", "oauth_grants", "oauth_codes", "oauth_tokens", "job_runs", "inbox"} {
		if count(t, env, `SELECT count(*) FROM sqlite_master WHERE name = ?`, table) != 1 {
			t.Errorf("table %s is missing", table)
		}
	}
	if n := count(t, env, `SELECT count(*) FROM app_links`); n != 5 {
		t.Errorf("seeded links: %d", n)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.DB.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	now, me := core.Stamp(time.Now()), env.Member.ID
	for _, table := range []string{"tasks", "docs"} {
		found := func(q string) int {
			return count(t, env, `SELECT count(*) FROM `+table+`_fts WHERE `+table+`_fts MATCH ?`, core.FTSQuery(q))
		}
		exec(`INSERT INTO `+table+` (id, title, body, created_by, updated_by, created_at, updated_at) VALUES (1, 'Order the banners', 'for the café stall', ?, ?, ?, ?)`, me, me, now, now)
		exec(`INSERT INTO `+table+` (id, title, parent_id, created_by, updated_by, created_at, updated_at) VALUES (2, 'Banner artwork', 1, ?, ?, ?, ?)`, me, me, now, now)
		if found("bann") != 2 || found("cafe stall") != 1 {
			t.Fatalf("%s search: %d %d", table, found("bann"), found("cafe stall"))
		}
		exec(`UPDATE ` + table + ` SET title = 'Order the flags' WHERE id = 1`)
		if found("banners") != 0 || found("flags") != 1 {
			t.Fatalf("%s index did not follow the update", table)
		}
		if table == "tasks" {
			exec(`DELETE FROM tasks WHERE id = 1`) // cascades to the subtask
			if found("banner") != 0 || found("flags") != 0 {
				t.Fatal("deleted tasks are still searchable")
			}
		}
		exec(`INSERT INTO ` + table + `_fts(` + table + `_fts, rank) VALUES ('integrity-check', 1)`)
	}

	exec(`INSERT INTO tasks (id, title, created_by, updated_by, created_at, updated_at) VALUES (9, 'x', ?, ?, ?, ?)`, me, me, now, now)
	exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?, 9, '2026-01-05', 30, ?)`, me, now)
	if _, err := env.DB.Exec(`DELETE FROM tasks WHERE id = 9`); !core.IsForeignKey(err) {
		t.Errorf("deleting a task with hours: %v", err)
	}
	for _, bad := range []string{
		`UPDATE tasks SET status = 'blocked'`, `UPDATE tasks SET priority = 5`, `UPDATE tasks SET due_date = 'tomorrow'`,
		`UPDATE time_entries SET minutes = 1441`, `UPDATE tasks SET created_by = 999`,
	} {
		if _, err := env.DB.Exec(bad); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	_, err := env.DB.Exec(`INSERT INTO users (email, name, created_at) VALUES ('MIRA@example.com', 'M', ?)`, now)
	if !core.IsUnique(err) {
		t.Errorf("duplicate address: %v", err)
	}
}

func TestBackup(t *testing.T) {
	env := coretest.New(t)
	start := time.Now()
	var last string
	for i := range 31 {
		env.SetNow(start.Add(time.Duration(i) * time.Hour))
		path, err := env.Backup(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		last = path
	}
	files, err := os.ReadDir(filepath.Dir(last))
	if err != nil || len(files) != 28 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	info, err := os.Stat(last)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode(), err)
	}
	// The copy opens and holds the data.
	dir := t.TempDir()
	data, err := os.ReadFile(last)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "updesk.db"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	copyApp, err := core.New(core.Config{BaseURL: coretest.BaseURL, DataDir: dir, Port: "0"})
	if err != nil {
		t.Fatal(err)
	}
	defer copyApp.Close()
	var n int
	if err := copyApp.RDB.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

func TestCommands(t *testing.T) {
	env := coretest.New(t)
	var got []string
	env.RegisterCommand("import", func(_ context.Context, args []string) error { got = args; return nil })
	if err := env.Run(context.Background(), []string{"import", "a.csv"}); err != nil || len(got) != 1 || got[0] != "a.csv" {
		t.Fatal(got, err)
	}
	if err := env.Run(context.Background(), []string{"seed-demo"}); err == nil {
		t.Fatal("unknown command accepted")
	}
}
