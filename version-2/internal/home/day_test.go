package home

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

func pick(t testing.TB, env *coretest.Env, u *core.User, id int64) {
	t.Helper()
	if err := store.New(env.App).SetToday(ctx, u, id, true); err != nil {
		t.Fatal(err)
	}
}

// groupsOf reads My day as "Late: a, b; Today: c".
func groupsOf(t testing.TB, env *coretest.Env, u *core.User) string {
	t.Helper()
	d, _, err := (&handler{app: env.App, store: store.New(env.App)}).nextData(ctx, u, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range d.Day.Lanes {
		var titles []string
		for _, task := range g.Tasks {
			titles = append(titles, task.Title)
		}
		if g.Count != len(titles) {
			t.Errorf("%s says %d, has %d", g.Name, g.Count, len(titles))
		}
		out = append(out, g.Name+": "+strings.Join(titles, ", "))
	}
	return strings.Join(out, "; ")
}

func TestMyDayGroupsEachTaskOnce(t *testing.T) {
	env := setup(t)
	mira := env.Member
	add := func(title, due string, more ...func(*store.NewTask)) int64 {
		n := store.NewTask{Title: title, DueDate: due}
		for _, f := range more {
			f(&n)
		}
		return task(t, env, mira, n)
	}
	lateID := add("late-mine", "2026-12-19")
	add("today-mine", "2026-12-22")
	picked := add("picked-later", "2027-03-01")
	add("week-first", "2026-12-23")
	add("week-last", "2026-12-29")
	add("undated", "")
	add("later", "2026-12-30")
	env.Finish(add("finished", "2026-12-19"))
	add("given-away", "2026-12-19", func(n *store.NewTask) { n.Assignees = []int64{env.Other.ID} })
	unowned := add("picked-not-mine", "", func(n *store.NewTask) { n.Assignees = []int64{env.Other.ID} })
	secret := task(t, env, env.Other, store.NewTask{Title: "omar-private", DueDate: "2026-12-01"})
	pick(t, env, mira, lateID) // late wins over picked
	pick(t, env, mira, picked)
	pick(t, env, mira, unowned)
	pick(t, env, env.Admin, secret) // someone else's pick says nothing about Mira's day
	// A pick left behind on a task Mira cannot see shows nothing.
	exec(t, env, `INSERT INTO day_plan (user_id, task_id, day) VALUES (?,?,'2026-12-22')`, mira.ID, secret)

	// Picked, or due from Monday the 21st to the 28th, is this week.
	want := "This week: late-mine, today-mine, week-first, picked-later, picked-not-mine; " +
		"Later: week-last, later, undated"
	if got := groupsOf(t, env, mira); got != want {
		t.Errorf("groups:\n got %s\nwant %s", got, want)
	}
	page := body(t, env.Get(mira, "/"), http.StatusOK)
	has(t, page, "Good morning, <em>Mira</em>", "Tuesday, 22 December", "Press Start on what you are working on.", "3 days late",
		"Today", "/static/home/home.css?v=", "/static/home/home.js?v=", `action="/tasks/quick"`)
	hasNot(t, page, "omar-private", "given-away", "finished", "All caught", "Manage links", "Who’s doing what", "Needs you")
	// Mine means assigned or picked, for a lead too.
	if got := groupsOf(t, env, env.Admin); got != "This week: omar-private" {
		t.Errorf("admin: %s", got)
	}
}

func TestMyDayRowsChangeTasks(t *testing.T) {
	env := setup(t)
	mira := env.Member
	parent := task(t, env, env.Admin, store.NewTask{Title: "the-parent", Assignees: []int64{env.Other.ID}})
	sub := task(t, env, env.Admin, store.NewTask{Title: "my-subtask", ParentID: parent, Assignees: []int64{mira.ID}})
	rep := task(t, env, mira, store.NewTask{Title: "monthly-job", DueDate: "2026-12-22", Repeat: "monthly", Priority: 1})
	env.Finish(task(t, env, mira, store.NewTask{Title: "sub-done", ParentID: rep}))
	task(t, env, mira, store.NewTask{Title: "sub-open", ParentID: rep, Status: "todo"})
	path := func(id int64) string { return "/tasks/" + strconv.FormatInt(id, 10) }

	page := body(t, env.Get(mira, "/"), http.StatusOK)
	// A subtask names its parent, even one Mira may not open (without linking to it).
	has(t, page, "in "+core.Key(parent)+" the-parent",
		`action="`+path(sub)+`/set" data-quick`,
		`name="field" value="status"`, `name="value" value="done"`, `name="next" value="/"`,
		`href="`+path(sub)+`"`,
		"1 of 2 subtasks", "Today", "↻ monthly", `class="dot-urgent"`,
		`action="/now/`+strconv.FormatInt(rep, 10)+`/start" data-quick`)
	// Extract <main> so layout.html's #upadd dialog pickers do not trigger false positives.
	mainPart := page[strings.Index(page, "<main"):strings.Index(page, "</main>")]
	hasNot(t, mainPart, `href="`+path(parent)+`"`, "<select", `type="date"`)
}

func TestMyDayPages(t *testing.T) {
	env := setup(t)
	for i := range core.PageSize + 2 {
		task(t, env, env.Admin, store.NewTask{Title: "job " + strconv.Itoa(i), Assignees: []int64{env.Member.ID}})
	}
	page := body(t, env.Get(env.Member, "/"), http.StatusOK)
	// Nothing is picked or due, so the first three stand in for the week.
	has(t, page, "these are suggestions", `>Later <span class="lane-count muted">49</span></h2>`, "/?page=2")
	if got := strings.Count(page, `name="value" value="done"`); got != core.PageSize {
		t.Errorf("%d rows, want %d", got, core.PageSize)
	}
	page = body(t, env.Get(env.Member, "/?page=2"), http.StatusOK)
	has(t, page, "job 51", `name="next" value="/?page=2"`)
	// A page that has emptied sends you back to the first one.
	for _, c := range []struct {
		u        *core.User
		from, to string
	}{{env.Member, "/?page=9", "/"}, {env.Admin, "/?view=mine&page=9", "/?view=mine"}, {env.Admin, "/?page=9", "/"}} {
		res := env.Get(c.u, c.from)
		if res.Code != http.StatusSeeOther || res.Header().Get("Location") != c.to {
			t.Errorf("%s: %d %q", c.from, res.Code, res.Header().Get("Location"))
		}
	}
}

func TestWhoLandsWhere(t *testing.T) {
	env := setup(t)
	lead := env.AddManager("Tara Lead", "tara@example.com")
	for name, c := range map[string]struct {
		u    *core.User
		path string
		team bool
	}{
		"admin":               {env.Admin, "/", true},
		"manager":             {lead, "/", true},
		"admin, own day":      {env.Admin, "/?view=mine", false},
		"manager, own day":    {lead, "/?view=mine", false},
		"member":              {env.Member, "/", false},
		"member asks for all": {env.Member, "/?view=team", false},
	} {
		page := body(t, env.Get(c.u, c.path), http.StatusOK)
		team := strings.Contains(page, "Who’s doing what <em>today</em>") && strings.Contains(page, "Needs you ·") && strings.Contains(page, "data-person-id=")
		mine := strings.Contains(page, "Good morning, <em>") && !strings.Contains(page, "Who’s doing what <em>today</em>")
		if team != c.team || mine == c.team {
			t.Errorf("%s: team %v, my day %v", name, team, mine)
		}
		if got := strings.Contains(page, `href="/?view=mine"`); got != c.u.IsLead() {
			t.Errorf("%s: view switch %v", name, got)
		}
		has(t, page, "UpNext", "Smart Pay")
	}
	if res := env.Get(nil, "/"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out got %d", res.Code)
	}
	if res := env.Get(env.Member, "/static/home/home.css"); res.Code != http.StatusOK {
		t.Errorf("stylesheet: %d", res.Code)
	}
	if res := env.Get(env.Member, "/static/home/home.js"); res.Code != http.StatusOK {
		t.Errorf("script: %d", res.Code)
	}
}

// "All caught up" is said only when there is truly nothing.
func TestAllCaughtUp(t *testing.T) {
	env := setup(t)
	for _, c := range []struct {
		u    *core.User
		path string
	}{{env.Admin, "/"}, {env.Member, "/"}} {
		has(t, body(t, env.Get(c.u, c.path), http.StatusOK), "All caught")
	}
	// A lead's own day does not say it: the team may be waiting on them.
	mine := body(t, env.Get(env.Admin, "/?view=mine"), http.StatusOK)
	has(t, mine, "Nothing open for you.")
	hasNot(t, mine, "All caught")

	// An undated task keeps its owner's day open, but nothing needs a lead. An
	// old date is no alarm.
	task(t, env, env.Member, store.NewTask{Title: "some day"})
	hasNot(t, body(t, env.Get(env.Member, "/"), http.StatusOK), "All caught")
	has(t, body(t, env.Get(env.Admin, "/"), http.StatusOK), "Nothing needs you.", "Nothing is waiting on you.")

	late := task(t, env, env.Member, store.NewTask{Title: "slipped", DueDate: "2026-12-21"})
	page := body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page, "Nothing needs you.")
	hasNot(t, page, "All caught")

	exec(t, env, `DELETE FROM tasks WHERE id = ?`, late)
	nobody(t, env, "stray", "")
	page = body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page, "One thing needs you.")
	hasNot(t, page, "All caught")
}
