package tasks

import (
	"slices"

	"updesk/internal/core"
	"updesk/internal/store"
)

// editable is a task on a list or board, with what its controls need.
type editable struct {
	store.Task
	Here        string         // where a change returns to
	Owners      []store.Person // the owner picker's choices
	ShowProject bool           // show #project on the row (when not grouped by project)
	ShowShipped bool           // show Done date and delivery pill

	// Set in the nested list.
	Under    int64 // the main task this row sits under, or 0
	Kids     int   // subtask rows under this one
	MoreDone int   // completed subtasks this view leaves out
	Unfolded bool  // subtasks start in view (or, on a subtask, this row does)
	Context  bool  // a main task shown only to hold its subtasks
	NoSelect bool  // a list without bulk changes
	Footer   int   // completed subtasks to mention after this row
	FooterOf int64 // the main task they belong to
}

func editables(tasks []store.Task, team []core.User, here string) []editable {
	people := make([]store.Person, len(team))
	for i, p := range team {
		people[i] = store.Person{ID: p.ID, Name: p.Name}
	}
	out := make([]editable, len(tasks))
	for i, t := range tasks {
		out[i] = editable{Task: t, Here: here, Owners: people}
		// An owner who has left stays listed on their own task.
		if len(t.Assignees) == 1 && !slices.ContainsFunc(people, func(p store.Person) bool { return p.ID == t.Assignees[0].ID }) {
			out[i].Owners = append(slices.Clip(people), t.Assignees[0])
		}
	}
	return out
}

func editablesWith(tasks []store.Task, team []core.User, here string, showProject, showShipped bool) []editable {
	out := editables(tasks, team, here)
	for i := range out {
		out[i].ShowProject = showProject
		out[i].ShowShipped = showShipped
	}
	return out
}

// Owner is the id of the only owner, else 0.
func (e editable) Owner() int64 {
	if len(e.Assignees) == 1 {
		return e.Assignees[0].ID
	}
	return 0
}

// Row is one line of the nested list, drawn by the shared "task-row" template.
type Row = editable

// FamilyRows are one family's lines for a list on another page, which has no
// bulk changes. openTab leaves completed subtasks out and mentions them.
func FamilyRows(b store.Branch, team []core.User, here string, openTab bool) []Row {
	m := rowMaker{team: team, here: here, showShipped: !openTab, openTab: openTab}
	rows := m.family(b)
	for i := range rows {
		rows[i].NoSelect = true
	}
	return rows
}

// DueBuckets names the due group of each family, keeping a family together.
func DueBuckets(branches []store.Branch, today string) map[int]string {
	return dueBuckets(branches, today)
}
