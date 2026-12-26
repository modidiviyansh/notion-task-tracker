package projects

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

// A Tuesday in IST (2026-12-22).
var now = time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)

type env struct {
	*coretest.Env
	t    *testing.T
	s    *store.Store
	lead *core.User
}

func setup(t *testing.T) env {
	t.Helper()
	e := coretest.New(t)
	e.SetNow(now)
	Register(e.App)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	return env{e, t, store.New(e.App), lead}
}

func (e env) add(u *core.User, n store.NewTask) int64 {
	e.t.Helper()
	finish := n.Status == "done" && n.ParentID == 0
	if finish {
		n.Status = ""
	}
	id, err := e.s.Create(context.Background(), u, n)
	if err != nil {
		e.t.Fatal(err)
	}
	if finish {
		e.Finish(id)
	}
	return id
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
		e.t.Fatalf("GET %s as %v: status %d, want %d\n%s", path, u, res.Code, status, res.Body)
	}
	if status == http.StatusOK {
		checkHTML(e.t, path, res.Body.String())
	}
	return res.Body.String()
}

func (e env) post(u *core.User, path string, form url.Values, status int) *httptest.ResponseRecorder {
	e.t.Helper()
	res := e.Post(u, path, form)
	if res.Code != status {
		e.t.Fatalf("POST %s as %v: status %d, want %d\n%s", path, u, res.Code, status, res.Body)
	}
	return res
}

var (
	handlerRE = regexp.MustCompile(`<[a-zA-Z][^>]*\son[a-z]+\s*=`)
	scriptRE  = regexp.MustCompile(`<script\b[^>]*>`)
)

func checkHTML(t *testing.T, path, body string) {
	t.Helper()
	for _, bad := range []string{"<no value>", "ZgotmplZ", "%!", "&lt;no value&gt;", "javascript:"} {
		if strings.Contains(body, bad) {
			t.Errorf("%s contains %q", path, bad)
		}
	}
	if m := handlerRE.FindString(body); m != "" {
		t.Errorf("%s has inline handler: %s", path, m)
	}
	for _, s := range scriptRE.FindAllString(body, -1) {
		if !strings.Contains(s, ` src="/static/`) {
			t.Errorf("%s has inline script: %s", path, s)
		}
	}
	if !strings.Contains(body, `<a href="/tasks" aria-current="page">UpProjects</a>`) {
		t.Errorf("%s does not highlight UpProjects in topbar", path)
	}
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

func TestSignedOutRedirects(t *testing.T) {
	e := setup(t)
	for _, path := range []string{"/projects", "/projects/1", "/templates"} {
		res := e.Get(nil, path)
		if res.Code != http.StatusSeeOther || !strings.HasPrefix(res.Header().Get("Location"), "/login") {
			t.Errorf("signed out GET %s: %d %q", path, res.Code, res.Header().Get("Location"))
		}
	}
	for _, path := range []string{"/projects/1", "/templates", "/templates/1/use", "/templates/1/delete"} {
		res := e.Post(nil, path, url.Values{})
		if res.Code != http.StatusSeeOther || !strings.HasPrefix(res.Header().Get("Location"), "/login") {
			t.Errorf("signed out POST %s: %d %q", path, res.Code, res.Header().Get("Location"))
		}
	}
}

func TestProjectsListScopingAndProgress(t *testing.T) {
	e := setup(t)
	pSchool := e.AddProject("School App")
	pSecret := e.AddProject("Secret Ops")
	pEmpty := e.AddProject("Empty Project")
	e.exec(`UPDATE projects SET target_date = '2026-12-20' WHERE id = ?`, pSchool)

	mOpen := e.add(e.Member, store.NewTask{Title: "Reception screen", ProjectID: pSchool, DueDate: "2026-12-20", Priority: 1})
	mDone := e.add(e.Member, store.NewTask{Title: "Old form", ProjectID: pSchool, Status: "done"})
	e.add(e.Other, store.NewTask{Title: "Omar school task", ProjectID: pSchool, DueDate: "2026-12-19"})
	e.add(e.Other, store.NewTask{Title: "Omar secret task", ProjectID: pSecret})
	_ = mDone

	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?, ?, '2026-12-22', 90, ?)`,
		e.Member.ID, mOpen, core.Stamp(now))

	// Member sees only School App, scoped to her 2 tasks (50% done, 1 open, 1 late, 1h 30m).
	mBody := e.page(e.Member, "/projects", http.StatusOK)
	has(t, mBody, "School App", "50% done", "1 open", "1 late", "Reception screen", "1h 30m", "/static/projects/projects.css")
	lacks(t, mBody, "Secret Ops", "Empty Project", "Omar school task", "Omar secret task")

	// Lead sees all 3 projects, including Empty Project, and Omar's tasks.
	lBody := e.page(e.lead, "/projects", http.StatusOK)
	has(t, lBody, "School App", "Secret Ops", "Empty Project", "Omar school task", "Omar secret task", "33% done", "2 open", "2 late")
	_ = pEmpty
}

func TestProjectPageSummaryGroupingAndPermissions(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("School Website")
	otherProj := e.AddProject("Board Only")
	e.exec(`UPDATE projects SET description = 'Main **school** portal', target_date = '2026-12-30' WHERE id = ?`, proj)

	tLate := e.add(e.Member, store.NewTask{Title: "Fix gate", ProjectID: proj, DueDate: "2026-12-20", Priority: 1})
	tToday := e.add(e.Member, store.NewTask{Title: "Call parents", ProjectID: proj, DueDate: "2026-12-22"})
	tWeek := e.add(e.Member, store.NewTask{Title: "Post notice", ProjectID: proj, DueDate: "2026-12-25"})
	tLater := e.add(e.Member, store.NewTask{Title: "Annual plan", ProjectID: proj, DueDate: "2027-01-15"})
	tNoDate := e.add(e.Member, store.NewTask{Title: "Clean assets", ProjectID: proj})
	tDone := e.add(e.Member, store.NewTask{Title: "Setup DNS", ProjectID: proj, Status: "done"})
	tOther := e.add(e.Other, store.NewTask{Title: "Private audit", ProjectID: proj, DueDate: "2026-12-22"})
	e.add(e.Other, store.NewTask{Title: "Hidden board work", ProjectID: otherProj})
	_, _, _, _, _ = tToday, tWeek, tLater, tNoDate, tDone

	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?, ?, '2026-12-22', 45, ?), (?, ?, '2026-12-22', 120, ?)`,
		e.Member.ID, tLate, core.Stamp(now), e.Other.ID, tOther, core.Stamp(now))
	e.exec(`INSERT INTO docs (id, title, body, created_by, updated_by, created_at, updated_at) VALUES
		(1, 'Portal Plan', 'See UP-1', ?1, ?1, ?2, ?2),
		(2, 'Audit Doc', 'See UP-7', ?1, ?1, ?2, ?2)`, e.Admin.ID, core.Stamp(now))
	e.exec(`INSERT INTO doc_tasks (doc_id, task_id) VALUES (1, ?), (2, ?)`, tLate, tOther)

	// Member sees her tasks grouped by due date, recently finished, her hours, and Portal Plan only.
	mBody := e.page(e.Member, "/projects/"+id64(proj), http.StatusOK)
	has(t, mBody,
		"School Website", "<strong>school</strong>", "30 Dec",
		"Late", "Fix gate", "2 days late",
		"Today", "Call parents",
		"Next 7 days", "Post notice",
		"Later", "Annual plan",
		"No date", "Clean assets",
		"Recently finished", "Setup DNS",
		"Portal Plan", "45m",
	)
	lacks(t, mBody, "Private audit", "Audit Doc", "2h 45m", "Edit details")

	// Member with NO visible task in a project gets 404 Not Found.
	e.page(e.Member, "/projects/"+id64(otherProj), http.StatusNotFound)
	e.page(e.Member, "/projects/9999", http.StatusNotFound)
	e.page(e.Member, "/projects/abc", http.StatusNotFound)

	// Lead sees all tasks, total hours, both docs, and the edit form.
	lBody := e.page(e.lead, "/projects/"+id64(proj), http.StatusOK)
	has(t, lBody, "Private audit", "Audit Doc", "2h 45m", "Edit details")
	// Lead can also open an empty project.
	emptyProj := e.AddProject("Empty")
	e.page(e.lead, "/projects/"+id64(emptyProj), http.StatusOK)
}

func TestProjectUpdatePermissionsAndValidation(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("School Website")
	e.add(e.Member, store.NewTask{Title: "Own task", ProjectID: proj})

	// Member is forbidden from editing.
	e.post(e.Member, "/projects/"+id64(proj), url.Values{
		"description": {"Hacked"}, "target_date": {"2027-01-10"},
	}, http.StatusForbidden)
	got, err := e.s.ProjectByID(context.Background(), proj)
	if err != nil || got.Description != "" || got.TargetDate != "" {
		t.Fatalf("member modified project: %+v, err=%v", got, err)
	}

	// Lead invalid input returns 400 and preserves typed values with form open.
	bad := e.post(e.lead, "/projects/"+id64(proj), url.Values{
		"description": {"Draft notes"}, "target_date": {"not-a-date"},
	}, http.StatusBadRequest)
	has(t, bad.Body.String(), "Draft notes", "That is not a date", `<details class="proj-edit" open>`)

	// Lead valid update persists and redirects.
	res := e.post(e.lead, "/projects/"+id64(proj), url.Values{
		"description": {"Updated scope"}, "target_date": {"2027-02-01"},
	}, http.StatusSeeOther)
	if loc := res.Header().Get("Location"); loc != "/projects/"+id64(proj) {
		t.Errorf("redirect = %q", loc)
	}
	got, err = e.s.ProjectByID(context.Background(), proj)
	if err != nil || got.Description != "Updated scope" || got.TargetDate != "2027-02-01" {
		t.Fatalf("updated project = %+v, err=%v", got, err)
	}

	// Missing project -> 404.
	e.post(e.lead, "/projects/9999", url.Values{"description": {"x"}}, http.StatusNotFound)
}

func TestTemplatesWorkflowAndPermissions(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("Social")
	srcTask := e.add(e.Member, store.NewTask{Title: "Monthly deck", Body: "Prep slides", Priority: 2, ProjectID: proj})
	e.add(e.Member, store.NewTask{Title: "Gather stats", ParentID: srcTask})

	// Member cannot create, save, or delete templates.
	e.post(e.Member, "/templates", url.Values{"name": {"Hack"}, "title": {"Hack"}}, http.StatusForbidden)
	e.post(e.Member, "/templates", url.Values{"task": {id64(srcTask)}, "name": {"Hack"}}, http.StatusForbidden)

	// Lead creates a template from the blank form.
	res := e.post(e.lead, "/templates", url.Values{
		"name":     {"Release checklist"},
		"title":    {"Ship update"},
		"project":  {id64(proj)},
		"priority": {"1"},
		"body":     {"Check everything"},
		"subtasks": {"Run tests\nTag build"},
	}, http.StatusSeeOther)
	if res.Header().Get("Location") != "/templates" {
		t.Errorf("create template redirect = %q", res.Header().Get("Location"))
	}

	// Invalid blank form returns 400 and preserves input.
	bad := e.post(e.lead, "/templates", url.Values{
		"name": {"  "}, "title": {"Keep me"}, "subtasks": {"Step A"},
	}, http.StatusBadRequest)
	has(t, bad.Body.String(), "Give the template a name", "Keep me", "Step A")

	// Lead saves an existing task as a template via POST /templates with "task" and "name".
	saveRes := e.post(e.lead, "/templates", url.Values{
		"task": {id64(srcTask)},
		"name": {"Deck blueprint"},
	}, http.StatusSeeOther)
	if saveRes.Header().Get("Location") != "/tasks/"+id64(srcTask) {
		t.Errorf("save-as-template redirect = %q, want /tasks/%d", saveRes.Header().Get("Location"), srcTask)
	}

	// Duplicate or blank template name when saving a task flashes error and redirects back to the task.
	dupRes := e.post(e.lead, "/templates", url.Values{
		"task": {id64(srcTask)},
		"name": {"deck blueprint"},
		"next": {"/tasks/" + id64(srcTask) + "#panel"},
	}, http.StatusSeeOther)
	if dupRes.Header().Get("Location") != "/tasks/"+id64(srcTask)+"#panel" {
		t.Errorf("duplicate save-as-template redirect = %q", dupRes.Header().Get("Location"))
	}

	// Saving a hidden or non-existent task returns 404.
	e.post(e.lead, "/templates", url.Values{"task": {"9999"}, "name": {"Missing"}}, http.StatusNotFound)

	// Both member and lead see templates and subtasks; only lead sees New template / Delete.
	mBody := e.page(e.Member, "/templates", http.StatusOK)
	has(t, mBody, "Release checklist", "Run tests", "Tag build", "Deck blueprint", "Gather stats")
	lacks(t, mBody, "New template", "/delete")

	lBody := e.page(e.lead, "/templates", http.StatusOK)
	has(t, lBody, "New template", "/delete", "Release checklist", "Deck blueprint")

	// Member uses a template -> redirects to the new task.
	tpls, err := e.s.Templates(context.Background(), e.Member)
	if err != nil || len(tpls) != 2 {
		t.Fatalf("Templates = %+v, %v", tpls, err)
	}
	useRes := e.post(e.Member, "/templates/"+id64(tpls[0].ID)+"/use", url.Values{}, http.StatusSeeOther)
	loc := useRes.Header().Get("Location")
	if !strings.HasPrefix(loc, "/tasks/") {
		t.Fatalf("use template redirect = %q", loc)
	}
	newID, _ := strconv.ParseInt(strings.TrimPrefix(loc, "/tasks/"), 10, 64)
	created, err := e.s.Get(context.Background(), e.Member, newID)
	if err != nil || created.Title != "Monthly deck" {
		t.Errorf("created task = %+v, err=%v", created, err)
	}

	// Missing template -> 404.
	e.post(e.Member, "/templates/9999/use", url.Values{}, http.StatusNotFound)

	// Member cannot delete; lead can delete.
	e.post(e.Member, "/templates/"+id64(tpls[0].ID)+"/delete", url.Values{}, http.StatusForbidden)
	delRes := e.post(e.lead, "/templates/"+id64(tpls[0].ID)+"/delete", url.Values{}, http.StatusSeeOther)
	if delRes.Header().Get("Location") != "/templates" {
		t.Errorf("delete template redirect = %q", delRes.Header().Get("Location"))
	}
	e.post(e.lead, "/templates/"+id64(tpls[0].ID)+"/delete", url.Values{}, http.StatusNotFound)
}

func TestStaticAssetsAndCSSTokens(t *testing.T) {
	e := setup(t)
	for _, f := range []string{"/static/projects/projects.css", "/static/projects/projects.js"} {
		if res := e.Get(nil, f); res.Code != http.StatusOK {
			t.Errorf("GET %s: %d", f, res.Code)
		}
	}
	raw, err := os.ReadFile("static/projects.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	if regexp.MustCompile(`#[0-9a-fA-F]{3,8}|rgb\(|rgba\(`).MatchString(css) {
		t.Errorf("projects.css must use CSS tokens instead of hard-coded colors")
	}
	for _, rule := range []string{"min-width: 0", "white-space: nowrap"} {
		if !strings.Contains(css, rule) {
			t.Errorf("projects.css missing %q for 390px single-line rows", rule)
		}
	}
	rawRow, err := os.ReadFile("templates/_taskrow.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawRow), `class="task-title truncate"`) {
		t.Errorf("_taskrow.html must apply .truncate to .task-title")
	}
}
