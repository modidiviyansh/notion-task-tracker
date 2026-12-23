// Package projects: project pages (/projects, /projects/{id}) and task
// templates (/templates). All task and project visibility is enforced in store.
package projects

import (
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static
var files embed.FS

type feature struct {
	app   *core.App
	store *store.Store
	views *core.Views
}

// Register adds the project and template routes to app.
func Register(app *core.App) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("projects", static)

	f := &feature{app: app, store: store.New(app)}
	f.views = app.ViewsFunc(files, template.FuncMap{
		"late": lateLabel,
		"dueText": func(t store.Task) string {
			if !t.Open() && t.CompletedAt != "" {
				return core.FormatDate(t.CompletedAt, app.Now())
			}
			if t.Overdue {
				return lateLabel(t.DaysLate)
			}
			if t.DueDate == "" {
				return ""
			}
			if t.DueDate == app.Today() {
				return "Today"
			}
			return core.FormatDate(t.DueDate, app.Now())
		},
		"isTargetLate": func(targetDate string, openCount int) bool {
			return targetDate != "" && openCount > 0 && targetDate < app.Today()
		},
	}, "templates/*.html")

	app.Page("GET /projects", f.list)
	app.Page("GET /projects/{id}", f.show)
	app.LeadPage("POST /projects/{id}", f.update)

	app.Page("GET /templates", f.templates)
	app.Page("POST /templates", f.createTemplate)
	app.Page("POST /templates/{id}/use", f.useTemplate)
	app.LeadPage("POST /templates/{id}/delete", f.deleteTemplate)
}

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

func pathID(r *http.Request) int64 {
	return number(r.PathValue("id"))
}

func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func projectPath(id int64) string { return "/projects/" + strconv.FormatInt(id, 10) }
func taskPath(id int64) string    { return "/tasks/" + strconv.FormatInt(id, 10) }

func returnTo(r *http.Request, fallback string) string {
	if next := r.PostFormValue("next"); next != "" {
		return core.SafeNext(next)
	}
	return fallback
}

func lateLabel(days int) string {
	if days == 1 {
		return "1 day late"
	}
	return strconv.Itoa(days) + " days late"
}
