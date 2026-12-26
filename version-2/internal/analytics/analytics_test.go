package analytics

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

var ctx = context.Background()

// Tuesday 22 December 2026, 10:00 in India.
var now = time.Date(2026, 12, 22, 4, 30, 0, 0, time.UTC)

func setup(t testing.TB) (*coretest.Env, *handler) {
	env := coretest.New(t)
	env.SetNow(now)
	Register(env.App)
	return env, &handler{app: env.App, store: store.New(env.App)}
}

func exec(t testing.TB, env *coretest.Env, query string, args ...any) {
	t.Helper()
	if _, err := env.DB.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func task(t testing.TB, env *coretest.Env, u *core.User, n store.NewTask) int64 {
	t.Helper()
	id, err := store.New(env.App).Create(ctx, u, n)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func logHours(t testing.TB, env *coretest.Env, u *core.User, id int64, day string, minutes int) {
	t.Helper()
	exec(t, env, `INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,?,?,?)`,
		u.ID, id, day, minutes, core.Stamp(now))
}

// values is "label=value" per bar.
func values(c chart) []string {
	var out []string
	for _, r := range c.Rows {
		out = append(out, r.Label+"="+strconv.Itoa(r.Value))
	}
	return out
}

// team builds two members' work: Mira has one slipping, one open and two
// finished (one late); Omar has private work and hours of his own.
func fixture(t *testing.T) (*coretest.Env, *handler) {
	env, h := setup(t)
	mira, omar := env.Member, env.Other
	web := env.AddProject("Website")
	slip := task(t, env, mira, store.NewTask{Title: "mira-slipping", DueDate: "2026-12-01", Priority: 1, ProjectID: web})
	open := task(t, env, mira, store.NewTask{Title: "mira-open"})
	ontime := task(t, env, mira, store.NewTask{Title: "mira-ontime", DueDate: "2026-12-30"})
	env.Finish(ontime)
	env.Finish(task(t, env, mira, store.NewTask{Title: "mira-late", DueDate: "2026-12-01"}))
	theirs := task(t, env, omar, store.NewTask{Title: "omar-private", DueDate: "2026-12-01", Priority: 2})
	task(t, env, env.Admin, store.NewTask{Title: "ownerless", Assignees: []int64{}})
	// Created by Mira for Omar: visible to her, but not her own work.
	task(t, env, mira, store.NewTask{Title: "handed-over", DueDate: "2026-12-01", Assignees: []int64{omar.ID}})

	logHours(t, env, mira, slip, "2026-12-21", 60)
	logHours(t, env, mira, open, "2026-12-15", 30)
	logHours(t, env, mira, ontime, "2026-11-02", 45)  // first day of the window
	logHours(t, env, mira, ontime, "2026-11-01", 999) // before it
	logHours(t, env, omar, theirs, "2026-12-22", 500)
	// Mira once logged hours on a task she can no longer see.
	logHours(t, env, mira, theirs, "2026-12-22", 15)
	return env, h
}

func TestMemberGetsOwnNumbersOnly(t *testing.T) {
	env, h := fixture(t)
	p, err := h.personal(ctx, env.Member)
	if err != nil {
		t.Fatal(err)
	}
	if p.Counts.Open != 2 || p.Counts.Slipping != 1 || p.Counts.ShippedThisWeek != 2 {
		t.Errorf("counts: %+v", p.Counts)
	}
	if p.Record != (record{Shipped: 2, Rate: 50, HasRate: true}) {
		t.Errorf("record: %+v", p.Record)
	}
	want := []string{"2 Nov=45", "9 Nov=0", "16 Nov=0", "23 Nov=0", "30 Nov=0", "7 Dec=0", "14 Dec=30", "This week=75"}
	if got := values(p.Weeks); !slices.Equal(got, want) {
		t.Errorf("weeks: %v", got)
	}
	want = []string{"mira-slipping=60", "mira-ontime=45", "mira-open=30", "Other tasks=15"}
	if got := values(p.Tasks); !slices.Equal(got, want) {
		t.Errorf("tasks: %v", got)
	}
	if last := p.Tasks.Rows[3]; last.Task != 0 {
		t.Errorf("the hidden task is linked: %+v", last)
	}

	res := env.Get(env.Member, "/analytics")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d", res.Code)
	}
	page := res.Body.String()
	for _, s := range []string{"Your <em>numbers.</em>", "mira-slipping", "Other tasks", "50%", "/static/analytics/analytics.css?v="} {
		if !strings.Contains(page, s) {
			t.Errorf("missing %q", s)
		}
	}
	for _, s := range []string{"omar-private", "Omar", "Asha", "handed-over", "Needs an owner", "Person by person", "Website", "8h 20m"} {
		if strings.Contains(page, s) {
			t.Errorf("a member sees %q", s)
		}
	}
	if res := env.Get(nil, "/analytics"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out got %d", res.Code)
	}
	if res := env.Get(env.Member, "/static/analytics/analytics.css"); res.Code != http.StatusOK {
		t.Errorf("stylesheet: %d", res.Code)
	}
	if _, err := h.team(ctx, env.Member, 1); err != store.ErrForbidden {
		t.Errorf("team for a member: %v", err)
	}
}

func TestAdminSeesTheTeam(t *testing.T) {
	env, h := fixture(t)
	d, err := h.team(ctx, env.Admin, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Open: mira-slipping, mira-open, omar-private, ownerless, handed-over.
	if d.Counts.Open != 5 || d.Counts.Slipping != 3 || d.Counts.Unowned != 1 || d.Counts.ShippedThisWeek != 2 {
		t.Errorf("counts: %+v", d.Counts)
	}
	want := []string{"P1 Urgent=1", "P2 High=1", "P3 Medium=0", "P4 Low=0", "No priority=3"}
	if got := values(d.Priorities); !slices.Equal(got, want) {
		t.Errorf("priorities: %v", got)
	}
	want = []string{"On time=1", "Late=1", "No due date=0"}
	if got := values(d.Delivery); !slices.Equal(got, want) {
		t.Errorf("delivery: %v", got)
	}
	people := []person{
		{Name: "Asha Admin", Active: true},
		{Name: "Mira Member", Active: true, Open: 2, Slipping: 1, OnTime: 1, Late: 1, ShippedWeek: 2, Week: 75, Window: 150},
		{Name: "Omar Other", Active: true, Open: 2, Slipping: 2, Week: 500, Window: 500},
	}
	if !slices.Equal(d.People, people) {
		t.Errorf("people: %+v", d.People)
	}
	want = []string{"No project=590", "Website=60"}
	if got := values(d.Projects); !slices.Equal(got, want) {
		t.Errorf("projects: %v", got)
	}

	res := env.Get(env.Admin, "/analytics")
	if res.Code != http.StatusOK {
		t.Fatalf("status %d", res.Code)
	}
	page := res.Body.String()
	for _, s := range []string{"Needs an owner", "Person by person", "Mira Member", "Omar Other", "Website", "8h 20m", "Your <em>own.</em>"} {
		if !strings.Contains(page, s) {
			t.Errorf("missing %q", s)
		}
	}

	// Someone who has left stays listed only while they still hold something.
	gone := env.AddUser("Gia Gone", "gia@example.com", core.RoleMember)
	exec(t, env, `UPDATE users SET active = 0 WHERE id IN (?,?)`, gone.ID, env.Other.ID)
	if d, err = h.team(ctx, env.Admin, 1); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range d.People {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"Asha Admin", "Mira Member", "Omar Other"}) || d.People[2].Active {
		t.Errorf("after leaving: %v", names)
	}
}

func TestEmptyAndPaged(t *testing.T) {
	env, _ := setup(t)
	for _, u := range []*core.User{env.Member, env.Admin} {
		res := env.Get(u, "/analytics")
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "No hours in the last 8 weeks") {
			t.Fatalf("empty %s: %d", u.Name, res.Code)
		}
	}
	for i := range core.PageSize {
		env.AddUser("Zed "+strconv.Itoa(100+i), "zed"+strconv.Itoa(i)+"@example.com", core.RoleMember)
	}
	page := env.Get(env.Admin, "/analytics").Body.String()
	if !strings.Contains(page, "/analytics?page=2") {
		t.Error("no next page of people")
	}
	page = env.Get(env.Admin, "/analytics?page=2").Body.String()
	if !strings.Contains(page, "Zed 149") || strings.Contains(page, "Asha Admin</span></td>") {
		t.Error("page 2 is wrong")
	}
}

func TestPagesStayFast(t *testing.T) {
	if testing.Short() || raceEnabled || os.Getenv("CI") != "" {
		t.Skip("timing test") // a shared CI runner is too uneven to time
	}
	env, _ := setup(t)
	stamp := core.Stamp(now)
	for i := range 8 {
		env.AddUser("Person "+strconv.Itoa(i), "p"+strconv.Itoa(i)+"@example.com", core.RoleMember)
	}
	exec(t, env, `INSERT INTO projects (name, slug, created_at) VALUES ('One','one',?1), ('Two','two',?1)`, stamp)
	exec(t, env, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 5000)
		INSERT INTO tasks (title, project_id, status, priority, due_date, completed_at, created_by, updated_by, created_at, updated_at)
		SELECT 'task ' || i, 1 + i % 2, CASE i % 3 WHEN 0 THEN 'done' WHEN 1 THEN 'todo' ELSE 'doing' END, i % 5,
			date('2026-10-01', '+' || (i % 120) || ' days'), CASE i % 3 WHEN 0 THEN ?2 END, ?1, ?1, ?2, ?2 FROM n`,
		env.Member.ID, stamp)
	exec(t, env, `INSERT INTO task_assignees (task_id, user_id)
		SELECT t.id, u.id FROM tasks t JOIN users u ON u.id = 1 + t.id % (SELECT count(*) FROM users)`)
	exec(t, env, `INSERT INTO time_entries (user_id, task_id, day, minutes, created_at)
		SELECT a.user_id, a.task_id, date('2026-10-01', '+' || (a.task_id % 85) || ' days'), 30, ? FROM task_assignees a`, stamp)

	for _, u := range []*core.User{env.Member, env.Admin} {
		// The fastest of five, so that a busy machine does not fail the test.
		best := time.Hour
		for range 5 {
			r := env.Request(u, http.MethodGet, "/analytics", nil)
			start := time.Now()
			res := env.Serve(r)
			best = min(best, time.Since(start))
			if res.Code != http.StatusOK {
				t.Fatalf("status %d", res.Code)
			}
		}
		t.Logf("/analytics as %s: %v", u.Role, best)
		if best > 100*time.Millisecond {
			t.Errorf("/analytics as %s took %v", u.Role, best)
		}
	}
}

func TestTeamManagerSeesTheTeam(t *testing.T) {
	env, h := fixture(t)
	lead := env.AddManager("Tara Lead", "tara@example.com")
	d, err := h.team(ctx, lead, 1)
	if err != nil || d.Counts.Open != 5 {
		t.Fatalf("team: %v %+v", err, d.Counts)
	}
	page := env.Get(lead, "/analytics").Body.String()
	for _, s := range []string{"Person by person", "Omar Other", "Needs an owner"} {
		if !strings.Contains(page, s) {
			t.Errorf("missing %q", s)
		}
	}
}

func TestMeetingsCount(t *testing.T) {
	env, h := fixture(t)
	web := int64(0)
	if err := env.RDB.QueryRow(`SELECT id FROM projects WHERE name = 'Website'`).Scan(&web); err != nil {
		t.Fatal(err)
	}
	other := func(u *core.User, day, kind string, project any, minutes int) {
		exec(t, env, `INSERT INTO other_time (user_id, day, kind, project_id, minutes, note, created_at)
			VALUES (?,?,?,?,?,'talked',?)`, u.ID, day, kind, project, minutes, core.Stamp(now))
	}
	other(env.Member, "2026-12-21", "standup", nil, 15)
	other(env.Member, "2026-12-22", "meeting", web, 60)
	other(env.Member, "2026-12-15", "other", web, 30) // not a meeting
	other(env.Member, "2026-11-01", "meeting", web, 600)
	other(env.Other, "2026-12-22", "meeting", nil, 25)

	p, err := h.personal(ctx, env.Member)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2 Nov=45", "9 Nov=0", "16 Nov=0", "23 Nov=0", "30 Nov=0", "7 Dec=0", "14 Dec=60", "This week=150"}
	if got := values(p.Weeks); !slices.Equal(got, want) {
		t.Errorf("own weeks: %v", got)
	}
	// Hours per task stays task time.
	want = []string{"mira-slipping=60", "mira-ontime=45", "mira-open=30", "Other tasks=15"}
	if got := values(p.Tasks); !slices.Equal(got, want) {
		t.Errorf("tasks: %v", got)
	}

	d, err := h.team(ctx, env.Admin, 1)
	if err != nil {
		t.Fatal(err)
	}
	if m := d.People[1]; m.Week != 150 || m.Window != 255 {
		t.Errorf("mira: %+v", m)
	}
	want = []string{"No project=590", "Website=150"}
	if got := values(d.Projects); !slices.Equal(got, want) {
		t.Errorf("projects: %v", got)
	}
	// 14 Dec: 0 of 60. This week: 15+60+25 of 150+525.
	want = []string{"2 Nov=0", "9 Nov=0", "16 Nov=0", "23 Nov=0", "30 Nov=0", "7 Dec=0", "14 Dec=0", "This week=15"}
	if got := values(d.Meetings); !slices.Equal(got, want) {
		t.Errorf("meetings: %v", got)
	}
	page := env.Get(env.Admin, "/analytics").Body.String()
	for _, s := range []string{"Time in meetings", `title="This week: 15%, 1h 40m of 11h 15m"`, `title="9 Nov: 0%, nothing logged"`} {
		if !strings.Contains(page, s) {
			t.Errorf("missing %q", s)
		}
	}
	if page = env.Get(env.Member, "/analytics").Body.String(); strings.Contains(page, "Time in meetings") {
		t.Error("a member sees the team's meetings")
	}
}
