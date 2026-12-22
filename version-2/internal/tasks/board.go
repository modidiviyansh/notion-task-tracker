package tasks

import (
	"net/http"
	"net/url"
	"strconv"

	"updesk/internal/core"
	"updesk/internal/store"
)

type boardColumn struct {
	store.Column
	MoreURL string
}

type boardData struct {
	Columns             []boardColumn
	Projects            []store.Project
	People              []core.User // admins only
	ProjectID, PersonID int64
	Here                string // where a status change returns to
}

func (f *feature) board(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	q := r.URL.Query()
	d := boardData{ProjectID: number(q.Get("project")), Here: r.URL.RequestURI()}
	if u.IsAdmin() {
		d.PersonID = number(q.Get("person"))
		people, err := f.store.ActiveUsers(ctx)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
		d.People = people
	}
	var err error
	if d.Projects, err = f.store.Projects(ctx, false); err != nil {
		f.fail(w, r, u, err)
		return
	}
	columns, err := f.store.Board(ctx, u, store.Filter{ProjectID: d.ProjectID, AssigneeID: d.PersonID})
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	for _, c := range columns {
		more := url.Values{"tab": {string(store.TabAll)}, "status": {c.Status}}
		if c.Status == "done" {
			more = url.Values{"tab": {string(store.TabShipped)}}
		}
		if d.ProjectID != 0 {
			more.Set("project", strconv.FormatInt(d.ProjectID, 10))
		}
		if d.PersonID != 0 {
			more.Set("person", strconv.FormatInt(d.PersonID, 10))
		}
		d.Columns = append(d.Columns, boardColumn{c, "/tasks?" + more.Encode()})
	}
	f.views.Render(w, r, u, "board.html", core.Page{Title: "UpBoard", Nav: "board", Data: d})
}

// setStatus moves a task: the board, its cards' menus and the subtask ticks.
func (f *feature) setStatus(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	err := f.store.SetStatus(r.Context(), u, id, r.PostFormValue("status"))
	f.done(w, r, u, returnTo(r, taskPath(id)), err)
}
