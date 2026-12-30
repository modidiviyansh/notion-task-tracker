package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

const (
	hoursShown      = 20
	maxSubtaskBatch = 50
)

type hourEntry struct {
	TaskID            int64
	Day, Person, Note string
	Minutes           int
}

type docRef struct {
	ID    int64
	Title string
}

type kindCount struct {
	Kind  string
	Count int
}

func kindsOf(comments []store.Comment) []kindCount {
	count := map[string]int{}
	for _, c := range comments {
		count[c.Kind]++
	}
	if count["update"] == len(comments) {
		return nil
	}
	var out []kindCount
	for _, k := range core.CommentKinds {
		if count[k] > 0 {
			out = append(out, kindCount{k, count[k]})
		}
	}
	return out
}

// original is the form as it was served. Only fields that differ from it are
// saved, so an old tab cannot undo what someone else changed meanwhile.
type original struct {
	Title, Body, Status, Due, Repeat, Assignees string
	Expected                                    string
	Priority                                    int
	ProjectID                                   int64
}

type taskData struct {
	User     *core.User
	Next     string
	Task     store.Task
	Form     taskForm
	Was      original
	Projects []store.Project
	People   []option
	Editing  bool // open the description editor
	Warning  string

	Subtasks []store.Task
	AddSub   bool   // put the cursor in the add-subtask box
	SubText  string // kept when a pasted batch is rejected
	Percent  int

	Comments     []store.Comment
	Older, Newer string
	Kinds        []kindCount // the types among Comments, when there is more than plain updates

	Hours     []hourEntry
	MoreHours bool
	HoursHelp int64 // the UpDocs page on logging hours, or 0

	Links []store.Link
	Docs  []docRef
}

// Owner is the id of the single owner, or 0.
func (d taskData) Owner() int64 {
	if len(d.Task.Assignees) == 1 {
		return d.Task.Assignees[0].ID
	}
	return 0
}

func unix(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func fingerprint(body string) string {
	sum := sha256.Sum256([]byte(unix(body)))
	return hex.EncodeToString(sum[:12])
}

func joinIDs(ids []int64) string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(s, ",")
}

func formOf(t store.Task) taskForm {
	f := taskForm{
		Title: t.Title, Body: t.Body, Status: t.Status, Due: t.DueDate, Repeat: t.Repeat,
		Priority: t.Priority, ProjectID: t.ProjectID, Assignees: []int64{}, Expected: spanText(t.OwnExpected),
	}
	for _, p := range t.Assignees {
		f.Assignees = append(f.Assignees, p.ID)
	}
	return f
}

func originalOf(t store.Task) original {
	f := formOf(t)
	return original{
		Title: f.Title, Body: fingerprint(f.Body), Status: f.Status, Due: f.Due, Repeat: f.Repeat,
		Assignees: joinIDs(f.Assignees), Priority: f.Priority, ProjectID: f.ProjectID, Expected: f.Expected,
	}
}

func (f *feature) show(w http.ResponseWriter, r *http.Request, u *core.User) {
	task, err := f.store.Get(r.Context(), u, pathID(r))
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	f.renderTask(w, r, u, task, taskData{Form: formOf(task), Was: originalOf(task)}, 0)
}

// renderTask fills in everything around the form. task has passed store.Get.
func (f *feature) renderTask(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task, d taskData, status int) {
	ctx := r.Context()
	d.User = u
	d.Task = task
	d.Next = taskPath(task.ID)
	if next := r.URL.Query().Get("next"); next != "" {
		d.Next = core.SafeNext(next)
	}
	var err error
	if d.Projects, d.People, err = f.choices(ctx, d.Form.Assignees, task.ProjectID, task.Assignees); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if task.ParentID == 0 {
		if d.Subtasks, err = f.store.Subtasks(ctx, u, task.ID); err != nil {
			f.fail(w, r, u, err)
			return
		}
		if task.Subtasks > 0 {
			d.Percent = task.SubtasksDone * 100 / task.Subtasks
		}
		d.AddSub = r.URL.Query().Get("add") == "1"
	}

	page := max(int(min(number(r.URL.Query().Get("comments")), 100000)), 1)
	comments, older, err := f.store.Comments(ctx, u, task.ID, page)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	d.Comments = comments
	d.Kinds = kindsOf(comments)
	at := func(n int) string { return taskPath(task.ID) + "?comments=" + strconv.Itoa(n) + "#comments" }
	if older {
		d.Older = at(page + 1)
	}
	if page > 1 {
		d.Newer = at(page - 1)
	}

	if d.Links, err = f.store.Links(ctx, u, task.ID); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.Hours, d.MoreHours, err = f.hours(ctx, u, task.ID); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.HoursHelp, err = store.HoursHelp(ctx, f.app.RDB); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.Docs, err = f.docs(ctx, task.ID); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if r.URL.Query().Get("panel") == "1" {
		f.views.Fragment(w, r, "task-panel", d)
		return
	}
	f.views.Render(w, r, u, "task.html", core.Page{
		Title: task.Key() + " " + task.Title, Nav: "tasks", Data: d, Status: status,
	})
}

// hours lists the latest time logged on a task and its subtasks: everyone's for
// a lead, only their own for a member.
func (f *feature) hours(ctx context.Context, u *core.User, id int64) ([]hourEntry, bool, error) {
	vis, args := store.Visible(u, "t")
	where := `e.task_id IN (SELECT t.id FROM tasks t WHERE (t.id = ? OR t.parent_id = ?) AND ` + vis + `)`
	args = append([]any{id, id}, args...)
	if !u.IsLead() {
		where, args = where+` AND e.user_id = ?`, append(args, u.ID)
	}
	rows, err := f.app.RDB.QueryContext(ctx, `SELECT e.task_id, e.day, p.name, e.note, e.minutes
		FROM time_entries e JOIN users p ON p.id = e.user_id
		WHERE `+where+` ORDER BY e.day DESC, e.id DESC LIMIT ?`, append(args, hoursShown+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []hourEntry
	for rows.Next() {
		var h hourEntry
		if err := rows.Scan(&h.TaskID, &h.Day, &h.Person, &h.Note, &h.Minutes); err != nil {
			return nil, false, err
		}
		out = append(out, h)
	}
	more := len(out) > hoursShown
	return out[:min(len(out), hoursShown)], more, rows.Err()
}

// docs lists the documents that mention a task. Documents are shared by all.
func (f *feature) docs(ctx context.Context, id int64) ([]docRef, error) {
	rows, err := f.app.RDB.QueryContext(ctx, `SELECT d.id, d.title FROM doc_tasks x JOIN docs d ON d.id = x.doc_id
		WHERE x.task_id = ? AND d.archived = 0 ORDER BY d.title COLLATE NOCASE, d.id LIMIT 50`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []docRef
	for rows.Next() {
		var d docRef
		if err := rows.Scan(&d.ID, &d.Title); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (f *feature) update(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	id := pathID(r)
	task, err := f.store.Get(ctx, u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	p := r.PostForm
	form, was := formOf(task), originalOf(task)
	var patch store.Patch
	// changed reports a field that was sent and is not what the page was served with.
	changed := func(name string) (string, bool) {
		v := p.Get(name)
		return v, p.Has(name) && v != p.Get("was_"+name)
	}
	if v, ok := changed("title"); ok {
		form.Title, patch.Title = v, &v
	}
	if v, ok := changed("status"); ok {
		form.Status, patch.Status = v, &v
	}
	if v, ok := changed("due"); ok {
		form.Due, patch.DueDate = v, &v
	}
	if v, ok := changed("repeat"); ok {
		form.Repeat, patch.Repeat = v, &v
	}
	if v, ok := changed("priority"); ok {
		n := priorityOf(v)
		form.Priority, patch.Priority = n, &n
	}
	badExpected := false
	if v, ok := changed("expected"); ok {
		n, ok := dates.ParseSpan(v)
		form.Expected, patch.Expected, badExpected = v, &n, !ok
	}
	if v, ok := changed("project"); ok {
		n := number(v)
		form.ProjectID, patch.ProjectID = n, &n
	}
	if p.Has("was_assignees") {
		ticked, seen := postedIDs(p["assignee"]), postedIDs(strings.Split(p.Get("was_assignees"), ","))
		if !slices.Equal(ticked, seen) {
			// Apply only what was ticked or unticked here to who is on the task
			// now, so an old page cannot undo what someone else changed.
			ids := slices.DeleteFunc(form.Assignees, func(id int64) bool {
				return slices.Contains(seen, id) && !slices.Contains(ticked, id)
			})
			for _, id := range ticked {
				if !slices.Contains(seen, id) && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			form.Assignees, patch.Assignees = ids, &ids
		}
	}
	if p.Has("body") {
		body, seen := unix(p.Get("body")), p.Get("was_body")
		if fingerprint(body) != seen {
			form.Body, patch.Body = body, &body
			// Both sides rewrote the description: say so instead of overwriting.
			if was.Body != seen && unix(task.Body) != body {
				f.renderTask(w, r, u, task, taskData{
					Form: form, Was: was, Editing: true,
					Warning: "Someone else changed the description while you were editing. Nothing is saved yet. " +
						"Your text is below; theirs is shown above it. Merge them, then save again.",
				}, http.StatusConflict)
				return
			}
		}
	}

	if badExpected {
		f.renderTask(w, r, u, task, taskData{Form: form, Was: was, Editing: patch.Body != nil, Warning: badSpan}, http.StatusBadRequest)
		return
	}

	logged := ""
	if patch.Status != nil && *patch.Status == "done" {
		log, answered := f.askFinish(w, r, u, task, taskPath(id))
		if answered {
			return
		}
		switch patch.Log = log; {
		case alreadyDone(r, task):
			logged = " It was already Done, so nothing more was logged."
		case log != nil:
			logged = " Logged " + core.FormatMinutes(log.Minutes) + "."
		}
	}

	err = f.store.Update(ctx, u, id, patch)
	var in store.InputError
	switch {
	case patch.Log != nil && errors.As(err, &in):
		f.finishScreen(w, r, u, task, r.URL.Path, taskPath(id), r.PostForm, string(in), http.StatusBadRequest)
		return
	case errors.As(err, &in):
		// Keep what was typed.
		f.renderTask(w, r, u, task, taskData{
			Form: form, Was: was, Editing: patch.Body != nil, Warning: string(in),
		}, http.StatusBadRequest)
		return
	case err != nil:
		f.fail(w, r, u, err)
		return
	}
	// Taking yourself off a task you did not create hides it from you.
	seen, err := store.CanSee(ctx, f.app.RDB, u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	message, to := "Saved.", taskPath(id)
	if !seen {
		message, to = "Saved. "+core.Key(id)+" is no longer on your list.", "/tasks"
	}
	f.app.Flash(w, "ok", message+logged)
	http.Redirect(w, r, to, http.StatusSeeOther)
}

var (
	listBulletRE = regexp.MustCompile(`^[-*•–—]\s+`)
	listNumberRE = regexp.MustCompile(`^[0-9]{1,3}[.)]\s+`)
	listCheckRE  = regexp.MustCompile(`^\[[ xX]?\]\s+`)
)

func stripListMarker(s string) string {
	s = strings.TrimSpace(s)
	if loc := listBulletRE.FindStringIndex(s); loc != nil {
		s = strings.TrimSpace(s[loc[1]:])
	} else if loc := listNumberRE.FindStringIndex(s); loc != nil {
		s = strings.TrimSpace(s[loc[1]:])
	}
	if loc := listCheckRE.FindStringIndex(s); loc != nil {
		s = strings.TrimSpace(s[loc[1]:])
	}
	return s
}

// addSubtask is the add-in-place box; it reads the same words as UpAdd, and
// creates one subtask per non-empty pasted line.
func (f *feature) addSubtask(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	parent, err := f.store.Get(ctx, u, pathID(r))
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if parent.ParentID != 0 {
		f.app.BadRequest(w, r, u, "Subtasks go one level deep only.")
		return
	}
	raw := r.PostFormValue("text")
	next := r.PostFormValue("next")
	var lines []string
	for _, s := range strings.Split(unix(raw), "\n") {
		if s = stripListMarker(s); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) <= 1 && next == "" {
		line := ""
		if len(lines) == 1 {
			line = lines[0]
		}
		if _, _, ok := f.addLine(w, r, u, line, parent.ID); ok {
			// No #fragment: a browser ignores autofocus on an address that has one.
			http.Redirect(w, r, taskPath(parent.ID)+"?add=1", http.StatusSeeOther)
		}
		return
	}
	reject := func(msg string) {
		if next != "" {
			f.app.Flash(w, "error", msg)
			http.Redirect(w, r, core.SafeNext(next), http.StatusSeeOther)
			return
		}
		f.renderTask(w, r, u, parent, taskData{
			Form: formOf(parent), Was: originalOf(parent), SubText: raw, AddSub: true, Warning: msg,
		}, http.StatusBadRequest)
	}
	if len(lines) == 0 {
		reject("Give the task a title.")
		return
	}
	if len(lines) > maxSubtaskBatch {
		reject("Paste at most 50 subtasks at a time.")
		return
	}
	var items []store.NewTask
	var problems []string
	for i, line := range lines {
		if len(line) > maxLine {
			problems = append(problems, "Line "+strconv.Itoa(i+1)+": that line is too long.")
			continue
		}
		d, err := f.resolve(ctx, line)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		if ps := d.problems(); len(ps) > 0 {
			prefix := ""
			if len(lines) > 1 {
				prefix = "Line " + strconv.Itoa(i+1) + ": "
			}
			for _, p := range ps {
				problems = append(problems, prefix+p)
			}
			continue
		}
		items = append(items, d.newTask(parent.ID))
	}
	if len(problems) > 0 {
		reject(strings.Join(problems, " "))
		return
	}
	if _, err := f.store.CreateMany(ctx, u, items); err != nil {
		var in store.InputError
		if errors.As(err, &in) {
			reject(string(in))
			return
		}
		f.fail(w, r, u, err)
		return
	}
	http.Redirect(w, r, returnTo(r, taskPath(parent.ID)+"?add=1"), http.StatusSeeOther)
}

func (f *feature) addComment(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	_, err := f.store.AddCommentOfKind(r.Context(), u, id, r.PostFormValue("kind"), r.PostFormValue("body"))
	f.done(w, r, u, returnTo(r, taskPath(id)+"#comments"), err)
}

func (f *feature) remove(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	err := f.store.Delete(r.Context(), u, id)
	if err != nil {
		f.done(w, r, u, taskPath(id), err)
		return
	}
	f.app.Flash(w, "ok", core.Key(id)+" deleted.")
	http.Redirect(w, r, "/tasks", http.StatusSeeOther)
}
