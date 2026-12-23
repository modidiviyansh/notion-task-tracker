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
	Rows    []editable
	MoreURL string
}

type boardData struct {
	Columns             []boardColumn
	Views               []navLink
	Tabs                []navLink
	Projects            []store.Project
	People              []core.User // leads only
	ProjectID, PersonID int64
	FilterCount         int
	Here                string // where a status change returns to
}

func (f *feature) board(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	q := r.URL.Query()
	d := boardData{ProjectID: number(q.Get("project")), Here: r.URL.RequestURI()}
	team, err := f.store.ActiveUsers(ctx)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if u.IsLead() {
		d.PersonID, d.People = number(q.Get("person")), team
	}
	if d.Projects, err = f.store.Projects(ctx, false); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.ProjectID != 0 {
		d.FilterCount++
	}
	if d.PersonID != 0 {
		d.FilterCount++
	}

	boardFilter := store.Filter{ProjectID: d.ProjectID, AssigneeID: d.PersonID}
	if u.IsLead() && q.Get("view") == "mine" && d.PersonID == 0 {
		boardFilter.AssigneeID = u.ID
	}

	columns, err := f.store.Board(ctx, u, boardFilter)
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
		if u.IsLead() && q.Get("view") == "mine" && d.PersonID == 0 {
			more.Set("view", "mine")
		}
		d.Columns = append(d.Columns, boardColumn{c, editablesWith(c.Tasks, team, d.Here, d.ProjectID == 0, false), "/tasks?" + more.Encode()})
	}

	if u.IsLead() {
		d.Views = []navLink{
			{Label: "Mine", URL: withQuery(url.Values{}, map[string]string{"view": "mine", "project": q.Get("project")}), Current: false},
			{Label: "Team", URL: withQuery(url.Values{}, map[string]string{"project": q.Get("project"), "person": q.Get("person")}), Current: false},
			{Label: "Board", URL: d.Here, Current: true},
		}
	} else {
		d.Views = []navLink{
			{Label: "Mine", URL: withQuery(url.Values{}, map[string]string{"project": q.Get("project")}), Current: false},
			{Label: "Board", URL: d.Here, Current: true},
		}
	}
	for _, t := range tabs {
		if t.Tab == store.TabMine || (t.leadOnly && !u.IsLead()) {
			continue
		}
		d.Tabs = append(d.Tabs, navLink{Label: t.Label, URL: keep(q, t.Tab)})
	}

	f.views.Render(w, r, u, "board.html", core.Page{Title: "UpProjects · Board", Nav: "board", Data: d})
}
