package tasks

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

// A Tuesday.
var now = time.Date(2026, 3, 10, 6, 0, 0, 0, time.UTC)

type env struct {
	*coretest.Env
	t *testing.T
	s *store.Store
}

func setup(t *testing.T) env {
	t.Helper()
	e := coretest.New(t)
	e.SetNow(now)
	Register(e.App)
	return env{e, t, store.New(e.App)}
}

func (e env) add(u *core.User, n store.NewTask) int64 {
	e.t.Helper()
	id, err := e.s.Create(context.Background(), u, n)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e env) task(id int64) store.Task {
	e.t.Helper()
	task, err := e.s.Get(context.Background(), e.Admin, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return task
}

func (e env) count(table string) (n int) {
	e.t.Helper()
	if err := e.RDB.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.DB.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) page(u *core.User, path string, status int) string {
	e.t.Helper()
	res := e.Get(u, path)
	if res.Code != status {
		e.t.Fatalf("GET %s as %s: %d, want %d\n%s", path, u.Name, res.Code, status, res.Body)
	}
	return res.Body.String()
}

func (e env) post(u *core.User, path string, form url.Values, status int) *httptest.ResponseRecorder {
	e.t.Helper()
	res := e.Post(u, path, form)
	if res.Code != status {
		e.t.Fatalf("POST %s as %s: %d, want %d\n%s", path, u.Name, res.Code, status, res.Body)
	}
	return res
}

func flash(res *httptest.ResponseRecorder) string {
	for _, c := range res.Result().Cookies() {
		if c.Name == "__Host-updesk_flash" {
			raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
			return string(raw)
		}
	}
	return ""
}

func has(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

func lacks(t *testing.T, body string, not ...string) {
	t.Helper()
	for _, n := range not {
		if strings.Contains(body, n) {
			t.Errorf("page must not contain %q", n)
		}
	}
}

func id64(id int64) string { return strconv.FormatInt(id, 10) }

// editForm is the task page's form as a browser would send it, untouched.
func (e env) editForm(id int64) url.Values {
	e.t.Helper()
	task := e.task(id)
	was, form := originalOf(task), formOf(task)
	v := url.Values{
		"title": {form.Title}, "status": {form.Status}, "due": {form.Due}, "priority": {strconv.Itoa(form.Priority)},
		"project": {id64(form.ProjectID)}, "body": {strings.ReplaceAll(form.Body, "\n", "\r\n")},
		"was_title": {was.Title}, "was_status": {was.Status}, "was_due": {was.Due},
		"was_priority": {strconv.Itoa(was.Priority)}, "was_project": {id64(was.ProjectID)},
		"was_body": {was.Body}, "was_assignees": {was.Assignees},
	}
	for _, a := range form.Assignees {
		v.Add("assignee", id64(a))
	}
	return v
}

func TestPagesRender(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Order banners", DueDate: "2026-03-05", Priority: 1})
	e.add(e.Member, store.NewTask{Title: "Proof the flyer", ParentID: id, DueDate: "2026-03-12"})
	shipped := e.add(e.Member, store.NewTask{Title: "Send invoice", DueDate: "2026-03-09"})
	e.Finish(shipped)
	e.add(e.Admin, store.NewTask{Title: "Unclaimed thing", Assignees: []int64{}})

	for _, u := range []*core.User{e.Admin, e.Member} {
		for _, path := range []string{
			"/tasks", "/tasks?tab=focus", "/tasks?tab=mine", "/tasks?tab=upcoming", "/tasks?tab=slipping",
			"/tasks?tab=shipped", "/tasks?tab=all", "/tasks?tab=upcoming&day=2026-03-12", "/tasks?q=banners",
			"/tasks?tab=upcoming&month=2026-02&q=UP-1&project=0", "/tasks?tab=all&status=done&page=3",
			"/board", "/board?project=99", "/tasks/new", "/tasks/new?parent=" + id64(id), "/tasks/" + id64(id),
		} {
			e.page(u, path, http.StatusOK)
		}
	}
	has(t, e.page(e.Member, "/tasks?tab=slipping", 200), "Order banners", "5 days late", "/static/tasks/tasks.js?v=")
	has(t, e.page(e.Member, "/tasks?tab=shipped", 200), "Send invoice", "1 day late")
	has(t, e.page(e.Admin, "/tasks?tab=unowned", 200), "Unclaimed thing", "No owner")
	has(t, e.page(e.Member, "/tasks/"+id64(id), 200), "Proof the flyer", "0 of 1 done", "## Done looks like", `action="/hours"`, `name="task_id" value="1"`)
	e.page(e.Member, "/tasks?tab=unowned", http.StatusForbidden)
	lacks(t, e.page(e.Member, "/tasks", 200), "tab=unowned")

	for _, bad := range []string{"/tasks?tab=nope", "/tasks?tab=all&status=nope", "/tasks?tab=upcoming&month=soon", "/tasks?tab=upcoming&day=soon"} {
		e.page(e.Member, bad, http.StatusBadRequest)
	}
	for _, missing := range []string{"/tasks/999", "/tasks/abc", "/tasks/-1", "/tasks/new?parent=999"} {
		e.page(e.Member, missing, http.StatusNotFound)
	}
	if res := e.Get(nil, "/tasks"); res.Code != http.StatusSeeOther || !strings.HasPrefix(res.Header().Get("Location"), "/login") {
		t.Errorf("signed out: %d %s", res.Code, res.Header().Get("Location"))
	}
	for _, f := range []string{"/static/tasks/tasks.js", "/static/tasks/tasks.css"} {
		if res := e.Get(nil, f); res.Code != 200 {
			t.Errorf("%s: %d", f, res.Code)
		}
	}
}

func TestOthersTasksStayHidden(t *testing.T) {
	e := setup(t)
	secret := e.add(e.Other, store.NewTask{Title: "Zebra plan", DueDate: "2026-03-11", Body: "Zebra details"})
	path := "/tasks/" + id64(secret)

	for _, p := range []string{
		"/tasks", "/tasks?tab=all", "/tasks?tab=all&q=zebra", "/tasks?tab=all&q=UP-1", "/tasks?tab=upcoming",
		"/tasks?tab=upcoming&q=zebra", "/tasks?tab=upcoming&day=2026-03-11", "/board",
		// A member cannot widen what they see by asking for a person.
		"/board?person=" + id64(e.Other.ID), "/tasks?tab=all&person=" + id64(e.Other.ID),
	} {
		lacks(t, e.page(e.Member, p, 200), "Zebra plan")
	}
	has(t, e.page(e.Admin, "/tasks?tab=upcoming", 200), "Zebra plan")
	e.page(e.Member, path, http.StatusNotFound)
	e.page(e.Member, "/tasks/new?parent="+id64(secret), http.StatusNotFound)

	before := e.task(secret)
	forged := e.editForm(secret)
	forged.Set("title", "Taken over")
	e.post(e.Member, path, forged, http.StatusNotFound)
	e.post(e.Member, path+"/status", url.Values{"status": {"done"}}, http.StatusNotFound)
	e.post(e.Member, path+"/comments", url.Values{"body": {"hello"}}, http.StatusNotFound)
	e.post(e.Member, path+"/subtasks", url.Values{"text": {"sneak"}}, http.StatusNotFound)
	e.post(e.Member, "/tasks", url.Values{"title": {"sneak"}, "status": {"todo"}, "parent": {id64(secret)}}, http.StatusNotFound)
	e.post(e.Member, path+"/delete", nil, http.StatusForbidden)
	if after := e.task(secret); after.Title != before.Title || after.Status != before.Status || e.count("tasks") != 1 || e.count("comments") != 0 {
		t.Errorf("hidden task changed: %+v", after)
	}

	// Someone on a subtask only sees the parent as text, never as a link.
	sub := e.add(e.Other, store.NewTask{Title: "Count stripes", ParentID: secret, Assignees: []int64{e.Member.ID}})
	body := e.page(e.Member, "/tasks/"+id64(sub), 200)
	has(t, body, "UP-1 Zebra plan")
	lacks(t, body, `href="`+path+`"`, "Zebra details")
	has(t, e.page(e.Member, "/board", 200), "UP-1 Zebra plan")
	lacks(t, e.page(e.Member, "/board", 200), `href="`+path+`"`)
}

func TestQuickAdd(t *testing.T) {
	e := setup(t)
	e.AddProject("School Site")
	r := e.Request(e.Member, "POST", "/tasks/quick",
		strings.NewReader(url.Values{"text": {"Call the printer tomorrow p1 @omar #school-site"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", coretest.BaseURL+"/board?project=1")
	res := e.Serve(r)
	if res.Code != 303 || res.Header().Get("Location") != "/board?project=1" {
		t.Fatalf("quick add: %d %q", res.Code, res.Header().Get("Location"))
	}
	task := e.task(1)
	if task.Title != "Call the printer" || task.DueDate != "2026-03-11" || task.Priority != 1 ||
		task.ProjectName != "School Site" || len(task.Assignees) != 1 || task.Assignees[0].ID != e.Other.ID || task.CreatedBy != e.Member.ID {
		t.Errorf("saved %+v", task)
	}
	has(t, flash(res), "Added UP-1", "11 Mar", "Omar Other")

	// Another site's address is never followed.
	r = e.Request(e.Member, "POST", "/tasks/quick", strings.NewReader("text=Water+plants"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", "https://evil.example.net/x")
	res = e.Serve(r)
	if res.Code != 303 || res.Header().Get("Location") != "/tasks/2" {
		t.Errorf("foreign referer: %d %q", res.Code, res.Header().Get("Location"))
	}
	if task := e.task(2); task.DueDate != "" || task.Priority != 0 || !task.AssignedTo(e.Member.ID) {
		t.Errorf("nothing may be invented: %+v", task)
	}

	// Unmatched words are reported, and nothing is saved until they are sorted.
	for text, message := range map[string]string{
		"Fix gate @nobody friday": "Nobody on the team matches @nobody.",
		"Fix gate #garden":        "There is no project #garden.",
		"tomorrow p1":             "Give the task a title.",
		"   ":                     "Give the task a title.",
	} {
		body := e.post(e.Member, "/tasks/quick", url.Values{"text": {text}}, http.StatusBadRequest).Body.String()
		has(t, body, message, `action="/tasks"`)
	}
	body := e.post(e.Member, "/tasks/quick", url.Values{"text": {"Fix gate @nobody friday"}}, 400).Body.String()
	has(t, body, `value="Fix gate"`, `value="2026-03-13"`)
	if n := e.count("tasks"); n != 2 {
		t.Errorf("%d tasks", n)
	}

	preview := e.page(e.Member, "/tasks/preview?text="+url.QueryEscape("Pay rent next fri p2 @asha #school-site"), 200)
	has(t, preview, "Pay rent", "Fri 20 Mar", "P2 High", "Asha Admin", "School Site")
	lacks(t, preview, "<html", "For you")
	has(t, e.page(e.Member, "/tasks/preview?text=%3Cb%3Ehi+%40zz", 200), "&lt;b&gt;hi", "Nobody on the team matches @zz.")
	if got := e.page(e.Member, "/tasks/preview?text=", 200); got != "" {
		t.Errorf("empty preview: %q", got)
	}
	if n := e.count("tasks"); n != 2 {
		t.Errorf("preview saved something")
	}
}

func TestFullForm(t *testing.T) {
	e := setup(t)
	res := e.post(e.Member, "/tasks", url.Values{
		"title": {"Plan sports day"}, "body": {"Line one\r\nLine two"}, "status": {"backlog"},
		"priority": {"0"}, "due": {""}, "project": {"0"},
	}, 303)
	if res.Header().Get("Location") != "/tasks/1" {
		t.Fatal(res.Header().Get("Location"))
	}
	// Nobody ticked means nobody, not the creator.
	if task := e.task(1); task.Status != "backlog" || len(task.Assignees) != 0 || task.Body != "Line one\nLine two" {
		t.Errorf("%+v", task)
	}
	body := e.post(e.Member, "/tasks", url.Values{"title": {"Keep me"}, "status": {"todo"}, "due": {"31/31"}}, 400).Body.String()
	has(t, body, "That is not a date", `value="Keep me"`)
	e.post(e.Member, "/tasks", url.Values{"title": {"x"}, "status": {"todo"}, "priority": {"high"}}, 400)
	if e.count("tasks") != 1 {
		t.Error("bad input was saved")
	}
}

func TestEditSavesOnlyWhatChanged(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.add(e.Member, store.NewTask{Title: "Draft menu", Body: "first\nsecond"})
	path := "/tasks/" + id64(id)

	stale := e.editForm(id) // a tab opened now
	if err := e.s.SetStatus(ctx, e.Admin, id, "doing"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Update(ctx, e.Admin, id, store.Patch{Body: new("theirs")}); err != nil {
		t.Fatal(err)
	}
	stale.Set("title", "Draft the menu")
	e.post(e.Member, path, stale, 303)
	if task := e.task(id); task.Title != "Draft the menu" || task.Status != "doing" || task.Body != "theirs" {
		t.Errorf("a stale tab undid someone's change: %+v", task)
	}

	// Both rewrite the description: nothing is saved, the typed text is kept.
	mine := e.editForm(id)
	if err := e.s.Update(ctx, e.Admin, id, store.Patch{Body: new("theirs again")}); err != nil {
		t.Fatal(err)
	}
	mine.Set("body", "my long rewrite")
	mine.Set("priority", "2")
	body := e.post(e.Member, path, mine, http.StatusConflict).Body.String()
	has(t, body, "my long rewrite", "theirs again", "Someone else changed the description")
	if task := e.task(id); task.Body != "theirs again" || task.Priority != 0 {
		t.Errorf("conflict was saved: %+v", task)
	}

	form := e.editForm(id)
	form.Set("title", "   ")
	form.Set("body", "kept words")
	body = e.post(e.Member, path, form, 400).Body.String()
	has(t, body, "Give the task a title.", "kept words")

	// Untouched form changes nothing, not even the time.
	before := e.task(id)
	e.SetNow(now.Add(time.Hour))
	e.post(e.Member, path, e.editForm(id), 303)
	if after := e.task(id); after.UpdatedAt != before.UpdatedAt {
		t.Errorf("an untouched form wrote: %s %s", before.UpdatedAt, after.UpdatedAt)
	}

	form = e.editForm(id)
	form.Del("assignee")
	form.Add("assignee", id64(e.Other.ID))
	form.Set("due", "2026-04-01")
	e.post(e.Member, path, form, 303)
	if task := e.task(id); task.DueDate != "2026-04-01" || len(task.Assignees) != 1 || task.Assignees[0].ID != e.Other.ID {
		t.Errorf("%+v", task)
	}
}

func TestLeavingATask(t *testing.T) {
	e := setup(t)
	id := e.add(e.Admin, store.NewTask{Title: "Hand over", Assignees: []int64{e.Member.ID}})
	form := e.editForm(id)
	form.Del("assignee")
	res := e.post(e.Member, "/tasks/"+id64(id), form, 303)
	if res.Header().Get("Location") != "/tasks" {
		t.Errorf("sent to %s, which they can no longer see", res.Header().Get("Location"))
	}
}

func TestStatusSubtasksAndComments(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Annual day"})
	path := "/tasks/" + id64(id)

	res := e.post(e.Member, path+"/subtasks", url.Values{"text": {"Book the hall friday p2"}}, 303)
	if res.Header().Get("Location") != path+"?add=1" { // no #fragment, so autofocus works
		t.Error(res.Header().Get("Location"))
	}
	sub := e.task(2)
	if sub.ParentID != id || sub.Title != "Book the hall" || sub.DueDate != "2026-03-13" || sub.Priority != 2 {
		t.Errorf("subtask %+v", sub)
	}
	has(t, e.page(e.Member, path+"?add=1", 200), "Book the hall", `aria-label="New subtask" autofocus`)
	body := e.post(e.Member, path+"/subtasks", url.Values{"text": {"Chairs @ghost"}}, 400).Body.String()
	has(t, body, `name="parent" value="1"`, "Nobody on the team matches @ghost.")
	e.post(e.Member, "/tasks/2/subtasks", url.Values{"text": {"too deep"}}, 400)

	res = e.post(e.Member, "/tasks/2/status", url.Values{"status": {"done"}, "next": {path + "#subtasks"}}, 303)
	if res.Header().Get("Location") != path+"#subtasks" || e.task(2).Status != "done" {
		t.Errorf("%s %s", res.Header().Get("Location"), e.task(2).Status)
	}
	has(t, e.page(e.Member, path, 200), "1 of 1 done", "width:100%")

	for _, next := range []string{"https://evil.example.net/", "//evil.example.net/", "/\\evil"} {
		res = e.post(e.Member, path+"/status", url.Values{"status": {"doing"}, "next": {next}}, 303)
		if res.Header().Get("Location") != "/" {
			t.Errorf("open redirect: %q goes to %q", next, res.Header().Get("Location"))
		}
	}
	res = e.post(e.Member, path+"/status", url.Values{"status": {"lost"}}, 303)
	has(t, flash(res), "error", "There is no such status.")

	e.post(e.Member, path+"/comments", url.Values{"body": {"see UP-2 <script>alert(1)</script>\r\nsecond line"}}, 303)
	body = e.page(e.Member, path, 200)
	has(t, body, `<a href="/tasks/2">UP-2</a>`, "second line", "Mira Member")
	lacks(t, body, "<script>alert")
	for range core.PageSize {
		if _, err := e.s.AddComment(context.Background(), e.Member, id, "more"); err != nil {
			t.Fatal(err)
		}
	}
	has(t, e.page(e.Member, path, 200), "Older comments")
	has(t, e.page(e.Member, path+"?comments=2", 200), "Newer comments", "second line")

	e.add(e.Member, store.NewTask{Title: `<img src=x onerror=alert(1)>`, DueDate: "2026-03-10"})
	for _, p := range []string{"/tasks", "/tasks?tab=upcoming", "/board", "/tasks/3"} {
		lacks(t, e.page(e.Member, p, 200), "<img src=x")
	}
}

func TestHoursDocsAndDelete(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Shared job", Assignees: []int64{e.Member.ID, e.Other.ID}})
	sub := e.add(e.Member, store.NewTask{Title: "Part", ParentID: id})
	path := "/tasks/" + id64(id)
	for _, x := range []struct {
		user *core.User
		task int64
		note string
		min  int
	}{{e.Member, id, "my sanding", 30}, {e.Other, id, "their painting", 90}, {e.Member, sub, "my sorting", 15}} {
		e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,'2026-03-09',?,?,?)`,
			x.user.ID, x.task, x.min, x.note, core.Stamp(now))
	}
	for i, title := range []string{"Paint guide", "Old guide"} {
		e.exec(`INSERT INTO docs (title, archived, created_by, updated_by, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
			title, i, e.Admin.ID, e.Admin.ID, core.Stamp(now), core.Stamp(now))
		e.exec(`INSERT INTO doc_tasks (doc_id, task_id) VALUES (?,?)`, i+1, id)
	}
	if _, err := e.s.AddLink(context.Background(), id, "pr", "https://github.com/example/repo/pull/1", "Fix paint"); err != nil {
		t.Fatal(err)
	}

	mine := e.page(e.Member, path, 200)
	has(t, mine, "my sanding", "my sorting", "45m", "Paint guide", `href="/docs/1"`, "Fix paint", "Your hours")
	lacks(t, mine, "their painting", "Old guide", "Delete task")
	all := e.page(e.Admin, path, 200)
	has(t, all, "their painting", "my sanding", "2h 15m", "Delete task")

	e.post(e.Member, path+"/delete", nil, 403)
	res := e.post(e.Admin, path+"/delete", nil, 303)
	has(t, flash(res), "error", "Hours are logged")
	if e.count("tasks") != 2 {
		t.Fatal("deleted with hours")
	}
	e.exec(`DELETE FROM time_entries`)
	res = e.post(e.Admin, path+"/delete", nil, 303)
	if res.Header().Get("Location") != "/tasks" || e.count("tasks") != 0 {
		t.Errorf("delete: %s, %d left", res.Header().Get("Location"), e.count("tasks"))
	}
	e.post(e.Admin, path+"/delete", nil, 404)
}

func TestCalendarCapsADay(t *testing.T) {
	e := setup(t)
	for i := range perCell + 3 {
		e.add(e.Member, store.NewTask{Title: "Errand " + strconv.Itoa(i), DueDate: "2026-03-18"})
	}
	// The grid runs from 23 February to 5 April.
	e.add(e.Member, store.NewTask{Title: "Edge of grid", DueDate: "2026-02-23"})
	e.add(e.Member, store.NewTask{Title: "Past the grid", DueDate: "2026-04-06"})
	body := e.page(e.Member, "/tasks?tab=upcoming", 200)
	has(t, body, "March 2026", "Errand 0", "+3 more", "day=2026-03-18", "Edge of grid", "7 due")
	lacks(t, body, "Errand 4", "Past the grid")
	has(t, e.page(e.Member, "/tasks?tab=upcoming&day=2026-03-18", 200), "Errand 6", "Wed 18 Mar")
}

func TestListsPage(t *testing.T) {
	e := setup(t)
	for i := range core.PageSize + 1 {
		e.add(e.Member, store.NewTask{Title: "Job " + strconv.Itoa(i)})
	}
	body := e.page(e.Member, "/tasks?tab=mine", 200)
	has(t, body, "page=2", "Job 0")
	lacks(t, body, ">Job 50<")
	has(t, e.page(e.Member, "/tasks?tab=mine&page=2", 200), ">Job 50<")
	has(t, e.page(e.Member, "/board", 200), "50+", "status=todo")
}

func TestLogTimeLinksToTheHoursFAQ(t *testing.T) {
	e := setup(t)
	id := e.add(e.Admin, store.NewTask{Title: "Edit the video"})
	path := "/tasks/" + strconv.FormatInt(id, 10)
	for _, at := range []string{path, path + "?panel=1"} {
		if strings.Contains(e.page(e.Admin, at, http.StatusOK), "How hours work") {
			t.Errorf("%s: a link with no page to open", at)
		}
	}
	e.exec(`INSERT INTO docs (title, body, created_by, updated_by, created_at, updated_at)
		VALUES ('FAQ: Logging hours', '', 1, 1, '', '')`)
	for _, at := range []string{path, path + "?panel=1"} {
		has(t, e.page(e.Admin, at, http.StatusOK), `href="/docs/1">How hours work</a>`)
	}
}
