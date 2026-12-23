package projects

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

type templateForm struct {
	Open      bool
	Error     string
	Name      string
	Title     string
	Body      string
	Priority  int
	ProjectID int64
	Subtasks  string
}

type templatesData struct {
	Templates []store.Template
	Projects  []store.Project
	Form      templateForm
}

func (f *feature) templates(w http.ResponseWriter, r *http.Request, u *core.User) {
	f.renderTemplates(w, r, u, templateForm{})
}

func (f *feature) renderTemplates(w http.ResponseWriter, r *http.Request, u *core.User, form templateForm) {
	ctx := r.Context()
	list, err := f.store.Templates(ctx, u)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	var projects []store.Project
	if u.IsLead() {
		projects, err = f.store.Projects(ctx, false)
		if err != nil {
			f.fail(w, r, u, err)
			return
		}
	}
	status := http.StatusOK
	if form.Error != "" {
		status = http.StatusBadRequest
	}
	f.views.Render(w, r, u, "templates.html", core.Page{
		Title:  "Templates",
		Nav:    "projects",
		Status: status,
		Data: templatesData{
			Templates: list,
			Projects:  projects,
			Form:      form,
		},
	})
}

func (f *feature) createTemplate(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.IsLead() {
		f.app.Forbidden(w, r, u)
		return
	}
	ctx := r.Context()

	// Another screen posts "task" and "name" to save an existing task as a template.
	if r.PostForm.Has("task") {
		taskID := number(r.PostFormValue("task"))
		if taskID == 0 {
			f.app.NotFound(w, r, u)
			return
		}
		name := r.PostFormValue("name")
		back := returnTo(r, taskPath(taskID))
		tplID, err := f.store.SaveAsTemplate(ctx, u, taskID, name)
		var in store.InputError
		switch {
		case err == nil:
			msg := "Saved as template."
			if tpl, tErr := f.store.TemplateByID(ctx, u, tplID); tErr == nil {
				msg = `Saved template "` + tpl.Name + `".`
			}
			f.app.Flash(w, "ok", msg)
			http.Redirect(w, r, back, http.StatusSeeOther)
		case errors.As(err, &in):
			f.app.Flash(w, "error", string(in))
			http.Redirect(w, r, back, http.StatusSeeOther)
		default:
			f.fail(w, r, u, err)
		}
		return
	}

	// Blank form on /templates.
	name := r.PostFormValue("name")
	title := r.PostFormValue("title")
	body := r.PostFormValue("body")
	subRaw := r.PostFormValue("subtasks")
	pri := priorityOf(r.PostFormValue("priority"))
	projID := number(r.PostFormValue("project"))

	_, err := f.store.CreateTemplate(ctx, u, store.NewTemplate{
		Name:      name,
		Title:     title,
		Body:      body,
		Priority:  pri,
		ProjectID: projID,
		Subtasks:  strings.Split(strings.ReplaceAll(subRaw, "\r\n", "\n"), "\n"),
	})
	var in store.InputError
	if errors.As(err, &in) {
		f.renderTemplates(w, r, u, templateForm{
			Open:      true,
			Error:     string(in),
			Name:      name,
			Title:     title,
			Body:      body,
			Priority:  pri,
			ProjectID: projID,
			Subtasks:  subRaw,
		})
		return
	}
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	f.app.Flash(w, "ok", "Template created.")
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func (f *feature) useTemplate(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	if id == 0 {
		f.app.NotFound(w, r, u)
		return
	}
	taskID, err := f.store.CreateFromTemplate(r.Context(), u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	f.app.Flash(w, "ok", "Created "+core.Key(taskID)+" from template.")
	http.Redirect(w, r, taskPath(taskID), http.StatusSeeOther)
}

func (f *feature) deleteTemplate(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	if id == 0 {
		f.app.NotFound(w, r, u)
		return
	}
	if err := f.store.DeleteTemplate(r.Context(), u, id); err != nil {
		f.fail(w, r, u, err)
		return
	}
	f.app.Flash(w, "ok", "Template deleted.")
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func priorityOf(s string) int {
	if s == "" {
		return 0
	}
	p, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return p
}
