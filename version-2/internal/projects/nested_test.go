package projects

import (
	"net/http"
	"testing"

	"updesk/internal/store"
)

// A project's page lists subtasks under their task, in the same columns as
// UpProjects, without the bulk checkboxes.
func TestProjectPageNestsSubtasks(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("School Website")
	parent := e.add(e.Member, store.NewTask{Title: "family-head", ProjectID: proj, Expected: 600})
	e.add(e.Member, store.NewTask{Title: "first-step", ParentID: parent, DueDate: "2026-12-20", Expected: 720})
	e.add(e.Member, store.NewTask{Title: "finished-step", ParentID: parent, Status: "done"})

	page := e.page(e.Member, "/projects/"+id64(proj), http.StatusOK)
	has(t, page, `<span>Priority</span>`, `data-twist="`+id64(parent)+`" aria-expanded="false"`,
		`data-under="`+id64(parent)+`"`, "Expand all", "1 completed subtask", "Subtasks add up to 12h",
		"first-step", "finished-step", "Recently finished", "tasks/tasks.js")
	lacks(t, page, `form="bulk-form"`)
}
