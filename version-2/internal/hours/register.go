// Package hours: UpHours. A person logs time against tasks they can see,
// submits a week, and an admin or a team manager (core.Decides says whose)
// approves it or sends it back. A submitted or approved week is locked. Every
// write checks its rules and changes the row in one write transaction.
package hours

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strconv"

	"updesk/internal/core"
)

//go:embed templates/*.html static/*.css
var files embed.FS

type handler struct {
	app   *core.App
	views *core.Views
}

// Register adds the routes of UpHours.
func Register(app *core.App) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("hours", static)
	h := &handler{app: app}
	h.views = app.ViewsFunc(files, funcs, "templates/*.html")

	app.Page("GET /hours", h.hours)
	app.Page("POST /hours", h.add)
	app.Page("POST /hours/day", h.saveDay)
	app.Page("POST /hours/submit", h.submit)
	app.Page("POST /hours/{id}/delete", h.remove)

	app.LeadPage("GET /hours/approvals", h.queue)
	app.LeadPage("GET /hours/approvals/{user}/{week}", h.review)
	app.LeadPage("POST /hours/approvals/{user}/{week}/approve", h.approve)
	app.LeadPage("POST /hours/approvals/{user}/{week}/reject", h.reject)
	app.AdminPage("GET /hours/export", h.export)
}

// refusal is a message for the person who asked, not a fault.
type refusal string

func (e refusal) Error() string { return string(e) }

var errNotFound = errors.New("not found")

// done reports the outcome of a change and goes back.
func (h *handler) done(w http.ResponseWriter, r *http.Request, u *core.User, back, ok string, err error) {
	var no refusal
	switch {
	case err == nil:
		h.app.Flash(w, "ok", ok)
	case errors.As(err, &no):
		h.app.Flash(w, "error", string(no))
	case errors.Is(err, errNotFound):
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
