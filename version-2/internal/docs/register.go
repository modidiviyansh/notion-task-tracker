// Package docs is UpDocs: a shared tree of Markdown pages with search, history
// and UP-12 links to tasks. Every signed-in person may read and write every
// page; only admins delete. Task titles shown beside a page come from store, so
// the task visibility rule still holds.
package docs

import (
	"embed"
	"io/fs"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html
var templates embed.FS

//go:embed static
var static embed.FS

type docs struct {
	app   *core.App
	tasks *store.Store
	views *core.Views
}

// Register adds the UpDocs routes.
func Register(app *core.App) {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	app.Static("docs", files)
	d := &docs{app: app, tasks: store.New(app), views: app.Views(templates, "templates/*.html")}

	app.Page("GET /docs", d.list)
	app.Page("GET /docs/new", d.newForm)
	app.Page("POST /docs", d.create)
	app.Page("POST /docs/preview", d.preview)
	app.Page("GET /docs/{id}", d.view)
	app.Page("GET /docs/{id}/edit", d.editForm)
	app.Page("POST /docs/{id}", d.update)
	app.Page("POST /docs/{id}/archive", d.archive)
	app.AdminPage("POST /docs/{id}/delete", d.remove)
	app.Page("GET /docs/{id}/history", d.history)
	app.Page("GET /docs/{id}/history/{rev}", d.revision)
	app.Page("POST /docs/{id}/history/{rev}/restore", d.restore)
}
