// Package analytics: Uplytics. Members see their own numbers; admins and team
// managers also see the team's.
package analytics

import (
	"embed"
	"io/fs"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static/*.css
var files embed.FS

type handler struct {
	app   *core.App
	store *store.Store
	views *core.Views
}

// Register adds the routes of this feature.
func Register(app *core.App) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("analytics", static)
	h := &handler{app: app, store: store.New(app), views: app.Views(files, "templates/*.html")}
	app.Page("GET /analytics", h.page)
}
