package store

import "testing"

// A subtask with no project of its own stays in its parent's project.
func TestSubtasksFollowTheParentProject(t *testing.T) {
	f := setup(t)
	alpha, beta := f.AddProject("Alpha"), f.AddProject("Beta")
	move := func(id int64, p Patch) {
		t.Helper()
		if err := f.s.Update(ctx, f.Member, id, p); err != nil {
			t.Fatal(err)
		}
	}
	want := func(step string, id, project int64) {
		t.Helper()
		if got := f.get(f.Member, id).ProjectID; got != project {
			t.Errorf("%s: task %d is in project %d, want %d", step, id, got, project)
		}
	}

	parent := f.create(f.Member, NewTask{Title: "parent"})
	sub := f.create(f.Member, NewTask{Title: "sub", ParentID: parent})
	own := f.create(f.Member, NewTask{Title: "own", ParentID: parent, ProjectID: beta})

	// The parent is filed after its subtasks were written.
	move(parent, Patch{ProjectID: new(alpha)})
	want("filed", sub, alpha)
	want("filed", own, beta)

	move(parent, Patch{ProjectID: new(beta)})
	want("moved", sub, beta)

	move(parent, Patch{ProjectID: new(int64(0))})
	want("unfiled", sub, 0)
	move(parent, Patch{ProjectID: new(alpha)})
	want("filed again", sub, alpha)

	// "Same as the parent" on the subtask itself.
	move(own, Patch{ProjectID: new(int64(0))})
	want("same as parent", own, alpha)

	// A task turned into a subtask joins the new parent's project.
	loose := f.create(f.Member, NewTask{Title: "loose"})
	move(loose, Patch{ParentID: new(parent)})
	want("made a subtask", loose, alpha)
}

func TestImportedSubtaskTakesTheParentProject(t *testing.T) {
	f := setup(t)
	alpha := f.AddProject("Alpha")
	if _, err := f.s.Import(ctx, f.Admin, []ImportTask{
		{ExternalID: "p", Title: "parent", ProjectID: alpha},
		{ExternalID: "c", ParentExternalID: "p", Title: "child"},
	}, true); err != nil {
		t.Fatal(err)
	}
	all, _, err := f.s.List(ctx, f.Admin, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range all {
		if task.ProjectID != alpha {
			t.Errorf("%s is in project %d", task.Title, task.ProjectID)
		}
	}
}
