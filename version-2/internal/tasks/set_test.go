package tasks

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/store"
)

// undo reads what the message's Undo button would send, or nil.
func (e env) undo(u *core.User, res *httptest.ResponseRecorder) url.Values {
	e.t.Helper()
	r := e.Request(u, http.MethodGet, "/tasks", nil)
	for _, c := range res.Result().Cookies() {
		r.AddCookie(c)
	}
	page := e.Serve(r).Body.String()
	_, message, ok := strings.Cut(page, "<div data-undo ")
	if !ok {
		return nil
	}
	message, _, _ = strings.Cut(message, "</form>")
	v := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`).FindAllStringSubmatch(message, -1) {
		v.Set(m[1], html.UnescapeString(m[2]))
	}
	return v
}

func set(field, value string) url.Values {
	return url.Values{"field": {field}, "value": {value}, "next": {"/tasks?tab=all&q=a+b"}}
}

func TestSetFromAListAndUndo(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Order chairs", Priority: 3, DueDate: "2026-03-12"})
	path := "/tasks/" + id64(id) + "/set"
	state := func() string {
		t.Helper()
		task := e.task(id)
		owners := ""
		for _, p := range task.Assignees {
			owners += p.Name
		}
		picked, err := e.s.Picked(t.Context(), e.Member, id)
		if err != nil {
			t.Fatal(err)
		}
		today := "no"
		if picked {
			today = "yes"
		}
		return strings.Join([]string{task.Status, id64(int64(task.Priority)), task.DueDate, owners, today}, "|")
	}
	e.LogHour(e.Member, id)
	const start = "todo|3|2026-03-12|Mira Member|no"
	if got := state(); got != start {
		t.Fatal(got)
	}
	for _, c := range []struct{ field, value, after, says string }{
		{"status", "doing", "doing|3|2026-03-12|Mira Member|no", "UP-1 is now In Progress."},
		{"status", "done", "done|3|2026-03-12|Mira Member|no", "UP-1 is now Done."},
		{"priority", "1", "todo|1|2026-03-12|Mira Member|no", "UP-1 is now P1 Urgent."},
		{"priority", "0", "todo|0|2026-03-12|Mira Member|no", "UP-1 has no priority now."},
		{"due", "2026-03-20", "todo|3|2026-03-20|Mira Member|no", "UP-1 is now due 20 Mar."},
		{"due", "", "todo|3||Mira Member|no", "UP-1 has no due date now."},
		{"assignee", id64(e.Other.ID), "todo|3|2026-03-12|Omar Other|no", "UP-1 is now for Omar Other."},
		{"assignee", "", "todo|3|2026-03-12||no", "UP-1 has no owner now."},
		{"today", "1", "todo|3|2026-03-12|Mira Member|yes", "UP-1 is in your week."},
	} {
		res := e.post(e.Member, path, set(c.field, c.value), 303)
		if got := res.Header().Get("Location"); got != "/tasks?tab=all&q=a+b" {
			t.Errorf("%s: back to %q", c.field, got)
		}
		if got := state(); got != c.after {
			t.Errorf("%s=%s: %s", c.field, c.value, got)
		}
		if got := flash(res); !strings.HasPrefix(got, "ok\t") || !strings.HasSuffix(got, "\n"+c.says) {
			t.Errorf("%s=%s: flash %q", c.field, c.value, got)
		}
		undo := e.undo(e.Member, res)
		if undo == nil {
			t.Fatalf("%s=%s: no Undo", c.field, c.value)
		}
		e.post(e.Member, path, undo, 303)
		if got := state(); got != start {
			t.Errorf("undo %s=%s: %s", c.field, c.value, got)
		}
	}
	e.post(e.Member, path, set("today", "1"), 303)
	res := e.post(e.Member, path, set("today", "0"), 303)
	e.post(e.Member, path, e.undo(e.Member, res), 303)
	if got := state(); !strings.HasSuffix(got, "|yes") {
		t.Errorf("undo of taking it off: %s", got)
	}

	// Nothing changed: nothing to say or to undo.
	if res := e.post(e.Member, path, set("priority", "3"), 303); flash(res) != "" {
		t.Errorf("unchanged: %q", flash(res))
	}
	// Refusals change nothing and say why.
	before := state()
	for field, value := range map[string]string{
		"status": "lost", "priority": "9", "due": "friday", "assignee": "999", "today": "maybe", "unknown": "x", "": "",
		"title": "   ", "project": "999",
	} {
		res := e.post(e.Member, path, set(field, value), 303)
		if got := flash(res); !strings.HasPrefix(got, "error\n") {
			t.Errorf("%s=%s: flash %q", field, value, got)
		}
	}
	e.post(e.Member, path, set("assignee", "nobody"), 303)
	if got := state(); got != before {
		t.Errorf("refused, yet %s", got)
	}

	// next is a local path only; without one, the task.
	for next, want := range map[string]string{"": "/tasks/" + id64(id), "https://evil.example/": "/", "//evil.example": "/"} {
		res := e.post(e.Member, path, url.Values{"field": {"priority"}, "value": {"2"}, "next": {next}}, 303)
		if got := res.Header().Get("Location"); got != want {
			t.Errorf("next %q: %q", next, got)
		}
		e.post(e.Member, path, set("priority", "3"), 303)
	}
}

func TestSetKeepsSeveralOwnersAndVisibility(t *testing.T) {
	e := setup(t)
	shared := e.add(e.Member, store.NewTask{Title: "Both of us", Assignees: []int64{e.Member.ID, e.Other.ID}})
	res := e.post(e.Member, "/tasks/1/set", set("assignee", id64(e.Admin.ID)), 303)
	if got := flash(res); !strings.Contains(got, "several owners") || len(e.task(shared).Assignees) != 2 {
		t.Errorf("several owners: %q %v", got, e.task(shared).Assignees)
	}

	private := e.add(e.Other, store.NewTask{Title: "Not yours"})
	path := "/tasks/" + id64(private) + "/set"
	for _, field := range []string{"status", "priority", "due", "assignee", "today"} {
		e.post(e.Member, path, set(field, "1"), http.StatusNotFound)
	}
	e.post(e.Member, "/tasks/999/set", set("status", "done"), http.StatusNotFound)
	e.post(nil, path, set("status", "done"), http.StatusSeeOther)
	cross := e.Request(e.Other, http.MethodPost, path, strings.NewReader(set("status", "done").Encode()))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Origin", "https://evil.example")
	if got := e.Serve(cross).Code; got != http.StatusForbidden {
		t.Errorf("cross-site: %d", got)
	}
	if got := e.Get(e.Other, path+"?field=status&value=done").Code; got == http.StatusSeeOther || got == http.StatusOK {
		t.Errorf("GET: %d", got)
	}
	if e.task(private).Status != "todo" || e.count("day_plan") != 0 {
		t.Error("a refused request changed something")
	}

}

// Handing on a task someone else made takes it off your list for good, so it
// asks first.
func TestHandingOnAsksFirst(t *testing.T) {
	e := setup(t)
	for owner, says := range map[string]string{id64(e.Other.ID): "and go to Omar Other", "0": "Remove me"} {
		id := e.add(e.Admin, store.NewTask{Title: "Passed around", Assignees: []int64{e.Member.ID}})
		path := "/tasks/" + id64(id) + "/set"
		form := url.Values{"field": {"assignee"}, "value": {owner}}
		body := e.post(e.Member, path, form, http.StatusConflict).Body.String()
		has(t, body, "will leave your list", says, `action="`+path+`"`, ">Cancel</a>",
			`name="field" value="assignee"`, `name="value" value="`+owner+`"`)
		if !e.task(id).AssignedTo(e.Member.ID) {
			t.Fatal("changed before asking")
		}
		form.Set("anyway", "1")
		res := e.post(e.Member, path, form, 303)
		if res.Header().Get("Location") != "/tasks" || !strings.Contains(flash(res), "no longer on your list") {
			t.Errorf("handed on: %q %q", res.Header().Get("Location"), flash(res))
		}
		if e.task(id).AssignedTo(e.Member.ID) {
			t.Error("not handed on")
		}
	}

	// Nothing is asked when the task stays in sight, or the change is refused.
	own := e.add(e.Member, store.NewTask{Title: "My own"})
	e.post(e.Member, "/tasks/"+id64(own)+"/set", set("assignee", id64(e.Other.ID)), 303)
	parent := e.add(e.Member, store.NewTask{Title: "My parent"})
	sub := e.add(e.Admin, store.NewTask{Title: "Under it", ParentID: parent, Assignees: []int64{e.Member.ID}})
	e.post(e.Member, "/tasks/"+id64(sub)+"/set", set("assignee", id64(e.Other.ID)), 303)
	theirs := e.add(e.Admin, store.NewTask{Title: "Theirs", Assignees: []int64{e.Member.ID}})
	res := e.post(e.Member, "/tasks/"+id64(theirs)+"/set", set("assignee", "999"), 303)
	if got := flash(res); !strings.HasPrefix(got, "error\n") {
		t.Errorf("nobody by that id: %q", got)
	}
}

func TestStaleUndoLeavesNewerChanges(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Order chairs", Priority: 3, DueDate: "2026-03-12"})
	path := "/tasks/" + id64(id) + "/set"
	for _, c := range []struct{ field, mine, newer string }{
		{"status", "review", "doing"},
		{"priority", "1", "2"},
		{"due", "2026-05-01", "2026-06-01"},
		{"due", "", "2026-06-02"},
		{"assignee", id64(e.Admin.ID), id64(e.Other.ID)},
		{"assignee", "", id64(e.Admin.ID)},
	} {
		e.exec(`DELETE FROM task_assignees WHERE task_id = ?`, id)
		e.exec(`INSERT INTO task_assignees (task_id, user_id) VALUES (?,?)`, id, e.Member.ID)
		undo := e.undo(e.Member, e.post(e.Member, path, set(c.field, c.mine), 303))
		e.post(e.Admin, path, set(c.field, c.newer), 303)
		before := e.task(id)
		// The person who pressed it may no longer see the task; an admin's Undo
		// form holding the same values is refused alike.
		res := e.post(e.Admin, path, undo, 303)
		if got := flash(res); got != "error\nSomeone changed this since, so it was not undone." {
			t.Errorf("%s: flash %q", c.field, got)
		}
		after := e.task(id)
		if after.Status != before.Status || after.Priority != before.Priority || after.DueDate != before.DueDate ||
			len(after.Assignees) != 1 || after.Assignees[0] != before.Assignees[0] {
			t.Errorf("%s: a stale Undo changed %+v into %+v", c.field, before, after)
		}
	}
}

func TestUndoOfReopenKeepsTheCompletionTime(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Send the minutes", DueDate: "2026-03-01"})
	path := "/tasks/" + id64(id) + "/set"
	const at = "2026-02-27T06:00:00Z"
	for _, finished := range []string{"done", "archived"} {
		e.exec(`UPDATE tasks SET status = ?, completed_at = ? WHERE id = ?`, finished, at, id)
		undo := e.undo(e.Member, e.post(e.Member, path, set("status", "todo"), 303))
		if got := e.task(id).CompletedAt; got != "" {
			t.Fatalf("reopened, yet finished at %s", got)
		}
		e.post(e.Member, path, undo, 303)
		if task := e.task(id); task.Status != finished || task.CompletedAt != at || task.Delivery != "On time" {
			t.Errorf("undo of reopening %s: %s %s %s", finished, task.Status, task.CompletedAt, task.Delivery)
		}
	}

	// Once the task has moved on, finishing it is finishing it now.
	e.LogHour(e.Member, id)
	e.post(e.Member, path, set("status", "todo"), 303)
	e.post(e.Member, path, set("status", "doing"), 303)
	e.post(e.Member, path, set("status", "done"), 303)
	if got := e.task(id).CompletedAt; got != core.Stamp(now) {
		t.Errorf("finished again at %s", got)
	}
	// And so is pressing done, rather than Undo, straight after a reopen.
	e.exec(`UPDATE tasks SET completed_at = ? WHERE id = ?`, at, id)
	e.post(e.Member, path, set("status", "todo"), 303)
	e.post(e.Member, path, set("status", "done"), 303)
	if got := e.task(id).CompletedAt; got != core.Stamp(now) {
		t.Errorf("ticked again at %s", got)
	}
}

func TestDoneAsksFirstWhileSubtasksAreOpen(t *testing.T) {
	e := setup(t)
	parent := e.add(e.Member, store.NewTask{Title: "Paint the gate"})
	child := e.add(e.Member, store.NewTask{Title: "Buy the paint", ParentID: parent})
	e.LogHour(e.Member, parent) // with hours, only the open subtask is left to ask about
	path := "/tasks/" + id64(parent)
	status := func() string { return e.task(parent).Status }

	tries := map[string]url.Values{
		path + "/status": {"status": {"done"}, "next": {"/board"}},
		path + "/set":    set("status", "done"),
		path: func() url.Values {
			v := e.editForm(parent)
			v.Set("status", "done")
			v.Set("title", "Paint the main gate")
			v.Set("body", "Two coats\r\nthen \"dry\"")
			return v
		}(),
	}
	for to, form := range tries {
		body := e.post(e.Member, to, form, http.StatusConflict).Body.String()
		has(t, body, "Subtasks still", "has 1 open subtask.", "Buy the paint", "Finish anyway", `action="`+to+`"`, ">Cancel</a>")
		if task := e.task(parent); task.Status != "todo" || task.Title != "Paint the gate" {
			t.Fatalf("%s changed the task before asking: %s %s", to, task.Status, task.Title)
		}

		// "Finish anyway" sends what was sent, plus anyway=1.
		_, confirm, ok := strings.Cut(body, `<form class="row" method="post" action="`+to+`">`)
		if !ok {
			t.Fatalf("%s: no confirm form", to)
		}
		confirm, _, _ = strings.Cut(confirm, "</form>")
		again := url.Values{"anyway": {"1"}}
		for _, m := range regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`).FindAllStringSubmatch(confirm, -1) {
			again.Add(m[1], html.UnescapeString(m[2]))
		}
		e.post(e.Member, to, again, 303)
		if got := status(); got != "done" {
			t.Fatalf("%s finish anyway: %s", to, got)
		}
		if to == path {
			task := e.task(parent)
			if task.Title != "Paint the main gate" || task.Body != "Two coats\nthen \"dry\"" {
				t.Errorf("the other changes were lost: %q %q", task.Title, task.Body)
			}
		}
		e.post(e.Member, path+"/status", url.Values{"status": {"todo"}}, 303)
		e.exec(`UPDATE tasks SET title = 'Paint the gate' WHERE id = ?`, parent)
	}

	// Other statuses do not ask; neither does a task with nothing open.
	e.post(e.Member, path+"/status", url.Values{"status": {"review"}}, 303)
	e.post(e.Member, "/tasks/"+id64(child)+"/status", url.Values{"status": {"done"}}, 303)
	res := e.post(e.Member, path+"/set", set("status", "done"), 303)
	// Undo of reopening puts "done" back without asking again.
	e.post(e.Member, "/tasks/"+id64(child)+"/status", url.Values{"status": {"todo"}}, 303)
	res = e.post(e.Member, path+"/set", set("status", "todo"), 303)
	e.post(e.Member, path+"/set", e.undo(e.Member, res), 303)
	if got := status(); got != "done" {
		t.Errorf("undo of reopen: %s", got)
	}
	// Someone who cannot see the task is not told about its subtasks.
	e.post(e.Other, path+"/status", url.Values{"status": {"done"}}, http.StatusNotFound)
}

func TestTeamManagerLeadsTheTaskViews(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	id := e.add(e.Member, store.NewTask{Title: "members-own-job"})
	e.add(e.Member, store.NewTask{Title: "nobodys-job", Assignees: []int64{}})
	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,'2026-03-09',90,'members-note','2026-03-09T06:00:00Z')`,
		e.Member.ID, id)

	has(t, e.page(lead, "/tasks?tab=unowned", 200), "nobodys-job")
	has(t, e.page(lead, "/tasks?person="+id64(e.Member.ID)+"&tab=all", 200), "members-own-job", `value="`+id64(e.Member.ID)+`" selected>Mira Member`)
	has(t, e.page(lead, "/board", 200), `aria-label="Person"`, "members-own-job")
	page := e.page(lead, "/tasks/"+id64(id), 200)
	has(t, page, "members-note", "Mira Member", `>Hours</h2>`, "1h 30m")
	lacks(t, page, "Delete task")
	e.post(lead, "/tasks/"+id64(id)+"/delete", nil, http.StatusForbidden)
	e.post(lead, "/tasks/"+id64(id)+"/set", set("assignee", id64(e.Other.ID)), 303)
	if got := e.task(id).Assignees; len(got) != 1 || got[0].ID != e.Other.ID {
		t.Errorf("a lead assigns: %v", got)
	}

	// A member still sees only their own.
	e.page(e.Other, "/tasks?tab=unowned", http.StatusForbidden)
	lacks(t, e.page(e.Other, "/tasks?tab=all", 200), "nobodys-job")
	lacks(t, e.page(e.Other, "/board", 200), `aria-label="Person"`, "nobodys-job")
}
