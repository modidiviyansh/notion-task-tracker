package home

import (
	"net/http"
	"os"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

// seed fills the database with a few thousand rows of everything UpNext reads.
func seed(t *testing.T) (func(u *core.User, path string), *coretest.Env) {
	env := setup(t)
	stamp := core.Stamp(now)
	for _, q := range []string{
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 5000)
		 INSERT INTO tasks (title, status, priority, due_date, created_by, updated_by, created_at, updated_at)
		 SELECT 'task ' || i, CASE i % 3 WHEN 0 THEN 'done' WHEN 1 THEN 'todo' ELSE 'doing' END, i % 5,
			date('2026-10-01', '+' || (i % 120) || ' days'), ?1, ?1, ?2, ?2 FROM n`,
		`INSERT INTO task_assignees (task_id, user_id) SELECT id, CASE id % 2 WHEN 0 THEN ?1 ELSE ?3 END FROM tasks WHERE ?2 <> ''`,
		`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at)
		 SELECT CASE id % 2 WHEN 0 THEN ?1 ELSE ?3 END, id, date('2026-09-01', '+' || (id % 120) || ' days'), 30, ?2 FROM tasks`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 3000)
		 INSERT INTO notices (title, body, pinned, created_by, created_at, updated_at)
		 SELECT 'notice ' || i, 'Some **news**.', i % 500 = 0, ?1, ?2, ?2 FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 3000)
		 INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at)
		 SELECT ?1, 'casual', date('2020-01-01', '+' || i || ' days'), date('2020-01-01', '+' || i || ' days'), 'approved', ?2 FROM n`,
		// Work for the team view: requests, weeks, tasks nobody has, and picks.
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 100)
		 INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at)
		 SELECT ?3, 'casual', date('2027-01-01', '+' || i || ' days'), date('2027-01-01', '+' || i || ' days'), 'pending', ?2 FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 100)
		 INSERT INTO diary_days (user_id, day, status, submitted_at)
		 SELECT ?1, date('2025-01-06', '+' || (i * 7) || ' days'), 'submitted', ?2 FROM n`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 5000)
		 INSERT INTO other_time (user_id, day, kind, minutes, note, created_at)
		 SELECT CASE i % 2 WHEN 0 THEN ?1 ELSE ?3 END, date('2025-01-06', '+' || (i % 700) || ' days'), 'standup', 15, 'standup', ?2 FROM n`,
		`DELETE FROM task_assignees WHERE task_id % 10 = 1 AND ?1 > 0 AND ?2 <> '' AND ?3 > 0`,
		`INSERT INTO day_plan (user_id, task_id, day) SELECT ?1, id, '2026-12-22' FROM tasks WHERE id % 50 = 0 AND ?2 <> '' AND ?3 > 0`,
	} {
		exec(t, env, q, env.Member.ID, stamp, env.Other.ID)
	}
	check := func(u *core.User, path string) {
		if u == nil {
			u = env.Member
		}
		// The fastest of five, so that a busy machine does not fail the test.
		best := time.Hour
		for range 5 {
			r := env.Request(u, http.MethodGet, path, nil)
			start := time.Now()
			res := env.Serve(r)
			best = min(best, time.Since(start))
			if res.Code != http.StatusOK {
				t.Fatalf("%s: %d", path, res.Code)
			}
		}
		t.Logf("%s: %v", path, best)
		if best > 100*time.Millisecond {
			t.Errorf("%s took %v", path, best)
		}
	}
	return check, env
}

func TestPagesStayFast(t *testing.T) {
	if testing.Short() || raceEnabled || os.Getenv("CI") != "" {
		t.Skip("timing test") // a shared CI runner is too uneven to time
	}
	check, env := seed(t)
	check(nil, "/") // My day
	check(nil, "/?page=10")
	check(env.Admin, "/") // Team today
	check(env.Admin, "/?view=mine")
	check(nil, "/notices")
	check(nil, "/notices?page=50")
	check(nil, "/links")
}
