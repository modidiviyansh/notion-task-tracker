package projects

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	previewTasksPerProject = 5
	maxRecentDone          = 8
)

type projectCard struct {
	store.ProjectProgress
	Rows     []taskRowData
	MoreOpen int
}

type listData struct {
	Items       []projectCard
	TotalOpen   int
	Archived    bool
	HasArchived bool
	Pager       core.Pager
}

type projectFormData struct {
	Submitted   bool
	Editing     bool
	Description string
	TargetDate  string
	Error       string
}

type taskRowData struct {
	store.Task
	Here string
}

type taskGroupData struct {
	Name  string
	Late  bool
	Rows  []taskRowData
	Count int
}

type projectData struct {
	Summary       store.ProjectSummary
	Groups        []taskGroupData
	RecentDone    []taskRowData
	HasMoreDone   bool
	OpenCount     int
	DoneCount     int
	ArchivedCount int
	ActiveCount   int
	LateCount     int
	Shown, Hidden int // open tasks on the page and past its limit
	PercentDone   int
	Form          projectFormData
	Here          string
}

func (f *feature) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	includeArchived := r.URL.Query().Get("archived") == "1"
	page := core.PageNumber(r)

	projects, more, err := f.store.ProjectList(ctx, u, includeArchived, page, core.PageSize)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	hasArchived, err := f.store.HasArchivedProjects(ctx, u)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}

	ids := make([]int64, len(projects))
	totalOpen := 0
	for i, p := range projects {
		ids[i] = p.ID
		totalOpen += p.Open
	}
	previews, err := f.store.ProjectPreviewTasks(ctx, u, ids, previewTasksPerProject)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}

	here := r.URL.RequestURI()
	items := make([]projectCard, len(projects))
	for i, p := range projects {
		tasks := previews[p.ID]
		rows := make([]taskRowData, len(tasks))
		for j, t := range tasks {
			rows[j] = taskRowData{Task: t, Here: here}
		}
		items[i] = projectCard{
			ProjectProgress: p,
			Rows:            rows,
			MoreOpen:        max(0, p.Open-len(tasks)),
		}
	}

	f.views.Render(w, r, u, "list.html", core.Page{
		Title: "Projects",
		Nav:   "projects",
		Data: listData{
			Items:       items,
			TotalOpen:   totalOpen,
			Archived:    includeArchived,
			HasArchived: hasArchived,
			Pager:       core.NewPager(r, more),
		},
	})
}

func (f *feature) show(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	if id == 0 {
		f.app.NotFound(w, r, u)
		return
	}
	summary, err := f.store.ProjectSummary(r.Context(), u, id)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if !u.IsLead() && summary.Total == 0 {
		f.app.NotFound(w, r, u)
		return
	}
	f.renderProject(w, r, u, summary, projectFormData{})
}

func (f *feature) renderProject(w http.ResponseWriter, r *http.Request, u *core.User, summary store.ProjectSummary, form projectFormData) {
	here := projectPath(summary.Project.ID)
	var open, done []store.Task
	for _, t := range summary.Tasks {
		if t.Open() {
			open = append(open, t)
		} else if t.Status == "done" {
			done = append(done, t)
		}
	}

	slices.SortStableFunc(done, func(a, b store.Task) int {
		if c := strings.Compare(b.CompletedAt, a.CompletedAt); c != 0 {
			return c
		}
		if b.ID > a.ID {
			return 1
		}
		if b.ID < a.ID {
			return -1
		}
		return 0
	})
	hasMoreDone := len(done) > maxRecentDone
	done = done[:min(len(done), maxRecentDone)]

	rawGroups := store.GroupTasks(open, f.app.Today())
	groups := make([]taskGroupData, len(rawGroups))
	for i, g := range rawGroups {
		rows := make([]taskRowData, len(g.Tasks))
		for j, t := range g.Tasks {
			rows[j] = taskRowData{Task: t, Here: here}
		}
		groups[i] = taskGroupData{
			Name:  g.Name,
			Late:  g.Name == "Late",
			Rows:  rows,
			Count: len(rows),
		}
	}

	recentRows := make([]taskRowData, len(done))
	for i, t := range done {
		recentRows[i] = taskRowData{Task: t, Here: here}
	}

	openCount := summary.ByStatus["backlog"] + summary.ByStatus["todo"] + summary.ByStatus["doing"] + summary.ByStatus["review"]
	doneCount := summary.ByStatus["done"]
	archivedCount := summary.ByStatus["archived"]
	activeCount := openCount + doneCount
	pctDone := 0
	if activeCount > 0 && doneCount > 0 {
		pctDone = min(100, doneCount*100/activeCount)
	}

	if !form.Submitted {
		form.Description = summary.Project.Description
		form.TargetDate = summary.Project.TargetDate
	}

	status := http.StatusOK
	if form.Error != "" {
		status = http.StatusBadRequest
	}

	f.views.Render(w, r, u, "project.html", core.Page{
		Title:  summary.Project.Name,
		Nav:    "projects",
		Status: status,
		Data: projectData{
			Summary:       summary,
			Groups:        groups,
			RecentDone:    recentRows,
			HasMoreDone:   hasMoreDone,
			OpenCount:     openCount,
			DoneCount:     doneCount,
			ArchivedCount: archivedCount,
			ActiveCount:   activeCount,
			LateCount:     summary.Late,
			Shown:         len(open),
			Hidden:        max(0, openCount-len(open)),
			PercentDone:   pctDone,
			Form:          form,
			Here:          here,
		},
	})
}

func (f *feature) update(w http.ResponseWriter, r *http.Request, u *core.User) {
	id := pathID(r)
	if id == 0 {
		f.app.NotFound(w, r, u)
		return
	}
	desc := r.PostFormValue("description")
	target := r.PostFormValue("target_date")
	err := f.store.UpdateProject(r.Context(), u, id, desc, target)
	var in store.InputError
	if errors.As(err, &in) {
		summary, sErr := f.store.ProjectSummary(r.Context(), u, id)
		if sErr != nil {
			f.fail(w, r, u, sErr)
			return
		}
		f.renderProject(w, r, u, summary, projectFormData{
			Submitted:   true,
			Editing:     true,
			Description: desc,
			TargetDate:  target,
			Error:       string(in),
		})
		return
	}
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	f.app.Flash(w, "ok", "Project details saved.")
	http.Redirect(w, r, projectPath(id), http.StatusSeeOther)
}
