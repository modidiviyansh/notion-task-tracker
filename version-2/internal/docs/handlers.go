package docs

import (
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func path(id int64) string { return "/docs/" + strconv.FormatInt(id, 10) }

func (d *docs) render(w http.ResponseWriter, r *http.Request, u *core.User, name, title string, status int, data any) {
	d.views.Render(w, r, u, name, core.Page{Title: title, Nav: "docs", Status: status, Data: data})
}

// fail answers for an error that has no better handling.
func (d *docs) fail(w http.ResponseWriter, r *http.Request, u *core.User, err error) {
	if errors.Is(err, errNotFound) {
		d.app.NotFound(w, r, u)
		return
	}
	d.app.ServerError(w, r, err)
}

type listData struct {
	Query     string
	Archived  bool
	Searching bool
	Hits      []hit
	Rows      []node
	Trail     string // where the first row sits, when a later page starts mid-branch
	Pager     core.Pager
}

func (d *docs) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	data := listData{Query: strings.TrimSpace(q.Get("q")), Archived: q.Get("archived") == "1"}
	if runes := []rune(data.Query); len(runes) > maxQuery {
		data.Query = string(runes[:maxQuery])
	}
	page := core.PageNumber(r)
	var more bool
	if data.Query != "" {
		data.Searching = true
		var err error
		if data.Hits, more, err = d.search(r.Context(), data.Query, data.Archived, page); err != nil {
			d.fail(w, r, u, err)
			return
		}
	} else {
		ix, err := d.index(r.Context())
		if err != nil {
			d.fail(w, r, u, err)
			return
		}
		var all []node
		if data.Archived {
			for _, n := range ix {
				if n.Archived {
					all = append(all, n)
				}
			}
			sortByTitle(all)
		} else {
			all = ix.tree()
		}
		data.Rows, more = slicePage(all, page)
		if !data.Archived && len(data.Rows) > 0 && data.Rows[0].Depth > 0 {
			var names []string
			for _, a := range ix.ancestors(data.Rows[0].ID) {
				names = append(names, a.Title)
			}
			data.Trail = strings.Join(names, " / ")
		}
	}
	data.Pager = core.NewPager(r, more)
	d.render(w, r, u, "list.html", "UpDocs", 0, data)
}

func slicePage(all []node, page int) ([]node, bool) {
	from := min((page-1)*core.PageSize, len(all))
	to := min(from+core.PageSize, len(all))
	return all[from:to], to < len(all)
}

type viewData struct {
	Doc       doc
	HTML      template.HTML
	Ancestors []node
	Children  []node
	Tasks     []store.Ref
	Pager     core.Pager
}

func (d *docs) view(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	page, err := get(ctx, d.app.RDB, number(r.PathValue("id")))
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	ix, err := d.index(ctx)
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	tasks, err := d.mentions(ctx, u, page.ID)
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	data := viewData{Doc: page, HTML: d.app.Markdown(page.Body), Ancestors: ix.ancestors(page.ID), Tasks: tasks}
	var more bool
	data.Children, more = slicePage(ix.children(page.ID), core.PageNumber(r))
	data.Pager = core.NewPager(r, more)
	d.render(w, r, u, "view.html", page.Title, 0, data)
}

type conflict struct {
	Version     int64
	Who, When   string
	Title, Body string
}

type editData struct {
	ID        int64 // 0 for a new page
	Edit      edit
	Parents   []option
	Starters  []starter
	Starter   string
	Problem   string
	Conflict  *conflict
	Preview   template.HTML
	Previewed bool
	Unsaved   bool // the form holds text that is not stored anywhere
}

// editor shows the form holding data.Edit, so nothing typed is ever lost.
func (d *docs) editor(w http.ResponseWriter, r *http.Request, u *core.User, status int, data editData) {
	ix, err := d.index(r.Context())
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	data.Parents = ix.parents(data.ID, data.Edit.Parent, data.Edit.ParentWas)
	title := "New page"
	if data.ID != 0 {
		title = "Edit page"
	} else {
		data.Starters = starters
	}
	d.render(w, r, u, "edit.html", title, status, data)
}

func (d *docs) newForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	data := editData{Starter: r.URL.Query().Get("template")}
	data.Edit.Title, data.Edit.Body = d.startWith(data.Starter)
	data.Edit.Parent = number(r.URL.Query().Get("parent"))
	data.Edit.ParentWas = data.Edit.Parent
	d.editor(w, r, u, 0, data)
}

func (d *docs) editForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	page, err := get(r.Context(), d.app.RDB, number(r.PathValue("id")))
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	d.editor(w, r, u, 0, editData{ID: page.ID, Edit: edit{Title: page.Title, Body: page.Body,
		Parent: page.Parent, ParentWas: page.Parent, Version: page.Version}})
}

func readEdit(r *http.Request) edit {
	return edit{
		Title:     cleanTitle(r.PostFormValue("title")),
		Body:      cleanBody(r.PostFormValue("body")),
		Parent:    number(r.PostFormValue("parent")),
		ParentWas: number(r.PostFormValue("parent_was")),
		Version:   number(r.PostFormValue("version")),
		Over:      number(r.PostFormValue("over")),
	}
}

// conflictFor describes the newer text when it is not the one e started from.
func conflictFor(page doc, e edit) *conflict {
	if page.Version == e.Version || (page.Title == e.Title && page.Body == e.Body) {
		return nil
	}
	return &conflict{Version: page.Version, Who: page.UpdaterName, When: page.UpdatedAt, Title: page.Title, Body: page.Body}
}

// showPreview is the preview button without JavaScript: nothing is stored.
func (d *docs) showPreview(w http.ResponseWriter, r *http.Request, u *core.User, data editData) {
	data.Previewed, data.Unsaved = true, true
	data.Preview = d.app.Markdown(data.Edit.Body)
	d.editor(w, r, u, 0, data)
}

func (d *docs) create(w http.ResponseWriter, r *http.Request, u *core.User) {
	data := editData{Edit: readEdit(r)}
	if r.PostFormValue("preview") != "" {
		d.showPreview(w, r, u, data)
		return
	}
	id, err := d.insert(r.Context(), u, data.Edit)
	var wrong inputError
	switch {
	case errors.As(err, &wrong):
		data.Problem, data.Unsaved = string(wrong), true
		d.editor(w, r, u, http.StatusBadRequest, data)
	case err != nil:
		d.fail(w, r, u, err)
	default:
		d.app.Flash(w, "ok", "Page created.")
		http.Redirect(w, r, path(id), http.StatusSeeOther)
	}
}

func (d *docs) update(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	id := number(r.PathValue("id"))
	data := editData{ID: id, Edit: readEdit(r)}
	previewing := r.PostFormValue("preview") != ""
	var err error
	if !previewing {
		if err = d.save(ctx, u, id, data.Edit); err == nil {
			d.app.Flash(w, "ok", "Saved.")
			http.Redirect(w, r, path(id), http.StatusSeeOther)
			return
		}
	}

	// Whatever went wrong, hand the text back.
	page, gone := get(ctx, d.app.RDB, id)
	if errors.Is(gone, errNotFound) && data.Edit.Body != "" {
		data.ID, data.Edit.Parent, data.Edit.ParentWas = 0, 0, 0
		data.Problem, data.Unsaved = "This page was deleted while you were editing. Save to create it again.", true
		d.editor(w, r, u, http.StatusConflict, data)
		return
	}
	if gone != nil {
		d.fail(w, r, u, gone)
		return
	}
	data.Conflict = conflictFor(page, data.Edit)
	if previewing {
		d.showPreview(w, r, u, data)
		return
	}
	data.Unsaved = true
	var wrong inputError
	switch {
	case errors.Is(err, errStale):
		d.editor(w, r, u, http.StatusConflict, data)
	case errors.As(err, &wrong):
		data.Problem = string(wrong)
		d.editor(w, r, u, http.StatusBadRequest, data)
	default:
		d.fail(w, r, u, err)
	}
}

// preview renders the editor's text for the script.
func (d *docs) preview(w http.ResponseWriter, r *http.Request, u *core.User) {
	body := cleanBody(r.PostFormValue("body"))
	if len([]rune(body)) > maxText {
		http.Error(w, "Too long to preview.", http.StatusRequestEntityTooLarge)
		return
	}
	d.views.Fragment(w, r, "docs-preview", d.app.Markdown(body))
}

func (d *docs) archive(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := number(r.PathValue("id"))
	archived := r.PostFormValue("archived") == "1"
	if err := d.setArchived(r.Context(), id, archived); err != nil {
		d.fail(w, r, u, err)
		return
	}
	if archived {
		d.app.Flash(w, "ok", "Archived. Any sub-pages stay, listed one level up.")
	} else {
		d.app.Flash(w, "ok", "Back in the tree.")
	}
	http.Redirect(w, r, path(id), http.StatusSeeOther)
}

func (d *docs) remove(w http.ResponseWriter, r *http.Request, u *core.User) {
	if err := d.delete(r.Context(), number(r.PathValue("id"))); err != nil {
		d.fail(w, r, u, err)
		return
	}
	d.app.Flash(w, "ok", "Page deleted.")
	http.Redirect(w, r, "/docs", http.StatusSeeOther)
}

type historyData struct {
	Doc       doc
	Revisions []revision
	Keep      int
}

func (d *docs) history(w http.ResponseWriter, r *http.Request, u *core.User) {
	page, err := get(r.Context(), d.app.RDB, number(r.PathValue("id")))
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	revs, err := d.revisions(r.Context(), page.ID)
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	d.render(w, r, u, "history.html", "History: "+page.Title, 0, historyData{page, revs, keepRevisions})
}

type revisionData struct {
	Doc  doc
	Rev  revision
	HTML template.HTML
}

func (d *docs) revision(w http.ResponseWriter, r *http.Request, u *core.User) {
	page, err := get(r.Context(), d.app.RDB, number(r.PathValue("id")))
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	rev, err := getRevision(r.Context(), d.app.RDB, page.ID, number(r.PathValue("rev")))
	if err != nil {
		d.fail(w, r, u, err)
		return
	}
	d.render(w, r, u, "revision.html", "Earlier: "+rev.Title, 0, revisionData{page, rev, d.app.Markdown(rev.Body)})
}

func (d *docs) restore(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, rev := number(r.PathValue("id")), number(r.PathValue("rev"))
	err := d.restoreRevision(r.Context(), u, id, rev, number(r.PostFormValue("version")))
	switch {
	case errors.Is(err, errStale):
		d.app.Flash(w, "error", "Someone saved this page while you were looking. Check the history again, then restore.")
		http.Redirect(w, r, path(id)+"/history", http.StatusSeeOther)
	case err != nil:
		d.fail(w, r, u, err)
	default:
		d.app.Flash(w, "ok", "Restored. The text it replaced is in the history.")
		http.Redirect(w, r, path(id), http.StatusSeeOther)
	}
}
