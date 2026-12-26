package tasks

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

const maxLine = 2000 // bytes of a quick-add line

// draft is a quick-add line with its names looked up.
type draft struct {
	Title, Due  string
	Priority    int
	Minutes     int      // expected effort
	Assignees   []int64  // nil when nobody was named: the creator
	People      []string // names of those matched
	ProjectID   int64
	ProjectName string
	Problems    []string // what could not be matched; never silently dropped
}

func (f *feature) resolve(ctx context.Context, line string) (draft, error) {
	line, err := f.joinNames(ctx, line)
	if err != nil {
		return draft{}, err
	}
	q := dates.Parse(line, f.app.Now())
	d := draft{Title: q.Title, Due: q.Due, Priority: q.Priority, Minutes: q.Minutes}
	if len(q.Assignees) > 0 {
		d.Assignees = []int64{}
	}
	for _, name := range q.Assignees[:min(len(q.Assignees), 20)] {
		person, err := f.store.UserByName(ctx, name)
		var in store.InputError
		switch {
		case errors.Is(err, store.ErrNotFound):
			d.Problems = append(d.Problems, "Nobody on the team matches @"+name+".")
		case errors.As(err, &in):
			d.Problems = append(d.Problems, string(in))
		case err != nil:
			return d, err
		case !slices.Contains(d.Assignees, person.ID):
			d.Assignees = append(d.Assignees, person.ID)
			d.People = append(d.People, person.Name)
		}
	}
	if q.Project != "" {
		p, err := f.store.ProjectBySlug(ctx, q.Project)
		switch {
		case errors.Is(err, store.ErrNotFound):
			d.Problems = append(d.Problems, "There is no project #"+q.Project+".")
		case err != nil:
			return d, err
		case p.Archived:
			d.Problems = append(d.Problems, "Project #"+q.Project+" is archived.")
		default:
			d.ProjectID, d.ProjectName = p.ID, p.Name
		}
	}
	return d, nil
}

// joinNames closes up a full name typed after "@" ("@Ravi Kumar" becomes
// "@RaviKumar"), because dates.Parse reads one word as a name.
func (f *feature) joinNames(ctx context.Context, line string) (string, error) {
	if !strings.Contains(line, "@") {
		return line, nil
	}
	users, err := f.store.ActiveUsers(ctx)
	if err != nil {
		return "", err
	}
	// The longest first: "Ravi Kumar Verma" before "Ravi Kumar".
	slices.SortStableFunc(users, func(a, b core.User) int {
		return len(strings.Fields(b.Name)) - len(strings.Fields(a.Name))
	})
	const stops = ".,;:!?"
	words := strings.Fields(line)
	for i := 0; i < len(words); i++ {
		if !strings.HasPrefix(words[i], "@") {
			continue
		}
		for _, u := range users {
			name := strings.Fields(u.Name)
			if len(name) < 2 || i+len(name) > len(words) {
				continue
			}
			typed := strings.Join(words[i:i+len(name)], " ")
			bare := strings.TrimRight(typed, stops)
			if !strings.EqualFold(bare, strings.TrimRight("@"+strings.Join(name, " "), stops)) {
				continue
			}
			joined := strings.Map(func(r rune) rune {
				if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) {
					return r
				}
				return -1
			}, u.Name)
			words = slices.Replace(words, i, i+len(name), "@"+joined+typed[len(bare):])
			break
		}
	}
	return strings.Join(words, " "), nil
}

// problems is everything that stops a draft from being saved as it is.
func (d draft) problems() []string {
	if d.Title == "" {
		return append([]string{"Give the task a title."}, d.Problems...)
	}
	return d.Problems
}

func (d draft) form(u *core.User, parent int64) taskForm {
	form := taskForm{
		Title: d.Title, Body: store.BodyTemplate, Status: "todo", Priority: d.Priority, Due: d.Due,
		ProjectID: d.ProjectID, Assignees: d.Assignees, ParentID: parent, Expected: spanText(d.Minutes),
	}
	if form.Assignees == nil {
		form.Assignees = []int64{u.ID}
	}
	return form
}

func (d draft) newTask(parent int64) store.NewTask {
	return store.NewTask{
		Title: d.Title, Priority: d.Priority, DueDate: d.Due,
		ProjectID: d.ProjectID, ParentID: parent, Assignees: d.Assignees, Expected: d.Minutes,
	}
}

// taskForm is what the fields of the new and edit forms hold.
type taskForm struct {
	Title, Body, Status, Due, Repeat, Subtasks string
	Expected                                   string // as typed, such as "4h"
	Priority                                   int
	ProjectID, ParentID                        int64
	Assignees                                  []int64
	Today                                      bool // came from "add a task for today"
}

type option struct {
	ID   int64
	Name string
	On   bool
}

// spanText is an expected effort as its input shows it.
func spanText(minutes int) string {
	if minutes <= 0 {
		return ""
	}
	return core.FormatMinutes(minutes)
}

const badSpan = "Write expected hours like 4, 2.5 or 1:30."

// choices are the project and people pickers. keepProject and keep name what a
// task already has, so saving it does not silently drop an archived project or a
// deactivated person.
func (f *feature) choices(ctx context.Context, chosen []int64, keepProject int64, keep []store.Person) ([]store.Project, []option, error) {
	projects, err := f.store.Projects(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	if keepProject != 0 && !slices.ContainsFunc(projects, func(p store.Project) bool { return p.ID == keepProject }) {
		p, err := f.store.ProjectByID(ctx, keepProject)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if err == nil {
			projects = append(projects, p)
		}
	}
	users, err := f.store.ActiveUsers(ctx)
	if err != nil {
		return nil, nil, err
	}
	var people []option
	listed := map[int64]bool{}
	for _, x := range users {
		listed[x.ID] = true
		people = append(people, option{x.ID, x.Name, slices.Contains(chosen, x.ID)})
	}
	for _, p := range keep {
		if !listed[p.ID] {
			people = append(people, option{p.ID, p.Name, slices.Contains(chosen, p.ID)})
		}
	}
	return projects, people, nil
}

type newData struct {
	Form         taskForm
	WasAssignees string
	Projects     []store.Project
	People       []option
	Parent       *store.Task
	Problems     []string
}

func (f *feature) renderNew(w http.ResponseWriter, r *http.Request, u *core.User, form taskForm, problems []string) {
	// A main task is not added as Done, so the menu does not offer it.
	if form.ParentID == 0 && form.Status == "done" {
		form.Status = "todo"
	}
	d := newData{Form: form, WasAssignees: joinIDs(form.Assignees), Problems: problems}
	var err error
	if form.ParentID != 0 {
		parent, err := f.store.Get(r.Context(), u, form.ParentID)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		d.Parent = &parent
	}
	if d.Projects, d.People, err = f.choices(r.Context(), form.Assignees, 0, nil); err != nil {
		f.fail(w, r, u, err)
		return
	}
	page := core.Page{Title: "New task", Nav: "tasks", Data: d}
	if len(problems) > 0 {
		page.Status = http.StatusBadRequest
	}
	f.views.Render(w, r, u, "new.html", page)
}

func (f *feature) newForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	form := draft{}.form(u, number(q.Get("parent")))
	if q.Has("assignee") {
		raw := strings.TrimSpace(q.Get("assignee"))
		if raw == "0" {
			form.Assignees = []int64{}
		} else if aid := number(raw); aid != 0 {
			if person, err := f.store.UserByID(r.Context(), aid); err == nil && person.Active {
				form.Assignees = []int64{person.ID}
			}
		}
	}
	f.renderNew(w, r, u, form, nil)
}

// postedIDs reads the ticked people: never nil, sorted, without repeats.
func postedIDs(values []string) []int64 {
	ids := []int64{}
	for _, v := range values[:min(len(values), 100)] {
		if id := number(v); id != 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// priorityOf reads the priority menu; nonsense is left for the store to refuse.
func priorityOf(s string) int {
	if s == "" {
		return 0
	}
	p, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return p
}

func (f *feature) parseSubtaskLines(ctx context.Context, raw string) ([]store.NewTask, []string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	var lines []string
	for _, s := range strings.Split(unix(raw), "\n") {
		if s = stripListMarker(s); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return nil, nil, nil
	}
	if len(lines) > 100 {
		return nil, []string{"A task can have at most 100 subtasks at once."}, nil
	}
	var items []store.NewTask
	var problems []string
	for i, line := range lines {
		if len(line) > maxLine {
			problems = append(problems, "Subtask "+strconv.Itoa(i+1)+": that line is too long.")
			continue
		}
		d, err := f.resolve(ctx, line)
		if err != nil {
			return nil, nil, err
		}
		if ps := d.problems(); len(ps) > 0 {
			prefix := "Subtask " + strconv.Itoa(i+1) + ": "
			for _, p := range ps {
				problems = append(problems, prefix+p)
			}
			continue
		}
		items = append(items, d.newTask(0))
	}
	return items, problems, nil
}

func (f *feature) create(w http.ResponseWriter, r *http.Request, u *core.User) {
	p := r.PostForm
	rawTitle := p.Get("title")
	body := p.Get("body")
	if strings.TrimSpace(body) == "" {
		body = p.Get("notes")
	} else if notes := strings.TrimSpace(p.Get("notes")); notes != "" {
		body = strings.TrimRight(body, "\n") + "\n\n" + notes
	}
	subRaw := p.Get("subtasks")
	form := taskForm{
		Title: rawTitle, Body: body, Status: p.Get("status"), Due: p.Get("due"), Subtasks: subRaw,
		Priority: priorityOf(p.Get("priority")), ProjectID: number(p.Get("project")),
		ParentID: number(p.Get("parent")), Assignees: postedIDs(p["assignee"]), Today: p.Get("today") != "",
		Expected: p.Get("expected"),
	}
	if len(rawTitle) > maxLine {
		f.renderNew(w, r, u, form, []string{"That title is too long."})
		return
	}
	d, err := f.resolve(r.Context(), rawTitle)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	form.Title = d.Title
	if form.Due == "" {
		form.Due = d.Due
	}
	if form.Priority == 0 {
		form.Priority = d.Priority
	}
	if form.ProjectID == 0 {
		form.ProjectID = d.ProjectID
	}
	if p.Has("was_assignees") {
		seen := postedIDs(strings.Split(p.Get("was_assignees"), ","))
		if slices.Equal(form.Assignees, seen) && d.Assignees != nil {
			form.Assignees = d.Assignees
		}
	} else if len(form.Assignees) == 0 && d.Assignees != nil {
		form.Assignees = d.Assignees
	}
	if strings.TrimSpace(form.Expected) == "" {
		form.Expected = spanText(d.Minutes)
	}
	problems := d.problems()
	expected, ok := dates.ParseSpan(form.Expected)
	if !ok {
		problems = append(problems, badSpan)
	}
	subTasks, subProblems, err := f.parseSubtaskLines(r.Context(), subRaw)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	problems = append(problems, subProblems...)
	if len(problems) > 0 {
		f.renderNew(w, r, u, form, problems)
		return
	}
	id, _, err := f.store.CreateTree(r.Context(), u, store.NewTask{
		Title: form.Title, Body: form.Body, Status: form.Status, Priority: form.Priority, DueDate: form.Due,
		ProjectID: form.ProjectID, ParentID: form.ParentID, Assignees: form.Assignees, Expected: expected,
	}, subTasks)
	var in store.InputError
	switch {
	case errors.As(err, &in):
		f.renderNew(w, r, u, form, []string{string(in)})
		return
	case err != nil:
		f.fail(w, r, u, err)
		return
	}
	if form.Today && !f.pickForToday(w, r, u, id) {
		return
	}
	f.app.Flash(w, "ok", core.Key(id)+" added.")
	to := taskPath(id)
	if form.ParentID != 0 {
		to = taskPath(form.ParentID) + "#subtasks"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (f *feature) resolveLine(w http.ResponseWriter, r *http.Request, u *core.User, line string) (draft, bool) {
	if len(line) > maxLine {
		f.app.BadRequest(w, r, u, "That line is too long. Add a short title, then write the rest in the description.")
		return draft{}, false
	}
	d, err := f.resolve(r.Context(), line)
	if err != nil {
		f.fail(w, r, u, err)
		return draft{}, false
	}
	return d, true
}

func (f *feature) createDraft(w http.ResponseWriter, r *http.Request, u *core.User, d draft, parent int64) (int64, bool) {
	form := d.form(u, parent)
	form.Today = r.PostFormValue("today") != ""
	if problems := d.problems(); len(problems) > 0 {
		f.renderNew(w, r, u, form, problems)
		return 0, false
	}
	id, err := f.store.Create(r.Context(), u, d.newTask(parent))
	var in store.InputError
	switch {
	case errors.As(err, &in):
		f.renderNew(w, r, u, form, []string{string(in)})
		return 0, false
	case err != nil:
		f.fail(w, r, u, err)
		return 0, false
	}
	return id, true
}

// addLine saves a typed line. When a name, project or title will not do, nothing
// is saved: the full form comes back filled in. ok says a task was made.
func (f *feature) addLine(w http.ResponseWriter, r *http.Request, u *core.User, line string, parent int64) (id int64, d draft, ok bool) {
	d, ok = f.resolveLine(w, r, u, line)
	if !ok {
		return 0, d, false
	}
	id, ok = f.createDraft(w, r, u, d, parent)
	return id, d, ok
}

// pickForToday puts a task just added on u's day. When it cannot, it answers the
// request with the error and reports false.
func (f *feature) pickForToday(w http.ResponseWriter, r *http.Request, u *core.User, id int64) bool {
	if err := f.store.SetToday(r.Context(), u, id, true); err != nil {
		f.fail(w, r, u, err)
		return false
	}
	return true
}

// applyPickers overlays UpAdd's explicit pickers onto the parsed draft so a
// chosen picker value always wins over what the text says.
func (f *feature) applyPickers(w http.ResponseWriter, r *http.Request, u *core.User, d *draft) bool {
	if err := f.applyPickerValues(r.Context(), r.PostFormValue("due"), r.PostFormValue("priority"), r.PostFormValue("assignee"), d); err != nil {
		f.fail(w, r, u, err)
		return false
	}
	return true
}

func (f *feature) applyPickerValues(ctx context.Context, due, pri, who string, d *draft) error {
	if due = strings.TrimSpace(due); due != "" {
		d.Due = due
	}
	if pri = strings.TrimSpace(pri); pri != "" {
		d.Priority = priorityOf(pri)
	}
	if who = strings.TrimSpace(who); who != "" {
		id := number(who)
		switch {
		case id == 0 && who != "0":
			d.Problems = append(d.Problems, "That person is not on the team.")
		case id == 0:
			d.Assignees = []int64{}
			d.People = nil
		default:
			person, err := f.store.UserByID(ctx, id)
			switch {
			case errors.Is(err, store.ErrNotFound) || err == nil && !person.Active:
				d.Problems = append(d.Problems, "That person is not on the team.")
			case err != nil:
				return err
			default:
				d.Assignees = []int64{person.ID}
				d.People = []string{person.Name}
			}
		}
	}
	return nil
}

// quick is UpAdd and My day's "add a task for today" (today=1): it saves the line
// (along with optional subtasks and notes via CreateTree) and returns to the
// page it was typed on.
func (f *feature) quick(w http.ResponseWriter, r *http.Request, u *core.User) {
	d, ok := f.resolveLine(w, r, u, r.PostFormValue("text"))
	if !ok || !f.applyPickers(w, r, u, &d) {
		return
	}
	notes := r.PostFormValue("notes")
	subRaw := r.PostFormValue("subtasks")

	form := d.form(u, 0)
	form.Today = r.PostFormValue("today") != ""
	form.Subtasks = subRaw
	if strings.TrimSpace(notes) != "" {
		form.Body = notes
	}

	problems := d.problems()
	subTasks, subProblems, err := f.parseSubtaskLines(r.Context(), subRaw)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	problems = append(problems, subProblems...)
	if len(problems) > 0 {
		f.renderNew(w, r, u, form, problems)
		return
	}

	parent := d.newTask(0)
	parent.Body = notes
	id, _, err := f.store.CreateTree(r.Context(), u, parent, subTasks)
	var in store.InputError
	switch {
	case errors.As(err, &in):
		f.renderNew(w, r, u, form, []string{string(in)})
		return
	case err != nil:
		f.fail(w, r, u, err)
		return
	}
	if form.Today && !f.pickForToday(w, r, u, id) {
		return
	}
	message := "Added " + core.Key(id)
	if d.Due != "" {
		message += ", due " + core.FormatDate(d.Due, f.app.Now())
	}
	if d.Minutes > 0 {
		message += ", expected " + core.FormatMinutes(d.Minutes)
	}
	if len(d.People) > 0 {
		message += ", for " + strings.Join(d.People, " and ")
	}
	f.app.Flash(w, "ok", message+".")
	to := ""
	if next := r.PostFormValue("next"); next != "" {
		to = core.SafeNext(next)
	}
	if to == "" {
		to = f.cameFrom(r)
	}
	if to == "" {
		to = taskPath(id)
	}
	to = withQueryFlag(to, "upadd", r.PostFormValue("another") == "1")
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func withQueryFlag(rawURL, key string, on bool) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if on {
		q.Set(key, "1")
	} else {
		q.Del(key)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// cameFrom is the page of this site that sent the request, or "".
func (f *feature) cameFrom(r *http.Request) string {
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host == "" {
		return ""
	}
	base, err := url.Parse(f.app.Config.BaseURL)
	if err != nil || ref.Host != r.Host && ref.Host != base.Host {
		return ""
	}
	// The first two cannot be fetched again, and the full form is done with.
	if ref.Path == "/tasks/quick" || ref.Path == "/tasks/new" || strings.HasSuffix(ref.Path, "/subtasks") {
		return ""
	}
	return core.SafeNext(ref.RequestURI())
}

// preview shows what UpAdd understood, while it is being typed.
func (f *feature) preview(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	line := strings.TrimSpace(q.Get("text"))
	if line == "" || len(line) > maxLine {
		return
	}
	d, err := f.resolve(r.Context(), line)
	if err == nil {
		err = f.applyPickerValues(r.Context(), q.Get("due"), q.Get("priority"), q.Get("assignee"), &d)
	}
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.Due != "" {
		if _, err := core.ParseDay(d.Due); err != nil {
			d.Due = ""
			d.Problems = append(d.Problems, "That is not a date.")
		}
	}
	if d.Priority < 0 || d.Priority > 4 {
		d.Priority = 0
	}
	f.views.Fragment(w, r, "task-preview", d)
}
