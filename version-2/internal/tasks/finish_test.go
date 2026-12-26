package tasks

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"updesk/internal/store"
)

// sent is what the finish screen's form would post: its hidden fields.
func sent(t *testing.T, body, action string) url.Values {
	t.Helper()
	_, form, ok := strings.Cut(body, `method="post" action="`+action+`"`+` data-guard>`)
	if !ok {
		t.Fatalf("no finish form for %s in\n%s", action, body)
	}
	form, _, _ = strings.Cut(form, "</form>")
	v := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`).FindAllStringSubmatch(form, -1) {
		v.Add(m[1], html.UnescapeString(m[2]))
	}
	return v
}

func typed(v url.Values, hours, note, day string) url.Values {
	v.Set("log_hours", hours)
	v.Set("log_note", note)
	v.Set("log_day", day)
	return v
}

func (e env) logged(id int64) (s string) {
	e.t.Helper()
	if err := e.RDB.QueryRow(`SELECT COALESCE(group_concat(user_id || ' ' || day || ' ' || minutes || ' ' || note, '; '), '')
		FROM time_entries WHERE task_id = ?`, id).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestFinishingAsksForHoursOnEveryRoute(t *testing.T) {
	for _, route := range []string{"status", "set", "form", "page"} {
		t.Run(route, func(t *testing.T) {
			e := setup(t)
			id := e.add(e.Member, store.NewTask{Title: "Paint the gate"})
			path := "/tasks/" + id64(id)
			to, form := path+"/status", url.Values{"status": {"done"}, "next": {"/board"}}
			back := "/board"
			switch route {
			case "set": // the home page, rows and the side panel
				to, form = path+"/set", set("status", "done")
				back = "/tasks?tab=all&q=a+b"
			case "form": // the task page
				to, form, back = path, e.editForm(id), path
				form.Set("status", "done")
				form.Set("title", "Paint the main gate")
			}

			var body string
			if route == "page" { // the link from a refused bulk change
				to, back = path+"/status", "/tasks"
				body = e.page(e.Member, path+"/finish?next=/tasks", 200)
			} else {
				body = e.post(e.Member, to, form, http.StatusConflict).Body.String()
			}
			has(t, body, "Log your", "Log and finish", `name="log_hours"`, `name="log_note"`,
				`name="log_day" value="2026-03-10"`)
			has(t, html.UnescapeString(body), `href="`+back+`">Cancel</a>`)
			lacks(t, body, "not logged hours", "Reopen 10", `name="anyway"`)
			if task := e.task(id); task.Status != "todo" || task.Title != "Paint the gate" {
				t.Fatalf("changed before asking: %s %s", task.Status, task.Title)
			}

			// Bad input comes back with what was typed, and nothing changes.
			for _, bad := range []struct{ hours, note, day, says string }{
				{"lots", "Primed it", "2026-03-10", "Write hours like"},
				{"2", "   ", "2026-03-10", "Say what you did."},
				{"2", "Primed it", "2026-03-11", "has not happened yet"},
				{"25", "Primed it", "2026-03-10", "Write hours like"},
			} {
				body = e.post(e.Member, to, typed(sent(t, body, to), bad.hours, bad.note, bad.day), 400).Body.String()
				has(t, body, bad.says, `name="log_hours" value="`+bad.hours+`"`, `name="log_note" value="`+bad.note+`"`,
					`name="log_day" value="`+bad.day+`"`)
				if e.task(id).Status != "todo" || e.logged(id) != "" {
					t.Fatalf("%+v: %s %q", bad, e.task(id).Status, e.logged(id))
				}
			}

			res := e.post(e.Member, to, typed(sent(t, body, to), "1:30", "Primed it", "2026-03-09"), 303)
			if got := res.Header().Get("Location"); got != back {
				t.Errorf("back to %q, want %q", got, back)
			}
			task := e.task(id)
			if task.Status != "done" || e.logged(id) != id64(e.Member.ID)+" 2026-03-09 90 Primed it" {
				t.Fatalf("%s %q", task.Status, e.logged(id))
			}
			if route == "form" && task.Title != "Paint the main gate" {
				t.Errorf("the other change was lost: %q", task.Title)
			}
			if got := flash(res); !strings.Contains(got, "Logged 1h 30m.") {
				t.Errorf("flash %q", got)
			}

			// Sent twice, the hours are not logged twice.
			again := typed(url.Values{}, "1:30", "Primed it", "2026-03-09")
			for name, v := range sent(t, body, to) {
				again[name] = v
			}
			res = e.post(e.Member, to, again, 303)
			if got := flash(res); !strings.Contains(got, "already Done") || strings.Contains(e.logged(id), ";") {
				t.Errorf("twice: %q %q", got, e.logged(id))
			}

			// With hours on it, it finishes with one click from then on.
			e.post(e.Member, path+"/status", url.Values{"status": {"todo"}}, 303)
			e.post(e.Member, path+"/set", set("status", "done"), 303)
		})
	}
}

func TestFinishScreenUndoSubtasksAndOthers(t *testing.T) {
	e := setup(t)
	parent := e.add(e.Member, store.NewTask{Title: "Paint the gate"})
	child := e.add(e.Member, store.NewTask{Title: "Buy the paint", ParentID: parent})
	e.add(e.Member, store.NewTask{Title: "Sand it", ParentID: parent})
	path := "/tasks/" + id64(parent)

	// A subtask ticks freely.
	e.post(e.Member, "/tasks/"+id64(child)+"/status", url.Values{"status": {"done"}}, 303)

	// Hours and open subtasks are one screen, to a lead who is not on the task.
	body := e.post(e.Admin, path+"/status", url.Values{"status": {"done"}}, 409).Body.String()
	has(t, body, "Subtasks still open", "Sand it", "Log and finish", `name="anyway" value="1"`,
		"Mira Member has not logged hours on this yet.", "only the time you spent")
	lacks(t, body, "Buy the paint")
	form := typed(sent(t, body, path+"/status"), "1", "Checked it", "2026-03-10")
	res := e.post(e.Admin, path+"/status", form, 409) // without the button, it still asks
	has(t, res.Body.String(), "Sand it", `value="Checked it"`)
	form.Set("anyway", "1")
	res = e.post(e.Admin, path+"/status", form, 303)
	if e.task(parent).Status != "done" {
		t.Fatal("not finished")
	}

	// Undo takes the status back and keeps the hours.
	undo := e.undo(e.Admin, res)
	if undo == nil {
		t.Fatal("no Undo")
	}
	e.post(e.Admin, path+"/set", undo, 303)
	if e.task(parent).Status != "todo" || e.logged(parent) == "" {
		t.Errorf("after undo: %s %q", e.task(parent).Status, e.logged(parent))
	}

	// A task with no owner says so.
	nobody := e.add(e.Admin, store.NewTask{Title: "Unclaimed", Assignees: []int64{}})
	has(t, e.post(e.Admin, "/tasks/"+id64(nobody)+"/status", url.Values{"status": {"done"}}, 409).Body.String(),
		"This task has no owner")

	// Someone who cannot see a task learns nothing about it.
	e.page(e.Other, path+"/finish", http.StatusNotFound)
	e.post(e.Other, path+"/status", typed(url.Values{"status": {"done"}}, "1", "x", ""), http.StatusNotFound)
}

func TestFinishOnALockedDay(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Paint the gate"})
	path := "/tasks/" + id64(id)
	day := func(status string) {
		e.exec(`DELETE FROM diary_days`)
		e.exec(`INSERT INTO diary_days (user_id, day, status) VALUES (?,'2026-03-10',?)`, e.Member.ID, status)
	}

	day(store.DaySubmitted)
	form := e.editForm(id)
	form.Set("status", "done")
	form.Set("title", "Paint the main gate")
	body := e.post(e.Member, path, form, 409).Body.String()
	has(t, body, "is submitted", `action="/hours/reopen"`, `name="day" value="2026-03-10"`)

	body = e.post(e.Member, path, typed(sent(t, body, path), "2", "Two coats", "2026-03-10"), 400).Body.String()
	has(t, body, "is submitted", `value="Two coats"`)
	lacks(t, body, "That day is submitted") // the notice says it once
	if e.task(id).Status != "todo" || e.logged(id) != "" {
		t.Fatal("changed a locked day")
	}

	// Reopening returns to the screen with everything as it was.
	m := regexp.MustCompile(`name="next" value="(` + path + `/finish\?[^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no way back after reopening")
	}
	back := html.UnescapeString(m[1])
	day(store.DayDraft)
	e.page(e.Member, back, 200)
	body = e.page(e.Member, back, 200) // and again on reload
	has(t, body, `value="2"`, `value="Two coats"`, `value="Paint the main gate"`)
	lacks(t, body, "/hours/reopen")
	e.post(e.Member, path, typed(sent(t, body, path), "2", "Two coats", "2026-03-10"), 303)
	if task := e.task(id); task.Status != "done" || task.Title != "Paint the main gate" {
		t.Errorf("%s %s", task.Status, task.Title)
	}
	// Once done there is nothing left to ask.
	if res := e.Get(e.Member, back); res.Code != 303 {
		t.Errorf("finish page of a done task: %d", res.Code)
	}

	other := e.add(e.Member, store.NewTask{Title: "Hang it"})
	day(store.DayApproved)
	body = e.post(e.Member, "/tasks/"+id64(other)+"/status", url.Values{"status": {"done"}}, 409).Body.String()
	has(t, body, "is approved", "A lead must send it back")
	lacks(t, body, "/hours/reopen")
}

func TestBulkFinishListsTasksWithoutHours(t *testing.T) {
	e := setup(t)
	a := e.add(e.Member, store.NewTask{Title: "Has hours"})
	b := e.add(e.Member, store.NewTask{Title: "No hours"})
	c := e.add(e.Member, store.NewTask{Title: "Nor this"})
	e.add(e.Member, store.NewTask{Title: "Open child", ParentID: a})
	e.LogHour(e.Member, a)
	for _, anyway := range []string{"", "1"} {
		body := e.post(e.Member, "/tasks/bulk", url.Values{
			"ids": {id64(a), id64(b), id64(c)}, "status": {"done"}, "anyway": {anyway}, "next": {"/tasks"},
		}, 409).Body.String()
		has(t, body, "nothing was changed: UP-2, UP-3.", `href="/tasks/2/finish?next=%2ftasks"`, `href="/tasks/3/finish?next=%2ftasks"`)
		lacks(t, body, "Finish anyway")
		for _, id := range []int64{a, b, c} {
			if e.task(id).Status != "todo" {
				t.Fatalf("task %d changed", id)
			}
		}
	}
}

func TestNewTaskAndLogTimeForms(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Paint the gate"})
	lacks(t, e.page(e.Member, "/tasks/new", 200), `value="done"`)
	has(t, e.page(e.Member, "/tasks/new?parent="+id64(id), 200), `value="done"`)
	body := e.post(e.Member, "/tasks", url.Values{"title": {"Already painted"}, "status": {"done"}}, 400).Body.String()
	has(t, body, "Add it first, then finish it", `value="todo" selected`)

	const note = `name="note" required`
	has(t, e.page(e.Member, "/tasks/"+id64(id), 200), note)
	has(t, e.page(e.Member, "/tasks/"+id64(id)+"?panel=1", 200), note)
}
