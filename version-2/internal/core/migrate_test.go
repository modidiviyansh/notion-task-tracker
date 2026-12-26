package core_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

// A database made by the first release, with data in it, opens with this code
// and keeps every row.
func TestUpgradeKeepsData(t *testing.T) {
	dir := t.TempDir()
	first, err := os.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "updesk.db")+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	const at = "'2026-01-05T04:30:00Z'"
	for _, q := range []string{
		string(first),
		`PRAGMA user_version = 1`,
		`INSERT INTO users (id, email, name, role, active, created_at) VALUES
			(1, 'admin@example.com', 'Asha Admin', 'admin', 1, ` + at + `), (2, 'mira@example.com', 'Mira Member', 'member', 0, ` + at + `)`,
		`INSERT INTO projects (id, name, slug, created_at) VALUES (1, 'Web Site', 'web-site', ` + at + `)`,
		`INSERT INTO tasks (id, project_id, title, body, status, priority, due_date, created_by, updated_by, created_at, updated_at)
			VALUES (7, 1, 'Order the banners', 'for the stall', 'doing', 2, '2026-01-09', 2, 2, ` + at + `, ` + at + `)`,
		`INSERT INTO task_assignees (task_id, user_id) VALUES (7, 2)`,
		`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (2, 7, '2026-01-05', 90, ` + at + `)`,
		`INSERT INTO timesheets (user_id, week_start, status, submitted_at) VALUES (2, '2026-01-05', 'submitted', ` + at + `)`,
		`INSERT INTO leave_requests (user_id, kind, start_date, end_date, reason, created_at)
			VALUES (2, 'sick', '2026-02-02', '2026-02-03', 'flu', ` + at + `)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := core.Config{BaseURL: coretest.BaseURL, DataDir: dir, Port: "0"}
	for range 2 { // the second start finds nothing left to do
		app, err := core.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for query, want := range map[string]string{
			`PRAGMA user_version`:                           "7",
			`PRAGMA integrity_check`:                        "ok",
			`SELECT count(*) FROM pragma_foreign_key_check`: "0",
			`SELECT group_concat(name || ' ' || role || ' ' || active || ' ' || is_manager, ', ' ORDER BY id) FROM users`:                     "Asha Admin admin 1 0, Mira Member member 0 0",
			`SELECT title || ' ' || body || ' ' || status || ' ' || priority || ' ' || due_date || ' ' || project_id FROM tasks WHERE id = 7`: "Order the banners for the stall doing 2 2026-01-09 1",
			`SELECT user_id FROM task_assignees WHERE task_id = 7`:                                                                            "2",
			`SELECT sum(minutes) FROM time_entries`:                                                                                           "90",
			`SELECT status FROM timesheets`:                                                                                                   "submitted",
			`SELECT kind || ' ' || reason || ' ' || status FROM leave_requests`:                                                               "sick flu pending",
			`SELECT count(*) FROM tasks_fts WHERE tasks_fts MATCH 'banners'`:                                                                  "1",
			`SELECT count(*) FROM day_plan`:                                                                                                   "0",
		} {
			var got string
			if err := app.RDB.QueryRow(query).Scan(&got); err != nil || got != want {
				t.Errorf("%s = %q %v, want %q", query, got, err, want)
			}
		}
		if _, err := app.DB.Exec(`UPDATE users SET is_manager = 2`); err == nil {
			t.Error("is_manager accepted 2")
		}
		app.Close()
	}
}

// A populated version-2 database opens with this code, keeps every row, and
// gains the inbox table.
func TestUpgradeFromV2KeepsData(t *testing.T) {
	dir := t.TempDir()
	first, err := os.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile("migrations/0002_team_and_day.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", filepath.Join(dir, "updesk.db")+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	const at = "'2026-12-20T04:30:00Z'"
	for _, q := range []string{
		string(first),
		string(second),
		`PRAGMA user_version = 2`,
		`INSERT INTO users (id, email, name, role, active, is_manager, created_at) VALUES
			(1, 'admin@example.com', 'Asha Admin', 'admin', 1, 0, ` + at + `),
			(2, 'sam@example.com', 'Sam Lead', 'member', 1, 1, ` + at + `),
			(3, 'mira@example.com', 'Mira Member', 'member', 1, 0, ` + at + `)`,
		`INSERT INTO projects (id, name, slug, created_at) VALUES (1, 'Web Site', 'web-site', ` + at + `)`,
		`INSERT INTO tasks (id, project_id, title, body, status, priority, due_date, created_by, updated_by, created_at, updated_at, reopened_from)
			VALUES (7, 1, 'Order the banners', 'for the stall', 'doing', 1, '2026-12-24', 1, 2, ` + at + `, ` + at + `, ` + at + `)`,
		`INSERT INTO task_assignees (task_id, user_id) VALUES (7, 3)`,
		`INSERT INTO day_plan (user_id, task_id, day) VALUES (3, 7, '2026-12-23')`,
		`INSERT INTO comments (id, task_id, user_id, body, created_at) VALUES (1, 7, 2, 'Check sizes', ` + at + `)`,
		`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (3, 7, '2026-12-21', 90, ` + at + `)`,
		`INSERT INTO timesheets (user_id, week_start, status, submitted_at) VALUES (3, '2026-12-21', 'submitted', ` + at + `)`,
		`INSERT INTO leave_requests (id, user_id, kind, start_date, end_date, reason, created_at)
			VALUES (4, 3, 'casual', '2026-12-28', '2026-12-29', 'family', ` + at + `)`,
		`INSERT INTO notices (id, title, body, pinned, created_by, created_at, updated_at)
			VALUES (2, 'Holiday', 'Office closed', 1, 1, ` + at + `, ` + at + `)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := core.Config{BaseURL: coretest.BaseURL, DataDir: dir, Port: "0"}
	for range 2 {
		app, err := core.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for query, want := range map[string]string{
			`PRAGMA user_version`:                           "7",
			`PRAGMA integrity_check`:                        "ok",
			`SELECT count(*) FROM pragma_foreign_key_check`: "0",
			`SELECT group_concat(name || ' ' || role || ' ' || is_manager, ', ' ORDER BY id) FROM users`:       "Asha Admin admin 0, Sam Lead member 1, Mira Member member 0",
			`SELECT title || ' ' || status || ' ' || priority || ' ' || reopened_from FROM tasks WHERE id = 7`: "Order the banners doing 1 2026-12-20T04:30:00Z",
			`SELECT user_id || ':' || task_id || ':' || day FROM day_plan`:                                     "3:7:2026-12-23",
			`SELECT body FROM comments WHERE id = 1`:                                                           "Check sizes",
			`SELECT sum(minutes) FROM time_entries`:                                                            "90",
			`SELECT status FROM timesheets`:                                                                    "submitted",
			`SELECT kind || ' ' || reason || ' ' || status FROM leave_requests WHERE id = 4`:                   "casual family pending",
			`SELECT title FROM notices WHERE id = 2`:                                                           "Holiday",
			`SELECT count(*) FROM inbox`:                                                                       "0",
		} {
			var got string
			if err := app.RDB.QueryRow(query).Scan(&got); err != nil || got != want {
				t.Errorf("%s = %q %v, want %q", query, got, err, want)
			}
		}
		if _, err := app.DB.Exec(`INSERT INTO inbox (user_id, actor_id, kind, task_id, created_at) VALUES (3, 1, 'bad_kind', 7, ?)`, core.Stamp(app.Now())); err == nil {
			t.Error("inbox accepted bad_kind")
		}
		app.Close()
	}
}

// A populated version-3 database opens with this code, keeps every row, and
// gains the wave-3 columns and task_templates table.
func TestUpgradeFromV3KeepsData(t *testing.T) {
	dir := t.TempDir()
	old, err := sql.Open("sqlite", filepath.Join(dir, "updesk.db")+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"migrations/0001_init.sql",
		"migrations/0002_team_and_day.sql",
		"migrations/0003_inbox.sql",
	} {
		script, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(script)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	const at = "'2026-12-20T04:30:00Z'"
	for _, q := range []string{
		`PRAGMA user_version = 3`,
		`INSERT INTO users (id, email, name, role, active, is_manager, created_at) VALUES
			(1, 'admin@example.com', 'Asha Admin', 'admin', 1, 0, ` + at + `),
			(2, 'mira@example.com', 'Mira Member', 'member', 1, 0, ` + at + `)`,
		`INSERT INTO projects (id, name, slug, created_at) VALUES (1, 'Web Site', 'web-site', ` + at + `)`,
		`INSERT INTO tasks (id, project_id, title, body, status, priority, due_date, created_by, updated_by, created_at, updated_at)
			VALUES (7, 1, 'Order the banners', 'for the stall', 'doing', 1, '2026-12-24', 1, 2, ` + at + `, ` + at + `)`,
		`INSERT INTO task_assignees (task_id, user_id) VALUES (7, 2)`,
		`INSERT INTO inbox (id, user_id, actor_id, kind, task_id, created_at) VALUES (1, 2, 1, 'task_assigned', 7, ` + at + `)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := core.Config{BaseURL: coretest.BaseURL, DataDir: dir, Port: "0"}
	for range 2 {
		app, err := core.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for query, want := range map[string]string{
			`PRAGMA user_version`:                           "7",
			`PRAGMA integrity_check`:                        "ok",
			`SELECT count(*) FROM pragma_foreign_key_check`: "0",
			`SELECT title || '|' || repeat || '|' || COALESCE(repeat_next, 0) FROM tasks WHERE id = 7`:         "Order the banners||0",
			`SELECT name || '|' || description || '|' || COALESCE(target_date, '') FROM projects WHERE id = 1`: "Web Site||",
			`SELECT kind FROM inbox WHERE id = 1`: "task_assigned",
			`SELECT count(*) FROM task_templates`: "0",
		} {
			var got string
			if err := app.RDB.QueryRow(query).Scan(&got); err != nil || got != want {
				t.Errorf("%s = %q %v, want %q", query, got, err, want)
			}
		}
		if _, err := app.DB.Exec(`UPDATE tasks SET repeat = 'hourly' WHERE id = 7`); err == nil {
			t.Error("tasks.repeat accepted 'hourly'")
		}
		if _, err := app.DB.Exec(`UPDATE projects SET target_date = 'soon' WHERE id = 1`); err == nil {
			t.Error("projects.target_date accepted 'soon'")
		}
		if _, err := app.DB.Exec(`INSERT INTO task_templates (name, title, created_by, created_at) VALUES ('   ', 'x', 1, ?)`, at); err == nil {
			t.Error("task_templates accepted blank name")
		}
		app.Close()
	}
}
