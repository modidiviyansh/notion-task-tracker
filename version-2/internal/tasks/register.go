// Package tasks: UpBoard, UpProjects, the task page, quick add and the calendar.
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
	"slices"
	"strconv"
	"sync"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

const (
	maxUndoBytes     = 2 << 20 // 2 MiB total heap cap for server-side undo tokens
	maxUndoCount     = 64
	maxBulkUndoCount = 64
	maxBulkUndoItems = 2000
)

type undoEntry struct {
	userID, taskID int64
	field          string
	value, from    string
	bytes          int
}

type bulkUndoEntry struct {
	userID int64
	items  []store.UndoItem
}

type feature struct {
	app   *core.App
	store *store.Store
	views *core.Views

	undoMu        sync.Mutex
	undos         map[string]undoEntry
	undoOrder     []string
	undoBytes     int
	bulkUndos     map[string]bulkUndoEntry
	bulkOrder     []string
	bulkUndoItems int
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
		"duelabel": func(day string) string {
			if day == "" {
				return ""
			}
			if day == app.Today() {
				return "Today"
			}
			return core.FormatDate(day, app.Now())
		},
		"deliveryclass": deliveryClass,
		"repeats":       func() []string { return core.Repeats },
		"repeatlabel":   core.RepeatLabel,
	}, "templates/*.html")

	app.Page("GET /tasks", f.list)
	app.Page("GET /board", f.board)
	app.Page("GET /tasks/new", f.newForm)
	app.Page("POST /tasks", f.create)
	app.Page("POST /tasks/quick", f.quick)
	app.Page("POST /tasks/bulk", f.bulk)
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

func (f *feature) saveUndo(userID, taskID int64, field, value, from string) string {
	size := len(value) + len(from)
	if size > maxUndoBytes {
		return ""
	}
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	tok := "@undo:" + hex.EncodeToString(raw[:])
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	if f.undos == nil {
		f.undos = map[string]undoEntry{}
	}
	for len(f.undoOrder) >= maxUndoCount || (len(f.undoOrder) > 0 && f.undoBytes+size > maxUndoBytes) {
		old := f.undoOrder[0]
		copy(f.undoOrder, f.undoOrder[1:])
		f.undoOrder[len(f.undoOrder)-1] = ""
		f.undoOrder = f.undoOrder[:len(f.undoOrder)-1]
		if e, ok := f.undos[old]; ok {
			f.undoBytes -= e.bytes
			delete(f.undos, old)
		}
	}
	f.undos[tok] = undoEntry{userID: userID, taskID: taskID, field: field, value: value, from: from, bytes: size}
	f.undoOrder = append(f.undoOrder, tok)
	f.undoBytes += size
	return tok
}

func (f *feature) takeUndo(userID, taskID int64, field, tok string) (value, from string, ok bool) {
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	e, found := f.undos[tok]
	if !found || e.userID != userID || e.taskID != taskID || e.field != field {
		return "", "", false
	}
	f.undoBytes -= e.bytes
	delete(f.undos, tok)
	if idx := slices.Index(f.undoOrder, tok); idx >= 0 {
		f.undoOrder = slices.Delete(f.undoOrder, idx, idx+1)
	}
	return e.value, e.from, true
}

func (f *feature) saveBulkUndo(userID int64, items []store.UndoItem) string {
	if len(items) == 0 || len(items) > maxBulkUndoItems {
		return ""
	}
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	tok := "@bulk:" + hex.EncodeToString(raw[:])
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	if f.bulkUndos == nil {
		f.bulkUndos = map[string]bulkUndoEntry{}
	}
	for len(f.bulkOrder) >= maxBulkUndoCount || (len(f.bulkOrder) > 0 && f.bulkUndoItems+len(items) > maxBulkUndoItems) {
		old := f.bulkOrder[0]
		copy(f.bulkOrder, f.bulkOrder[1:])
		f.bulkOrder[len(f.bulkOrder)-1] = ""
		f.bulkOrder = f.bulkOrder[:len(f.bulkOrder)-1]
		if e, ok := f.bulkUndos[old]; ok {
			f.bulkUndoItems -= len(e.items)
			delete(f.bulkUndos, old)
		}
	}
	f.bulkUndos[tok] = bulkUndoEntry{userID: userID, items: slices.Clone(items)}
	f.bulkOrder = append(f.bulkOrder, tok)
	f.bulkUndoItems += len(items)
	return tok
}

func (f *feature) takeBulkUndo(userID int64, tok string) ([]store.UndoItem, bool) {
	f.undoMu.Lock()
	defer f.undoMu.Unlock()
	e, found := f.bulkUndos[tok]
	if !found || e.userID != userID {
		return nil, false
	}
	f.bulkUndoItems -= len(e.items)
	delete(f.bulkUndos, tok)
	if idx := slices.Index(f.bulkOrder, tok); idx >= 0 {
		f.bulkOrder = slices.Delete(f.bulkOrder, idx, idx+1)
	}
	return e.items, true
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
