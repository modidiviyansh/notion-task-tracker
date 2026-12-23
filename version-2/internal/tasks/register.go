// Package tasks: UpBoard, UpTasks, the task page, quick add and the calendar.
//
// Who may see a task is decided by store alone. The few queries made here (the
// calendar, hours and documents) join on store.Visible or run only after
// store.Get has said yes.
package tasks

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"
	"sync"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

type bodyUndo struct {
	userID, taskID int64
	value, from    string
}

type feature struct {
	app   *core.App
	store *store.Store
	views *core.Views

	undoMu    sync.Mutex
	bodyUndos map[string]bodyUndo
	undoOrder []string
}

// Register adds the routes of this feature.
func Register(app *core.App) {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	app.Static("tasks", static)
	f := &feature{app: app, store: store.New(app)}
	f.views = app.ViewsFunc(templateFiles, template.FuncMap{
		"late": lateLabel,
		"weekday": func(day string) string {
			t, err := core.ParseDay(day)
			if err != nil {
				return ""
			}
			return t.Format("Mon ") + core.FormatDate(day, app.Now())
		},
		"deliveryclass": deliveryClass,
	}, "templates/*.html")

	app.Page("GET /tasks", f.list)
	app.Page("GET /board", f.board)
	app.Page("GET /tasks/new", f.newForm)
	app.Page("POST /tasks", f.create)
	app.Page("POST /tasks/quick", f.quick)
	app.Page("GET /tasks/preview", f.preview)
	app.Page("GET /tasks/{id}", f.show)
	app.Page("POST /tasks/{id}", f.update)
	app.Page("POST /tasks/{id}/status", f.setStatus)
	app.Page("POST /tasks/{id}/set", f.set)
	app.Page("POST /tasks/{id}/subtasks", f.addSubtask)
	app.Page("POST /tasks/{id}/comments", f.addComment)
	app.AdminPage("POST /tasks/{id}/delete", f.remove)
}

// fail answers an error from the store.
func (f *feature) fail(w http.ResponseWriter, r *http.Request, u *core.User, err error) {
	var in store.InputError
	switch {
	case errors.Is(err, store.ErrNotFound):
		f.app.NotFound(w, r, u)
	case errors.Is(err, store.ErrForbidden):
		f.app.Forbidden(w, r, u)
	case errors.As(err, &in):
		f.app.BadRequest(w, r, u, string(in))
	default:
		f.app.ServerError(w, r, err)
	}
}

// done finishes a change: it returns to back, with the store's complaint if the
// input was wrong.
func (f *feature) done(w http.ResponseWriter, r *http.Request, u *core.User, back string, err error) {
	var in store.InputError
	switch {
	case err == nil:
	case errors.As(err, &in):
		f.app.Flash(w, "error", string(in))
	case errors.Is(err, store.ErrHasHours):
		f.app.Flash(w, "error", "Hours are logged on this task, so it cannot be deleted. Archive it instead.")
	default:
		f.fail(w, r, u, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// pathID is the {id} of the route, or 0 (which no task has).
func pathID(r *http.Request) int64 {
	return number(r.PathValue("id"))
}

// number reads a positive id; anything else is 0.
func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func taskPath(id int64) string { return "/tasks/" + strconv.FormatInt(id, 10) }

// returnTo is the form's "next" field when it is a local path, else fallback.
func returnTo(r *http.Request, fallback string) string {
	if next := r.PostFormValue("next"); next != "" {
		return core.SafeNext(next)
	}
	return fallback
}

func (f *feature) saveBodyUndo(userID, taskID int64, value, from string) string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	tok := "@undo:" + hex.EncodeToString(raw[:])
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	if f.bodyUndos == nil {
		f.bodyUndos = map[string]bodyUndo{}
	}
	if len(f.undoOrder) >= 32 {
		delete(f.bodyUndos, f.undoOrder[0])
		f.undoOrder = f.undoOrder[1:]
	}
	f.bodyUndos[tok] = bodyUndo{userID: userID, taskID: taskID, value: value, from: from}
	f.undoOrder = append(f.undoOrder, tok)
	return tok
}

func (f *feature) takeBodyUndo(userID, taskID int64, tok string) (value, from string, ok bool) {
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	e, found := f.bodyUndos[tok]
	if !found || e.userID != userID || e.taskID != taskID {
		return "", "", false
	}
	delete(f.bodyUndos, tok)
	return e.value, e.from, true
}

func lateLabel(days int) string {
	if days == 1 {
		return "1 day late"
	}
	return strconv.Itoa(days) + " days late"
}

func deliveryClass(t store.Task) string {
	switch {
	case t.DaysLate > 0:
		return "pill-bad"
	case t.Delivery == "On time":
		return "pill-ok"
	case t.Delivery == "On track":
		return "pill-info"
	}
	return ""
}
