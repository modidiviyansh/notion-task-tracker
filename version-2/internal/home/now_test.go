package home

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

func num(id int64) string { return strconv.FormatInt(id, 10) }

func TestStartStuckAndDone(t *testing.T) {
	env := setup(t)
	mira := env.Member
	first := task(t, env, mira, store.NewTask{Title: "first-job", Status: "todo"})
	second := task(t, env, mira, store.NewTask{Title: "second-job"})
	omars := task(t, env, env.Other, store.NewTask{Title: "omar-job"})
	start := func(u *core.User, id int64) int {
		return env.Post(u, "/now/"+num(id)+"/start", url.Values{"next": {"/"}}).Code
	}
	status := func(id int64) (s string) {
		t.Helper()
		if err := env.DB.QueryRow(`SELECT status FROM tasks WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	if c := start(mira, first); c != http.StatusSeeOther {
		t.Fatalf("start: %d", c)
	}
	if c := start(mira, omars); c != http.StatusNotFound {
		t.Errorf("starting a task out of sight: %d", c)
	}
	if status(first) != "doing" {
		t.Errorf("status %q", status(first))
	}
	page := body(t, env.Get(mira, "/"), http.StatusOK)
	has(t, page, `id="now-title"><a href="/tasks/`+num(first)+`">first-job</a>`, "since 10:00", "Done, log hours",
		"You are on one thing.", "Switch")

	// Stuck is a note to the team, and a blocker on the task.
	env.Post(mira, "/now/"+num(first)+"/stuck", url.Values{"reason": {"waiting for footage"}, "next": {"/"}})
	has(t, body(t, env.Get(env.Admin, "/"), http.StatusOK), "waiting for footage", "Stuck")
	var blockers int
	if err := env.DB.QueryRow(`SELECT count(*) FROM comments WHERE task_id = ? AND kind = 'blocker'`, first).
		Scan(&blockers); err != nil || blockers != 1 {
		t.Errorf("%d blockers, %v", blockers, err)
	}
	env.Post(mira, "/now/"+num(first)+"/stuck", url.Values{"next": {"/"}})
	hasNot(t, body(t, env.Get(mira, "/"), http.StatusOK), "waiting for footage")

	// Switching moves Now; moving the task out of Doing clears it.
	start(mira, second)
	has(t, body(t, env.Get(mira, "/"), http.StatusOK), `id="now-title"><a href="/tasks/`+num(second)+`">`)
	exec(t, env, `UPDATE tasks SET status = 'todo' WHERE id IN (?,?)`, first, second)
	hasNot(t, body(t, env.Get(mira, "/"), http.StatusOK), `id="now-title"`)

	// Only the task in hand can be stuck.
	env.Post(mira, "/now/"+num(second)+"/stuck", url.Values{"reason": {"no"}, "next": {"/"}})
	if err := env.DB.QueryRow(`SELECT count(*) FROM comments WHERE task_id = ?`, second).Scan(&blockers); err != nil || blockers != 0 {
		t.Errorf("%d comments, %v", blockers, err)
	}
}

func TestWeeklyPick(t *testing.T) {
	env := setup(t)
	mira := env.Member
	var ids []int64
	for i := range 5 {
		ids = append(ids, task(t, env, mira, store.NewTask{Title: "job " + strconv.Itoa(i)}))
	}
	task(t, env, mira, store.NewTask{Title: "dated", DueDate: "2026-12-24"})
	omars := task(t, env, env.Other, store.NewTask{Title: "omar-job"})
	picks := func() (got []int64) {
		t.Helper()
		rows, err := env.DB.Query(`SELECT task_id FROM day_plan WHERE user_id = ? ORDER BY task_id`, mira.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, id)
		}
		return got
	}
	save := func(u *core.User, shown, pick []int64) int {
		v := url.Values{"person": {num(mira.ID)}}
		for _, id := range shown {
			v.Add("shown", num(id))
		}
		for _, id := range pick {
			v.Add("pick", num(id))
		}
		return env.Post(u, "/week", v).Code
	}

	// A member sees only their own list; a lead sees everyone's.
	page := body(t, env.Get(mira, "/week"), http.StatusOK)
	has(t, page, "job 0", "dated", "1 picked, 5 later", `type="checkbox" checked disabled`)
	hasNot(t, page, "omar-job")
	has(t, body(t, env.Get(env.Admin, "/week"), http.StatusOK), "Mira Member", "Omar Other", "omar-job")

	if c := save(env.Admin, ids, ids[:2]); c != http.StatusSeeOther {
		t.Fatalf("save: %d", c)
	}
	if got := picks(); !slices.Equal(got, ids[:2]) {
		t.Errorf("picks %v", got)
	}
	// Another member may not set Mira's week, and nothing of Omar's slips in.
	if c := save(env.Other, ids, nil); c != http.StatusForbidden {
		t.Errorf("another member: %d", c)
	}
	save(mira, []int64{ids[0], omars}, []int64{omars})
	if got := picks(); !slices.Equal(got, ids[1:2]) {
		t.Errorf("after untick %v", got)
	}
	has(t, body(t, env.Get(mira, "/week"), http.StatusOK), "2 picked, 4 later")
}

func TestDeadlinePlan(t *testing.T) {
	env := setup(t)
	mira := env.Member
	parent := task(t, env, env.Admin, store.NewTask{Title: "the-videos", DueDate: "2026-12-24", Assignees: []int64{mira.ID}})
	for i, m := range []int{120, 120, 180} {
		task(t, env, env.Admin, store.NewTask{Title: "video " + strconv.Itoa(i), ParentID: parent, Expected: m,
			Assignees: []int64{mira.ID}})
	}
	page := body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page, "the-videos", "due Thu 24 Dec", "0 of 3 steps done", "7h left", "Tue 22", "Wed 23", "Fixes")
	hasNot(t, body(t, env.Get(mira, "/"), http.StatusOK), "steps done")

	// A step with no date of its own is in the week of the task it belongs to.
	my := body(t, env.Get(mira, "/"), http.StatusOK)
	has(t, my, `This week <span class="mono muted">4</span>`)
	hasNot(t, my, `id="later"`)

	steps := []store.Step{{Minutes: 120}, {Minutes: 120}, {Minutes: 180}, {Minutes: 180}, {Minutes: 180}, {Minutes: 180}}
	ist := env.App.IST
	days := planDays(steps, time.Date(2026, 12, 31, 0, 0, 0, 0, ist), time.Date(2026, 12, 27, 9, 0, 0, 0, ist))
	var got []string
	for _, d := range days {
		got = append(got, d.Label+" "+strconv.Itoa(d.Minutes/60))
	}
	if want := []string{"Mon 28 4", "Tue 29 6", "Wed 30 6", "Thu 31 0"}; !slices.Equal(got, want) || !days[3].Fixes {
		t.Errorf("plan %v", got)
	}
	// Due today, or on a weekend with no working day left: all on the one day.
	for _, due := range []int{22, 27} {
		d := planDays(steps, time.Date(2026, 12, due, 0, 0, 0, 0, ist), time.Date(2026, 12, due, 9, 0, 0, 0, ist))
		if len(d) != 1 || len(d[0].Steps) != 6 {
			t.Errorf("due %d: %+v", due, d)
		}
	}
}
