// Package search provides Ctrl+K quick search and /search across tasks,
// documents, app links and (for leads) people.
package search

import (
	"embed"
	"net/http"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

type feature struct {
	app   *core.App
	store *store.Store
	views *core.Views
}

// Register adds the search and assignee picker routes.
func Register(app *core.App) {
	f := &feature{
		app:   app,
		store: store.New(app),
		views: app.Views(templateFiles, "templates/*.html"),
	}
	app.Page("GET /search", f.page)
	app.Page("GET /search/assignees", f.assignees)
}

func (f *feature) fail(w http.ResponseWriter, r *http.Request, err error) {
	f.app.ServerError(w, r, err)
}
