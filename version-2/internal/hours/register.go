// Package hours: UpHours, the daily diary. A person writes their own day (tasks,
// standups, meetings and other work), saves it as a draft and submits it, which
// locks it. An admin or a team manager (core.Decides says whose) approves a
// week's submitted days together or sends them back. Every write checks its
// rules and changes the rows in one write transaction.
package hours

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strconv"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static/*
var files embed.FS

type handler struct {
	app   *core.App
	store *store.Store
	views *core.Views
}

// Register adds the routes of UpHours.
func Register(app *core.App) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("hours", static)
	h := &handler{app: app, store: store.New(app)}
	h.views = app.ViewsFunc(files, funcs, "templates/*.html")

	app.Page("GET /hours", h.hours)
	app.Page("POST /hours", h.add)
	app.Page("GET /hours/day", h.day) // a reload after a form came back
	app.Page("POST /hours/day", h.saveDay)
	app.Page("POST /hours/reopen", h.reopen)
	app.Page("POST /hours/meetings/{id}", h.minutesForm)

	app.LeadPage("GET /hours/team", h.team)
	app.LeadPage("GET /hours/approvals", h.queue)
	app.LeadPage("GET /hours/approvals/{user}/{week}", h.review)
	app.LeadPage("POST /hours/approvals/{user}/{week}/approve", h.approve)
	app.LeadPage("POST /hours/approvals/{user}/{week}/reject", h.reject)
	app.AdminPage("GET /hours/export", h.export)
}

var errNotFound = errors.New("not found")

// done reports the outcome of a change and goes back.
func (h *handler) done(w http.ResponseWriter, r *http.Request, u *core.User, back, ok string, err error) {
	var no store.InputError
	switch {
	case err == nil:
		h.app.Flash(w, "ok", ok)
	case errors.As(err, &no):
		h.app.Flash(w, "error", string(no))
	case errors.Is(err, errNotFound), errors.Is(err, store.ErrNotFound):
		h.app.NotFound(w, r, u)
		return
	default:
		h.app.ServerError(w, r, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// id reads a positive number, or 0.
func id(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
