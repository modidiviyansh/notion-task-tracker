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

func nobody(t testing.TB, env *coretest.Env, title, due string) int64 {
	t.Helper()
	id := task(t, env, env.Admin, store.NewTask{Title: title, DueDate: due})
	exec(t, env, `DELETE FROM task_assignees WHERE task_id = ?`, id)
	return id
}

func team(t testing.TB, env *coretest.Env, u *core.User) teamData {
	t.Helper()
	d, _, err := (&handler{app: env.App, store: store.New(env.App)}).nextData(ctx, u, true, 1)
	if err != nil {
		t.Fatal(err)
	}
	return d.Desk
}

func TestNeedsYouIsWhatThisLeadMayDecide(t *testing.T) {
	env := setup(t)
	lead := env.AddManager("Tara Lead", "tara@example.com")
	peer := env.AddManager("Uma Lead", "uma@example.com")
	ask := func(u *core.User, from, to, status, reason string) string {
		return strconv.FormatInt(exec(t, env, `INSERT INTO leave_requests
			(user_id, kind, start_date, end_date, reason, status, created_at) VALUES (?,'sick',?,?,?,?,?)`,
			u.ID, from, to, reason, status, core.Stamp(now)), 10)
	}
	mine := ask(env.Member, "2027-01-04", "2027-01-06", "pending", "member-reason")
	ask(lead, "2027-01-04", "2027-01-04", "pending", "own-reason")
	ask(peer, "2027-01-05", "2027-01-05", "pending", "peer-reason")
	ask(env.Admin, "2027-01-05", "2027-01-05", "pending", "admin-reason")
	ask(env.Other, "2027-01-06", "2027-01-08", "approved", "other-reason") // off at the same time
	ask(peer, "2027-01-07", "2027-01-07", "approved", "later-reason")      // not then
	ask(env.Member, "2026-12-01", "2026-12-01", "rejected", "old-reason")
	sheet := func(u *core.User) string {
		exec(t, env, `INSERT INTO diary_days (user_id, day, status, submitted_at)
			VALUES (?,'2026-12-15','submitted','2026-12-19T10:00:00Z')`, u.ID)
		return "/hours/approvals/" + strconv.FormatInt(u.ID, 10) + "/2026-12-14"
	}
	work := task(t, env, env.Member, store.NewTask{Title: "work"})
	exec(t, env, `INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-15',150,?)`,
		env.Member.ID, work, core.Stamp(now))
	memberWeek, peerWeek, adminWeek, ownWeek := sheet(env.Member), sheet(peer), sheet(env.Admin), sheet(lead)

	d := team(t, env, lead)
	if d.LeaveCount != 1 || len(d.Leave) != 1 || d.Leave[0].AlsoAwayThen != "Omar Other" || d.Leave[0].Kind != "Sick" {
		t.Errorf("manager's leave: %d %+v", d.LeaveCount, d.Leave)
	}
	if d.WeekCount != 1 || len(d.Weeks) != 1 || d.Weeks[0].Name != "Mira Member" || d.Weeks[0].Minutes != 150 {
		t.Errorf("manager's weeks: %d %+v", d.WeekCount, d.Weeks)
	}
	page := body(t, env.Get(lead, "/"), http.StatusOK)
	has(t, page, "2 things need you.", "Needs you · 2", "2 things need you", "Leave, hours",
		"member-reason", "Also away then: Omar Other",
		`action="/leave/`+mine+`/approve" data-quick`, `formaction="/leave/`+mine+`/reject"`,
		`action="`+memberWeek+`/approve" data-quick`, `href="`+memberWeek+`"`, `name="submitted_at" value="2026-12-19T10:00:00Z"`,
		`name="next" value="/"`, "2h 30m")
	hasNot(t, page, "own-reason", "peer-reason", "admin-reason", "other-reason", peerWeek, adminWeek, ownWeek)

	// An admin decides everyone's.
	d = team(t, env, env.Admin)
	if d.LeaveCount != 4 || d.WeekCount != 4 {
		t.Errorf("admin: %d leave, %d weeks", d.LeaveCount, d.WeekCount)
	}
	// A member gets none of it, whatever they ask for.
	page = body(t, env.Get(env.Member, "/?view=team"), http.StatusOK)
	hasNot(t, page, "Needs you", "member-reason", "peer-reason", "/approve", "/reject")

	for i := range deskRequests + 2 {
		ask(env.Other, "2027-02-"+strconv.Itoa(10+i), "2027-02-"+strconv.Itoa(10+i), "pending", "more")
	}
	d = team(t, env, lead)
	if d.LeaveCount != deskRequests+3 || len(d.Leave) != deskRequests {
		t.Errorf("%d of %d", len(d.Leave), d.LeaveCount)
	}
	has(t, body(t, env.Get(lead, "/"), http.StatusOK), "3 more leave requests")
}

func TestPeopleAndUnassigned(t *testing.T) {
	env := setup(t)
	mira, omar := env.Member.ID, env.Other.ID
	for _, n := range []store.NewTask{
		{Title: "later-task", DueDate: "2027-01-10"},
		{Title: "this-week-task", DueDate: "2026-12-25", Repeat: "weekly"},
		{Title: "no-date-task"},
		{Title: "doing-task", Status: "doing", DueDate: "2026-12-29"},
		{Title: "overdue", DueDate: "2026-12-21", Status: "review", Priority: 1},
		{Title: "today", DueDate: "2026-12-22", Status: "backlog", Repeat: "monthly"},
		{Title: "archived", DueDate: "2026-12-01", Status: "archived"},
		{Title: "shared", Assignees: []int64{mira, omar}},
	} {
		if n.Assignees == nil {
			n.Assignees = []int64{mira}
		}
		task(t, env, env.Admin, n)
	}
	env.Finish(task(t, env, env.Admin, store.NewTask{Title: "done", DueDate: "2026-12-01", Assignees: []int64{mira}}))
	nobody(t, env, "stray-late", "2026-12-01")
	nobody(t, env, "stray", "")
	exec(t, env, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at) VALUES
		(?,'casual','2026-12-22','2026-12-22','approved',''), (?,'casual','2026-12-28','2026-12-28','approved','')`, mira, omar)
	gone := env.AddUser("Gita Gone", "gita@example.com", core.RoleMember)
	exec(t, env, `UPDATE users SET active = 0 WHERE id = ?`, gone.ID)

	d := team(t, env, env.Admin)
	if len(d.Lanes) != 3 {
		t.Fatalf("lanes: %+v", d.Lanes)
	}
	if !d.Lanes[0].IsYou || d.Lanes[0].UserID != env.Admin.ID {
		t.Errorf("viewer not first: %+v", d.Lanes[0])
	}
	rows := map[string]teamLane{}
	for _, w := range d.Lanes {
		rows[w.Name] = w
	}
	m := rows["Mira Member"]
	if m.Open != 7 || m.Late != 1 || m.Today != 1 || len(m.Tasks) != laneCap || m.More() != 2 ||
		m.Away == nil || !m.Away.Today {
		t.Errorf("mira: %+v %+v", m, m.Away)
	}
	// Ordered late -> today -> by due date -> no date.
	wantOrder := []string{"overdue", "today", "this-week-task", "doing-task", "later-task"}
	for i, want := range wantOrder {
		if m.Tasks[i].Title != want {
			t.Errorf("mira task[%d] = %q, want %q", i, m.Tasks[i].Title, want)
		}
	}
	if o := rows["Omar Other"]; o.Open != 1 || o.Late != 0 || o.Away == nil || o.Away.Today {
		t.Errorf("omar: %+v", o)
	}
	if a := rows["Asha Admin"]; a.Open != 0 || a.Away != nil {
		t.Errorf("asha: %+v", a)
	}
	if d.UnownedCount != 2 || d.UnownedLate != 1 {
		t.Errorf("unowned: %d (%d late)", d.UnownedCount, d.UnownedLate)
	}

	id := strconv.FormatInt(mira, 10)
	adminID := strconv.FormatInt(env.Admin.ID, 10)
	page := body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page,
		`data-person-id="`+adminID+`"`, `data-person-id="`+id+`"`,
		`href="/tasks?person=`+id+`"`, `>2 more</a>`,
		`href="/tasks/new?assignee=`+adminID+`" data-upadd data-assignee="`+adminID+`">+ Add for You</a>`,
		`href="/tasks/new?assignee=`+id+`" data-upadd data-assignee="`+id+`">+ Add for Mira Member</a>`,
		"Away today", "Away 28 Dec", "1 day late", "Today", "↻ monthly", "Fri", "↻ weekly")
	mainPart := page[strings.Index(page, "<main"):strings.Index(page, "</main>")]
	hasNot(t, mainPart, "Gita Gone", "<select")
}

func TestUnownedAndLate(t *testing.T) {
	env := setup(t)
	for i := range deskUnowned + 2 {
		nobody(t, env, "stray "+strconv.Itoa(i), "")
	}
	for i := range 4 {
		task(t, env, env.Member, store.NewTask{Title: "slip " + strconv.Itoa(i), DueDate: "2026-12-" + strconv.Itoa(10+i)})
	}
	both := task(t, env, env.Admin, store.NewTask{Title: "oldest", DueDate: "2026-11-01",
		Assignees: []int64{env.Member.ID, env.Other.ID}})
	task(t, env, env.Member, store.NewTask{Title: "not yet", DueDate: "2026-12-22"})
	env.Finish(task(t, env, env.Member, store.NewTask{Title: "shipped", DueDate: "2026-11-01"}))

	d := team(t, env, env.Admin)
	if d.UnownedCount != deskUnowned+2 || len(d.Unowned) != deskUnowned {
		t.Errorf("unowned: %d of %d", len(d.Unowned), d.UnownedCount)
	}
	if d.LateCount != 5 {
		t.Errorf("lateCount: %d, want 5", d.LateCount)
	}
	page := body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page, "7 things need you. 5 tasks are late.",
		"7 without an owner", "Drag onto a person", "2 more",
		"51 days late", `class="late"`,
		`data-task-id="`+strconv.FormatInt(both, 10)+`"`,
		`data-assignees="`+strconv.FormatInt(env.Member.ID, 10)+`,`+strconv.FormatInt(env.Other.ID, 10)+`"`,
		`id="lane-handoff-form"`, `name="field" value="assignees"`,
		`<summary class="give-btn"`)
	if got := strings.Count(page, `class="give-to"`); got != deskUnowned {
		t.Errorf("%d give-to controls, want %d", got, deskUnowned)
	}
}
