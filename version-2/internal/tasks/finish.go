package tasks

// A main task is not finished without hours (store.NoHours). Every way of
// finishing one passes askFinish, whose screen asks for them, warns about open
// subtasks in the same go, and sends the original form again with the answer.

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

type finishData struct {
	Task             store.Task
	Open             []store.Task // the open subtasks
	Action, Cancel   string
	Fields           url.Values // the original form, to send again
	Ask              bool       // ask for the hours
	Hours, Note, Day string     // as typed
	Error            string
	Locked           string // store.DaySubmitted or DayApproved, when Day takes no changes
	Back             string // where reopening Day returns to
	Others           string // who has not logged hours, when the person is not one of them
	NoOwner          bool
}

// askFinish stands between a posted form and marking task done. It returns the
// time to log with the change, if any was given. answered means that it has
// replied itself, with the finish screen or an error, and nothing is to be done.
func (f *feature) askFinish(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task, cancel string) (log *store.TimeLog, answered bool) {
	if task.Status == "done" {
		return nil, false
	}
	needs, err := f.store.NeedsHours(r.Context(), u, task.ID)
	if err != nil {
		f.fail(w, r, u, err)
		return nil, true
	}
	given := r.PostForm.Has("log_hours")
	warn := task.Subtasks != task.SubtasksDone && r.PostFormValue("anyway") != "1"
	ask := func(message string, status int) (*store.TimeLog, bool) {
		f.finishScreen(w, r, u, task, r.URL.Path, cancel, r.PostForm, message, status)
		return nil, true
	}
	if !given {
		if needs || warn {
			return ask("", http.StatusConflict)
		}
		return nil, false
	}
	minutes, ok := dates.ParseHours(r.PostFormValue("log_hours"))
	if !ok {
		return ask("Write hours like 1.5 or 1:30, up to 24.", http.StatusBadRequest)
	}
	if warn {
		return ask("", http.StatusConflict)
	}
	return &store.TimeLog{Day: r.PostFormValue("log_day"), Minutes: minutes, Note: r.PostFormValue("log_note")}, false
}

// alreadyDone is true when hours came with a request to finish a task that
// somebody, perhaps an earlier click, has finished. They are not logged again.
func alreadyDone(r *http.Request, task store.Task) bool {
	return task.Status == "done" && r.PostForm.Has("log_hours")
}

// finishForm is the finish screen as a page of its own: GET /tasks/{id}/finish,
// with next, and draft for what had been typed before a day was reopened.
func (f *feature) finishForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	task, err := f.store.Get(r.Context(), u, pathID(r))
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	q := r.URL.Query()
	back := taskPath(task.ID)
	if next := q.Get("next"); next != "" {
		back = core.SafeNext(next)
	}
	if task.Status == "done" {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	action, fields := taskPath(task.ID)+"/status", url.Values{"status": {"done"}, "next": {back}}
	if value, from, ok := f.peekUndo(u.ID, task.ID, "finish", q.Get("draft")); ok {
		if typed, err := url.ParseQuery(value); err == nil {
			action, fields = from, typed
		}
	}
	f.finishScreen(w, r, u, task, action, back, fields, "", http.StatusOK)
}

// finishScreen draws finish.html. fields is the original form, with whatever has
// been typed into the screen itself (log_hours, log_note, log_day).
func (f *feature) finishScreen(w http.ResponseWriter, r *http.Request, u *core.User, task store.Task,
	action, cancel string, fields url.Values, message string, status int) {
	ctx := r.Context()
	needs, err := f.store.NeedsHours(ctx, u, task.ID)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	d := finishData{
		Task: task, Action: action, Cancel: cancel, Fields: url.Values{}, Error: message,
		Ask:   needs || fields.Has("log_hours"),
		Hours: fields.Get("log_hours"), Note: fields.Get("log_note"), Day: fields.Get("log_day"),
	}
	for name, values := range fields {
		if name != "anyway" && !strings.HasPrefix(name, "log_") {
			d.Fields[name] = values
		}
	}
	if task.Subtasks != task.SubtasksDone {
		subtasks, err := f.store.Subtasks(ctx, u, task.ID)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		d.Open = slices.DeleteFunc(subtasks, func(s store.Task) bool { return !s.Open() })
	}
	if needs && !task.AssignedTo(u.ID) {
		var names []string
		for _, p := range task.Assignees {
			names = append(names, p.Name)
		}
		d.Others, d.NoOwner = strings.Join(names, " and "), len(names) == 0
	}
	if d.Ask {
		if d.Day == "" {
			d.Day = f.app.Today()
		}
		state, err := store.DayStatus(ctx, f.app.RDB, u.ID, d.Day)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		if store.DayLocked(state) {
			d.Locked = state
			// The notice about the day says it already.
			if locked := store.OpenDay(ctx, f.app.RDB, u.ID, d.Day); locked != nil && locked.Error() == d.Error {
				d.Error = ""
			}
		}
		if state == store.DaySubmitted {
			// Keep what was typed, to come back to once the day is open.
			q := url.Values{"next": {cancel}}
			if tok := f.saveUndo(u.ID, task.ID, "finish", fields.Encode(), action); tok != "" {
				q.Set("draft", tok)
			}
			d.Back = taskPath(task.ID) + "/finish?" + q.Encode()
		}
	}
	f.views.Render(w, r, u, "finish.html", core.Page{
		Title: "Finish " + task.Key() + "?", Nav: "tasks", Data: d, Status: status,
	})
}

// withoutHours are the tasks that cannot be finished yet.
func (f *feature) withoutHours(r *http.Request, u *core.User, tasks []store.Task) ([]confirmBulkTask, error) {
	var out []confirmBulkTask
	for _, t := range tasks {
		needs, err := f.store.NeedsHours(r.Context(), u, t.ID)
		if err != nil {
			return nil, err
		}
		if needs {
			out = append(out, confirmBulkTask{Task: t})
		}
	}
	return out, nil
}
