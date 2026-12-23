package tasks

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

// set changes one thing about a task from a list: POST /tasks/{id}/set with
// field (status, priority, due, assignee, assignees, today, title, body or
// project), value and next, a local path to go back to. The page it returns to
// offers to undo. Undo also sends from, the value it takes back: a newer one is
// left alone.
func (f *feature) set(w http.ResponseWriter, r *http.Request, u *core.User) {
	f.change(w, r, u, r.PostFormValue("field"), r.PostFormValue("value"))
}

// setStatus moves a task: the status menus, board drag and the subtask ticks.
func (f *feature) setStatus(w http.ResponseWriter, r *http.Request, u *core.User) {
	f.change(w, r, u, "status", r.PostFormValue("status"))
}

func (f *feature) change(w http.ResponseWriter, r *http.Request, u *core.User, field, value string) {
	ctx := r.Context()
	id := pathID(r)
	task, err := f.store.Get(ctx, u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	back := returnTo(r, taskPath(id))

	// was is the value before, in the form that Undo sends back.
	var was, message string
	undoValue, undoFrom := "", ""
	hasUndoPair := false
	key := task.Key()
	// An Undo says what the value was made; anything else by now stays.
	undo, from := r.PostForm.Has("from"), r.PostFormValue("from")
	apply := func(p, still store.Patch) error {
		if undo {
			p.IfStill = &still
		}
		return f.store.Update(ctx, u, id, p)
	}
	switch field {
	case "title":
		was = task.Title
		value = strings.Join(strings.Fields(value), " ")
		message = key + " title updated."
		if undo {
			message = key + " title change undone."
		}
		err = apply(store.Patch{Title: &value}, store.Patch{Title: &from})
	case "body":
		was = unix(task.Body)
		if undo && strings.HasPrefix(value, "@undo:") {
			var ok bool
			value, from, ok = f.takeBodyUndo(u.ID, id, value)
			if !ok {
				err = store.ErrChanged
				break
			}
		} else {
			value = unix(value)
		}
		if !undo && r.PostForm.Has("was_body") {
			if seen := r.PostFormValue("was_body"); seen != "" && fingerprint(task.Body) != seen && value != was {
				err = store.InputError("Someone else changed the description while you were editing. Reload to see theirs.")
				break
			}
		}
		message = key + " description updated."
		if undo {
			message = key + " description change undone."
		}
		err = apply(store.Patch{Body: &value}, store.Patch{Body: &from})
		if err == nil && was != value && len(was)+len(value) > 1200 {
			tok := f.saveBodyUndo(u.ID, id, was, value)
			undoValue, undoFrom, hasUndoPair = tok, tok, true
		}
	case "status":
		was, message = task.Status, key+" is now "+core.StatusLabel(value)+"."
		if value == "done" && f.askFirst(w, r, u, task, back) {
			return
		}
		err = apply(store.Patch{Status: &value}, store.Patch{Status: &from})
	case "priority":
		n := priorityOf(value)
		was, value = strconv.Itoa(task.Priority), strconv.Itoa(n)
		message = key + " is now " + core.PriorityLabel(n) + "."
		if n == 0 {
			message = key + " has no priority now."
		}
		made := priorityOf(from)
		err = apply(store.Patch{Priority: &n}, store.Patch{Priority: &made})
	case "due":
		was, message = task.DueDate, key+" is now due "+core.FormatDate(value, f.app.Now())+"."
		if value == "" {
			message = key + " has no due date now."
		}
		err = apply(store.Patch{DueDate: &value}, store.Patch{DueDate: &from})
	case "project":
		n := number(value)
		if n == 0 && value != "" && value != "0" {
			err = store.InputError("There is no such project.")
			break
		}
		was, value = strconv.FormatInt(task.ProjectID, 10), strconv.FormatInt(n, 10)
		made := number(from)
		if err = apply(store.Patch{ProjectID: &n}, store.Patch{ProjectID: &made}); err != nil {
			break
		}
		message = key + " has no project now."
		if n != 0 {
			if p, pErr := f.store.ProjectByID(ctx, n); pErr == nil {
				message = key + " moved to " + p.Name + "."
			}
		}
	case "assignee":
		owner := number(value)
		if owner == 0 && value != "" && value != "0" {
			err = store.InputError("That person is not on the team.")
			break
		}
		if len(task.Assignees) == 1 {
			was = strconv.FormatInt(task.Assignees[0].ID, 10)
		}
		if value = ""; owner != 0 {
			value = strconv.FormatInt(owner, 10)
		}
		if f.askHandOn(w, r, u, task, owner, back) {
			return
		}
		made := number(from)
		if err = apply(store.Patch{Owner: &owner}, store.Patch{Owner: &made}); err != nil {
			break
		}
		message = key + " has no owner now."
		if owner != 0 {
			var person core.User
			if person, err = f.store.UserByID(ctx, owner); err == nil {
				message = key + " is now for " + person.Name + "."
			}
		}
	case "assignees":
		var ids []int64
		if r.PostForm.Has("assignee") {
			ids = postedIDs(r.PostForm["assignee"])
		} else if value != "" {
			ids = postedIDs(strings.Split(value, ","))
		} else {
			ids = []int64{}
		}
		wasIDs := make([]int64, len(task.Assignees))
		for i, p := range task.Assignees {
			wasIDs[i] = p.ID
		}
		was, value = joinIDs(wasIDs), joinIDs(ids)
		if !slices.Contains(ids, u.ID) && task.AssignedTo(u.ID) && r.PostFormValue("anyway") != "1" {
			if f.askHandOnMany(w, r, u, task, ids, back) {
				return
			}
		}
		made := postedIDs(strings.Split(from, ","))
		if err = apply(store.Patch{Assignees: &ids}, store.Patch{Assignees: &made}); err != nil {
			break
		}
		message = key + " owners updated."
	case "today":
		if value != "1" && value != "0" && value != "" {
			err = store.InputError("Pick a task for today, or take it off.")
			break
		}
		var picked bool
		if picked, err = f.store.Picked(ctx, u, id); err != nil {
			break
		}
		was, message = "0", key+" is off your day."
		if picked {
			was = "1"
		}
		on := value == "1"
		if value = "0"; on {
			value, message = "1", key+" is on your day."
		}
		err = f.store.SetToday(ctx, u, id, on)
	default:
		err = store.InputError("That cannot be changed from here.")
	}

	var in store.InputError
	switch {
	case errors.As(err, &in) || err == nil && was == value: // refused, or nothing to do
		f.done(w, r, u, back, err)
		return
	case err != nil:
		f.fail(w, r, u, err)
		return
	}
	// Handing on a task you did not create hides it from you.
	seen, err := store.CanSee(ctx, f.app.RDB, u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if seen {
		if !hasUndoPair {
			undoValue, undoFrom = was, value
		}
		f.app.FlashUndo(w, message, core.Undo{Task: id, Field: field, Value: undoValue, From: undoFrom, Next: back})
	} else {
		f.app.Flash(w, "ok", "Saved. "+key+" is no longer on your list.")
		if r.PostFormValue("next") == "" {
			back = "/tasks"
		}
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// confirmData asks before a change: "yes" sends the form again with anyway=1.
type confirmData struct {
	Task           store.Task
	Open           []store.Task // the open subtasks, when finishing
	To             string       // the new owner's name, when handing on; "" for nobody
	Action, Cancel string
	Fields         map[string][]string // what was posted, to send again
}

// askHandOn stops a change of owner that would hide the task from the person
// making it, who could then not undo it, until they have confirmed it
// (anyway=1). It reports whether it answered the request.
func (f *feature) askHandOn(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task, owner int64, cancel string) bool {
	if owner == u.ID || !task.AssignedTo(u.ID) || len(task.Assignees) != 1 || r.PostFormValue("anyway") == "1" {
		return false
	}
	var ids []int64
	if owner != 0 {
		ids = []int64{owner}
	}
	return f.askHandOnMany(w, r, u, task, ids, cancel)
}

func (f *feature) askHandOnMany(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task, ids []int64, cancel string) bool {
	if slices.Contains(ids, u.ID) || !task.AssignedTo(u.ID) || r.PostFormValue("anyway") == "1" {
		return false
	}
	keeps, err := f.store.SeesUnassigned(r.Context(), u, task.ID)
	if err != nil {
		f.fail(w, r, u, err)
		return true
	}
	if keeps {
		return false
	}
	var names []string
	for _, id := range ids {
		person, err := f.store.UserByID(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) || err == nil && !person.Active && !task.AssignedTo(id) {
			return false // the change will be refused
		}
		if err != nil {
			f.fail(w, r, u, err)
			return true
		}
		names = append(names, person.Name)
	}
	d := confirmData{
		Task: task, To: strings.Join(names, ", "),
		Action: r.URL.Path, Cancel: cancel, Fields: r.PostForm,
	}
	f.views.Render(w, r, u, "handon.html", core.Page{
		Title: "Hand on " + task.Key() + "?", Nav: "tasks", Data: d, Status: http.StatusConflict,
	})
	return true
}

// askFirst stops "done" on a task with open subtasks until the person has said
// to finish it anyway (anyway=1). It reports whether it answered the request:
// with the question, or with an error.
func (f *feature) askFirst(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task, cancel string) bool {
	if task.Status == "done" || task.Subtasks == task.SubtasksDone || r.PostFormValue("anyway") == "1" {
		return false
	}
	subtasks, err := f.store.Subtasks(r.Context(), u, task.ID)
	if err != nil {
		f.fail(w, r, u, err)
		return true
	}
	d := confirmData{Task: task, Action: r.URL.Path, Cancel: cancel, Fields: r.PostForm}
	for _, s := range subtasks {
		if s.Open() {
			d.Open = append(d.Open, s)
		}
	}
	f.views.Render(w, r, u, "finish.html", core.Page{
		Title: "Finish " + task.Key() + "?", Nav: "tasks", Data: d, Status: http.StatusConflict,
	})
	return true
}
