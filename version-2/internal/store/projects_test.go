package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"updesk/internal/core"
)

func TestProjectListVisibilityProgressAndPagination(t *testing.T) {
	f := setup(t)
	lead := f.AddManager("Tara Lead", "tara@example.com")
	pSchool := f.AddProject("School App")
	pSocial := f.AddProject("Social")
	pEmpty := f.AddProject("Empty Project")
	pArch := f.AddProject("Old Site")
	f.exec(`UPDATE projects SET archived = 1 WHERE id = ?`, pArch)

	// Member sees School App (1 done, 1 open+late) and Old Site only when archived included.
	// Member has NO tasks in Social or Empty Project.
	mDone := f.create(f.Member, NewTask{Title: "Done item", ProjectID: pSchool, Status: "done"})
	mLate := f.create(f.Member, NewTask{Title: "Late item", ProjectID: pSchool, Status: "doing", DueDate: "2026-12-20"})
	mFuture := f.create(f.Member, NewTask{Title: "Future item", ProjectID: pSchool, Status: "todo", DueDate: "2026-12-30"})
	oSchool := f.create(f.Other, NewTask{Title: "Omar school", ProjectID: pSchool, Status: "todo", DueDate: "2026-12-19"})
	oSocial := f.create(f.Other, NewTask{Title: "Omar social", ProjectID: pSocial, Status: "todo"})
	_ = mDone
	_ = mFuture
	_ = oSocial

	// Minutes: Member logs 30 on mLate, Other logs 60 on oSchool.
	f.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-22',30,?), (?,?,'2026-12-22',60,?)`,
		f.Member.ID, mLate, core.Stamp(now), f.Other.ID, oSchool, core.Stamp(now))

	// Signed out sees nothing.
	if got, more, err := f.s.ProjectList(ctx, nil, false, 1, 50); err != nil || more || len(got) != 0 {
		t.Fatalf("nil ProjectList = %+v, %v, %v", got, more, err)
	}

	// Member sees only School App (1 project), scoped to her 3 tasks (1 done, 2 open, 1 late, 30m).
	mList, more, err := f.s.ProjectList(ctx, f.Member, false, 1, 50)
	if err != nil || more || len(mList) != 1 {
		t.Fatalf("member ProjectList = %+v, %v, %v", mList, more, err)
	}
	if got := mList[0]; got.ID != pSchool || got.Total != 3 || got.Open != 2 || got.Done != 1 || got.Late != 1 || got.Minutes != 30 || got.PercentDone() != 33 {
		t.Errorf("member School App = %+v", got)
	}

	// Lead sees all 3 non-archived projects, including Empty Project, with full counts & minutes.
	lList, more, err := f.s.ProjectList(ctx, lead, false, 1, 50)
	if err != nil || more || len(lList) != 3 {
		t.Fatalf("lead ProjectList = %+v, %v, %v", lList, more, err)
	}
	// Alphabetical: Empty Project, School App, Social.
	if lList[0].ID != pEmpty || lList[0].Total != 0 ||
		lList[1].ID != pSchool || lList[1].Total != 4 || lList[1].Open != 3 || lList[1].Done != 1 || lList[1].Late != 2 || lList[1].Minutes != 90 ||
		lList[2].ID != pSocial || lList[2].Total != 1 {
		t.Errorf("lead projects = %+v", lList)
	}

	// Pagination works.
	p1, more1, err := f.s.ProjectList(ctx, lead, false, 1, 2)
	if err != nil || !more1 || len(p1) != 2 {
		t.Fatalf("page 1 = %d, more=%v, err=%v", len(p1), more1, err)
	}
	p2, more2, err := f.s.ProjectList(ctx, lead, false, 2, 2)
	if err != nil || more2 || len(p2) != 1 {
		t.Fatalf("page 2 = %d, more=%v, err=%v", len(p2), more2, err)
	}

	// HasArchivedProjects: lead sees true, member with no tasks in Old Site sees false.
	if ok, err := f.s.HasArchivedProjects(ctx, lead); err != nil || !ok {
		t.Errorf("lead HasArchivedProjects = %v, %v", ok, err)
	}
	if ok, err := f.s.HasArchivedProjects(ctx, f.Member); err != nil || ok {
		t.Errorf("member HasArchivedProjects = %v, %v", ok, err)
	}
	pArch2 := f.AddProject("Old Site 2")
	f.create(f.Member, NewTask{Title: "Old task", ProjectID: pArch2})
	f.exec(`UPDATE projects SET archived = 1 WHERE id = ?`, pArch2)
	if ok, err := f.s.HasArchivedProjects(ctx, f.Member); err != nil || !ok {
		t.Errorf("member with task in archived project = %v, %v", ok, err)
	}
}

func TestProjectPreviewTasksScopingAndLimit(t *testing.T) {
	f := setup(t)
	proj := f.AddProject("Alpha")
	t1 := f.create(f.Member, NewTask{Title: "Low", ProjectID: proj, Priority: 4})
	t2 := f.create(f.Member, NewTask{Title: "Urgent", ProjectID: proj, Priority: 1})
	t3 := f.create(f.Member, NewTask{Title: "Medium", ProjectID: proj, Priority: 3})
	f.create(f.Member, NewTask{Title: "Done", ProjectID: proj, Status: "done"})
	f.create(f.Other, NewTask{Title: "Secret urgent", ProjectID: proj, Priority: 1})

	got, err := f.s.ProjectPreviewTasks(ctx, f.Member, []int64{proj}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(idsOf(got[proj]), []int64{t2, t3}) {
		t.Errorf("member preview = %v, want [%d %d]", idsOf(got[proj]), t2, t3)
	}
	_ = t1
}

func TestUpdateProjectPermissionsAndValidation(t *testing.T) {
	f := setup(t)
	lead := f.AddManager("Tara Lead", "tara@example.com")
	proj := f.AddProject("School Site")

	// Member and nil are forbidden.
	if err := f.s.UpdateProject(ctx, f.Member, proj, "Hack", "2027-01-01"); !errors.Is(err, ErrForbidden) {
		t.Errorf("member UpdateProject: %v", err)
	}
	if err := f.s.UpdateProject(ctx, nil, proj, "Hack", "2027-01-01"); !errors.Is(err, ErrForbidden) {
		t.Errorf("nil UpdateProject: %v", err)
	}

	// Missing project -> ErrNotFound.
	if err := f.s.UpdateProject(ctx, lead, 9999, "Desc", "2027-01-01"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing UpdateProject: %v", err)
	}

	// Validation errors.
	var bad InputError
	if err := f.s.UpdateProject(ctx, lead, proj, strings.Repeat("a", maxProjectDescription+1), ""); !errors.As(err, &bad) {
		t.Errorf("long desc: %v", err)
	}
	for _, date := range []string{"soon", "2026-13-01", "1999-12-31", "2026-1-5"} {
		if err := f.s.UpdateProject(ctx, lead, proj, "Ok", date); !errors.As(err, &bad) {
			t.Errorf("bad date %q: %v", date, err)
		}
	}

	// Lead updates description and target date, then clears them.
	if err := f.s.UpdateProject(ctx, lead, proj, "  New portal\r\nfor parents  ", "2027-03-15"); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.ProjectByID(ctx, proj)
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "New portal\nfor parents" || got.TargetDate != "2027-03-15" {
		t.Errorf("updated project = %+v", got)
	}
	if err := f.s.UpdateProject(ctx, f.Admin, proj, "", ""); err != nil {
		t.Fatal(err)
	}
	got, err = f.s.ProjectByID(ctx, proj)
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != "" || got.TargetDate != "" {
		t.Errorf("cleared project = %+v", got)
	}
}
