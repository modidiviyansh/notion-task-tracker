package tasks

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

// set changes one thing about a task from a list: POST /tasks/{id}/set with
// field (status, priority, due, assignee, assignees, today, repeat, title, body,
// expected, project, or bulk), value and next, a local path to go back to. The page it
// returns to offers to undo. Undo also sends from, the value it takes back: a
// newer one is left alone.
func (f *feature) set(w http.ResponseWriter, r *http.Request, u *core.User) {
	if r.PostFormValue("field") == "bulk" {
		f.undoBulk(w, r, u)
		return
	}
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
	key := task.Key()
	var log *store.TimeLog // hours given on the finish screen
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
		if undo && strings.HasPrefix(value, "@undo:") {
			var ok bool
			value, from, ok = f.takeUndo(u.ID, id, "title", value)
			if !ok {
				err = store.ErrChanged
				break
			}
		} else {
			value = cleanTitle(value)
		}
		message = key + " title updated."
		if undo {
			message = key + " title change undone."
		}
		err = apply(store.Patch{Title: &value}, store.Patch{Title: &from})
	case "body":
		was = unix(task.Body)
		stillBody := task.Body
		hasWasBody := !undo && r.PostForm.Has("was_body") && r.PostFormValue("was_body") != ""
		if undo && strings.HasPrefix(value, "@undo:") {
			var ok bool
			value, from, ok = f.takeUndo(u.ID, id, "body", value)
			if !ok {
				err = store.ErrChanged
				break
			}
		} else {
			value = cleanBody(value)
		}
		const conflictMsg = "Someone else changed the description while you were editing. Nothing is saved yet. " +
			"Your text is below; theirs is shown above it. Merge them, then save again."
		if hasWasBody {
			if seen := r.PostFormValue("was_body"); fingerprint(task.Body) != seen {
				if value != was {
					err = store.InputError(conflictMsg)
				}
				break
			}
		}
		message = key + " description updated."
		if undo {
			message = key + " description change undone."
		}
		if hasWasBody {
			if value == was {
				break
			}
			err = f.store.Update(ctx, u, id, store.Patch{Body: &value, IfStill: &store.Patch{Body: &stillBody}})
			if errors.Is(err, store.ErrChanged) {
				err = store.InputError(conflictMsg)
			}
		} else {
			err = apply(store.Patch{Body: &value}, store.Patch{Body: &from})
		}
	case "status":
		was, message = task.Status, key+" is now "+core.StatusLabel(value)+"."
		// Undo puts an earlier state back, so it asks nothing.
		if value == "done" && !undo {
			var answered bool
			if log, answered = f.askFinish(w, r, u, task, back); answered {
				return
			}
			if alreadyDone(r, task) {
				err = store.InputError(key + " is already Done, so nothing more was logged.")
				break
			}
			if log != nil {
				message += " Logged " + core.FormatMinutes(log.Minutes) + "."
			}
		}
		err = apply(store.Patch{Status: &value, Log: log}, store.Patch{Status: &from})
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
	case "repeat":
		was = task.Repeat
		message = key + " no longer repeats."
		if value != "" {
			message = key + " repeats " + strings.ToLower(core.RepeatLabel(value)) + "."
		}
		err = apply(store.Patch{Repeat: &value}, store.Patch{Repeat: &from})
	case "expected":
		n, ok := dates.ParseSpan(value)
		made, okMade := dates.ParseSpan(from)
		if !ok || !okMade {
			err = store.InputError(badSpan)
			break
		}
		was, value = spanText(task.OwnExpected), spanText(n)
		message = key + " has no expected hours now."
		if n != 0 {
			message = key + " is expected to take " + value + "."
		}
		err = apply(store.Patch{Expected: &n}, store.Patch{Expected: &made})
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
		// A subtask set to "Same as the parent" lands in the parent's project.
		if after, gErr := f.store.Get(ctx, u, id); gErr == nil {
			n, value = after.ProjectID, strconv.FormatInt(after.ProjectID, 10)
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
		wasIDs := make([]int64, len(task.Assignees))
		for i, p := range task.Assignees {
			wasIDs[i] = p.ID
		}
		var ids []int64
		switch {
		case !undo && r.PostForm.Has("was_assignees"):
			ticked := postedIDs(r.PostForm["assignee"])
			seen := postedIDs(strings.Split(r.PostFormValue("was_assignees"), ","))
			ids = slices.Clone(wasIDs)
			if !slices.Equal(ticked, seen) {
				ids = slices.DeleteFunc(ids, func(pid int64) bool {
					return slices.Contains(seen, pid) && !slices.Contains(ticked, pid)
				})
				for _, pid := range ticked {
					if !slices.Contains(seen, pid) && !slices.Contains(ids, pid) {
						ids = append(ids, pid)
					}
				}
			}
		case r.PostForm.Has("assignee"):
			ids = postedIDs(r.PostForm["assignee"])
		case value != "":
			ids = postedIDs(strings.Split(value, ","))
		default:
			ids = []int64{}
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
			err = store.InputError("Pick a task for this week, or take it off.")
			break
		}
		var picked bool
		if picked, err = f.store.Picked(ctx, u, id); err != nil {
			break
		}
		was, message = "0", key+" is out of your week."
		if picked {
			was = "1"
		}
		on := value == "1"
		if value = "0"; on {
			value, message = "1", key+" is in your week."
		}
		err = f.store.SetToday(ctx, u, id, on)
	default:
		err = store.InputError("That cannot be changed from here.")
	}

	var in store.InputError
	switch {
	case log != nil && errors.As(err, &in): // back to the finish screen, as typed
		f.finishScreen(w, r, u, task, r.URL.Path, back, r.PostForm, string(in), http.StatusBadRequest)
		return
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
		uData := core.Undo{Task: id, Field: field, Value: was, From: value, Next: back}
		if (field == "title" || field == "body") && (!f.app.FlashUndoFits(message, uData) || len(was)+len(value) > 1200) {
			if tok := f.saveUndo(u.ID, id, field, was, value); tok != "" {
				uData.Value, uData.From = tok, tok
			}
		}
		f.app.FlashUndo(w, message, uData)
	} else {
		f.app.Flash(w, "ok", "Saved. "+key+" is no longer on your list.")
		if r.PostFormValue("next") == "" {
			back = "/tasks"
		}
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (f *feature) bulk(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	back := returnTo(r, "/tasks")

	rawIDs := r.PostForm["ids"]
	ids := make([]int64, 0, len(rawIDs))
	for _, s := range rawIDs {
		id := number(s)
		if id == 0 {
			f.fail(w, r, u, store.ErrNotFound)
			return
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		f.done(w, r, u, back, store.InputError("Pick at least one task first."))
		return
	}

	var patch store.BulkPatch
	if v := r.PostFormValue("owner"); v != "" {
		owner := number(v)
		if owner == 0 && v != "0" {
			f.done(w, r, u, back, store.InputError("That person is not on the team."))
			return
		}
		patch.Owner = &owner
	}
	if r.PostFormValue("clear_due") == "1" {
		empty := ""
		patch.DueDate = &empty
	} else if v := r.PostFormValue("due"); v != "" {
		patch.DueDate = &v
	}
	if v := r.PostFormValue("priority"); v != "" {
		p := priorityOf(v)
		patch.Priority = &p
	}
	if v := r.PostFormValue("project"); v != "" {
		proj := number(v)
		if proj == 0 && v != "0" {
			f.done(w, r, u, back, store.InputError("There is no such project."))
			return
		}
		patch.ProjectID = &proj
	}
	if v := r.PostFormValue("status"); v != "" {
		patch.Status = &v
	}

	if patch.Owner == nil && patch.DueDate == nil && patch.Priority == nil && patch.ProjectID == nil && patch.Status == nil {
		f.done(w, r, u, back, store.InputError("Choose something to change."))
		return
	}

	tasks, err := f.store.TasksByIDs(ctx, u, ids)
	if err != nil {
		var in store.InputError
		if errors.As(err, &in) {
			f.done(w, r, u, back, err)
			return
		}
		f.fail(w, r, u, err)
		return
	}

	// Without hours nothing changes, so say that before asking anything else.
	if patch.Status != nil && *patch.Status == "done" {
		without, err := f.withoutHours(r, u, tasks)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		if len(without) > 0 {
			f.views.Render(w, r, u, "confirm_bulk.html", core.Page{
				Title: "Hours missing", Nav: "tasks", Status: http.StatusConflict,
				Data: confirmBulkData{Kind: "hours", Tasks: without, Cancel: back},
			})
			return
		}
	}

	if r.PostFormValue("anyway") != "1" {
		if patch.Status != nil && *patch.Status == "done" && f.askFirstBulk(w, r, u, tasks, back) {
			return
		}
		if patch.Owner != nil && f.askHandOnBulk(w, r, u, tasks, *patch.Owner, back) {
			return
		}
	}

	undos, err := f.store.BulkUpdate(ctx, u, ids, patch)
	var in store.InputError
	switch {
	case errors.As(err, &in):
		f.done(w, r, u, back, err)
		return
	case err != nil:
		f.fail(w, r, u, err)
		return
	}
	if len(undos) == 0 {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}

	msg := "Updated " + pluralTasks(len(undos)) + "."
	var firstVisible int64
	for _, item := range undos {
		seen, err := store.CanSee(ctx, f.app.RDB, u, item.TaskID)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		if seen {
			firstVisible = item.TaskID
			break
		}
	}
	if firstVisible != 0 {
		if tok := f.saveBulkUndo(u.ID, undos); tok != "" {
			f.app.FlashUndo(w, msg, core.Undo{Task: firstVisible, Field: "bulk", Value: tok, From: tok, Next: back})
		} else {
			f.app.Flash(w, "ok", msg)
		}
	} else {
		f.app.Flash(w, "ok", "Saved. Those tasks are no longer on your list.")
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (f *feature) undoBulk(w http.ResponseWriter, r *http.Request, u *core.User) {
	back := returnTo(r, "/tasks")
	tok := r.PostFormValue("value")
	items, ok := f.takeBulkUndo(u.ID, tok)
	if !ok {
		f.done(w, r, u, back, store.ErrChanged)
		return
	}
	undone, err := f.store.BulkUndo(r.Context(), u, items)
	if err != nil {
		f.done(w, r, u, back, err)
		return
	}
	f.app.Flash(w, "ok", "Undid changes to "+pluralTasks(undone)+".")
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func pluralTasks(n int) string {
	if n == 1 {
		return "1 task"
	}
	return strconv.Itoa(n) + " tasks"
}

// confirmData asks before a change: "yes" sends the form again with anyway=1.
type confirmData struct {
	Task           store.Task
	To             string // the new owner's name, when handing on; "" for nobody
	Action, Cancel string
	Fields         map[string][]string // what was posted, to send again
}

type confirmBulkTask struct {
	Task store.Task
	Open []store.Task
}

type confirmBulkData struct {
	Kind           string // "finish", "handon" or "hours"
	Tasks          []confirmBulkTask
	To             string
	Action, Cancel string
	Fields         map[string][]string
}

func (f *feature) askFirstBulk(w http.ResponseWriter, r *http.Request, u *core.User, tasks []store.Task, cancel string) bool {
	var waiting []confirmBulkTask
	for _, t := range tasks {
		if t.Status == "done" || t.Subtasks == t.SubtasksDone {
			continue
		}
		subs, err := f.store.Subtasks(r.Context(), u, t.ID)
		if err != nil {
			f.fail(w, r, u, err)
			return true
		}
		var open []store.Task
		for _, s := range subs {
			if s.Open() {
				open = append(open, s)
			}
		}
		if len(open) > 0 {
			waiting = append(waiting, confirmBulkTask{Task: t, Open: open})
		}
	}
	if len(waiting) == 0 {
		return false
	}
	d := confirmBulkData{
		Kind: "finish", Tasks: waiting,
		Action: r.URL.Path, Cancel: cancel, Fields: r.PostForm,
	}
	f.views.Render(w, r, u, "confirm_bulk.html", core.Page{
		Title: "Finish tasks?", Nav: "tasks", Data: d, Status: http.StatusConflict,
	})
	return true
}

func (f *feature) askHandOnBulk(w http.ResponseWriter, r *http.Request, u *core.User, tasks []store.Task, owner int64, cancel string) bool {
	if owner == u.ID {
		return false
	}
	var to string
	if owner != 0 {
		person, err := f.store.UserByID(r.Context(), owner)
		if errors.Is(err, store.ErrNotFound) || err == nil && !person.Active {
			return false // BulkUpdate will refuse
		}
		if err != nil {
			f.fail(w, r, u, err)
			return true
		}
		to = person.Name
	}
	for _, t := range tasks {
		if len(t.Assignees) > 1 {
			return false // BulkUpdate will refuse multi-owner task
		}
	}
	var leaving []confirmBulkTask
	for _, t := range tasks {
		if !t.AssignedTo(u.ID) {
			continue
		}
		keeps, err := f.store.SeesUnassigned(r.Context(), u, t.ID)
		if err != nil {
			f.fail(w, r, u, err)
			return true
		}
		if !keeps {
			leaving = append(leaving, confirmBulkTask{Task: t})
		}
	}
	if len(leaving) == 0 {
		return false
	}
	d := confirmBulkData{
		Kind: "handon", Tasks: leaving, To: to,
		Action: r.URL.Path, Cancel: cancel, Fields: r.PostForm,
	}
	f.views.Render(w, r, u, "confirm_bulk.html", core.Page{
		Title: "Hand tasks on?", Nav: "tasks", Data: d, Status: http.StatusConflict,
	})
	return true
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

func cleanTitle(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cleanBody(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(unix(s), ""), "\x00", "")
}
