// Package home: UpNext, UpNotices and UpLinks.
//
// The five app links are seeded once by the first migration, so nothing here
// seeds them again: links an admin removes stay removed.
package home

import (
	"embed"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static/*.css static/*.js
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
	app.Static("home", static)
	h := &handler{app: app, store: store.New(app), views: app.Views(files, "templates/*.html")}

	app.Page("GET /{$}", h.next)
	app.Page("GET "+weekURL, h.weekPage)
	app.Page("POST "+weekURL, h.saveWeek)
	app.Page("POST /now/{id}/start", h.start)
	app.Page("POST /now/{id}/stuck", h.stuck)

	app.Page("GET /notices", h.notices)
	app.AdminPage("POST /notices", h.addNotice)
	app.AdminPage("GET /notices/{id}", h.noticePage)
	app.AdminPage("POST /notices/{id}", h.editNotice)
	app.AdminPage("POST /notices/{id}/pin", h.pinNotice)
	app.AdminPage("POST /notices/{id}/expire", h.expireNotice)
	app.AdminPage("POST /notices/{id}/delete", h.deleteNotice)

	app.Page("GET /links", h.links)
	app.AdminPage("POST /links", h.addLink)
	app.AdminPage("POST /links/{id}", h.editLink)
	app.AdminPage("POST /links/{id}/move", h.moveLink)
	app.AdminPage("POST /links/{id}/delete", h.deleteLink)
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// oneLine tidies a title or name: no control characters, single spaces.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func (h *handler) redirect(w http.ResponseWriter, r *http.Request, to, kind, message string) {
	h.app.Flash(w, kind, message)
	http.Redirect(w, r, to, http.StatusSeeOther)
}
