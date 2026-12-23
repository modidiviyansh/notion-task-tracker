package store_test

import (
	"context"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

func TestHomeStoreVisibilityAndOrdering(t *testing.T) {
	ctx := context.Background()
	env := coretest.New(t)
	now := time.Date(2026, 12, 22, 4, 30, 0, 0, time.UTC) // Tue 22 Dec 2026 IST
	env.SetNow(now)
	s := store.New(env.App)

	// Non-leads and nil/inactive users cannot read TeamHome.
	for _, u := range []*core.User{nil, env.Member} {
		if _, err := s.TeamHome(ctx, u, now, 1, 5, 5); err != store.ErrForbidden {
			t.Errorf("TeamHome(%v): got %v, want ErrForbidden", u, err)
		}
	}
	inactiveLead := &core.User{ID: env.Admin.ID, Role: core.RoleAdmin, Active: false}
	if _, err := s.TeamHome(ctx, inactiveLead, now, 1, 5, 5); err != store.ErrForbidden {
		t.Errorf("TeamHome(inactive): got %v, want ErrForbidden", err)
	}

	// Create tasks for Mira in mixed order to verify late -> today -> due -> no date.
	mustCreate := func(u *core.User, n store.NewTask) int64 {
		id, err := s.Create(ctx, u, n)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mustCreate(env.Admin, store.NewTask{Title: "no-date", Assignees: []int64{env.Member.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "next-month", DueDate: "2027-01-15", Assignees: []int64{env.Member.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "thursday", DueDate: "2026-12-24", Repeat: "weekly", Assignees: []int64{env.Member.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "today-task", DueDate: "2026-12-22", Repeat: "monthly", Assignees: []int64{env.Member.ID}})
	lateID := mustCreate(env.Admin, store.NewTask{Title: "late-task", DueDate: "2026-12-20", Priority: 1, Assignees: []int64{env.Member.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "sub-1", ParentID: lateID, Status: "done", Assignees: []int64{env.Member.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "sub-2", ParentID: lateID, Status: "todo", Assignees: []int64{env.Member.ID}})

	// Lead sees viewer first, then Mira, then Omar; Mira's lane capped at 5.
	lead := env.AddManager("Tara Lead", "tara@example.com")
	team, err := s.TeamHome(ctx, lead, now, 1, 5, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(team.Lanes) < 2 || team.Lanes[0].UserID != lead.ID {
		t.Fatalf("viewer not first: %+v", team.Lanes)
	}
	var miraLane store.PersonLane
	for _, l := range team.Lanes {
		if l.UserID == env.Member.ID {
			miraLane = l
		}
	}
	if miraLane.Open != 6 || miraLane.Late != 1 || miraLane.Today != 1 || len(miraLane.Tasks) != 5 || miraLane.More() != 1 {
		t.Fatalf("mira lane: %+v", miraLane)
	}
	wantTitles := []string{"late-task", "today-task", "thursday", "next-month", "no-date"}
	for i, want := range wantTitles {
		if miraLane.Tasks[i].Title != want {
			t.Errorf("task[%d] = %q, want %q", i, miraLane.Tasks[i].Title, want)
		}
	}
	if miraLane.Tasks[0].DueLabel != "2 days late" || !miraLane.Tasks[0].Overdue ||
		miraLane.Tasks[0].Subtasks != 2 || miraLane.Tasks[0].SubtasksDone != 1 || !miraLane.Tasks[0].Urgent() {
		t.Errorf("late card details: %+v", miraLane.Tasks[0])
	}
	if miraLane.Tasks[1].DueLabel != "Today" || miraLane.Tasks[1].RepeatLabel != "↻ monthly" {
		t.Errorf("today card details: %+v", miraLane.Tasks[1])
	}
	if miraLane.Tasks[2].DueLabel != "Thu" || miraLane.Tasks[2].RepeatLabel != "↻ weekly" {
		t.Errorf("thursday card details: %+v", miraLane.Tasks[2])
	}
	if miraLane.Tasks[3].DueLabel != "15 Jan 2027" {
		t.Errorf("next-month label: %q", miraLane.Tasks[3].DueLabel)
	}

	// Member sees only their own work in MyHome, and ParentVisible is false for a hidden parent.
	hiddenParent := mustCreate(env.Admin, store.NewTask{Title: "secret-parent", Assignees: []int64{env.Other.ID}})
	mustCreate(env.Admin, store.NewTask{Title: "mira-sub", ParentID: hiddenParent, Assignees: []int64{env.Member.ID}})
	// Even if a stray day_plan row points at Omar's task, Mira never sees it.
	if _, err := env.DB.Exec(`INSERT INTO day_plan (user_id, task_id, day) VALUES (?,?,'2026-12-22')`,
		env.Member.ID, hiddenParent); err != nil {
		t.Fatal(err)
	}
	my, err := s.MyHome(ctx, env.Member, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	foundSub := false
	for _, lane := range my.Lanes {
		for _, task := range lane.Tasks {
			if task.ID == hiddenParent {
				t.Fatal("member saw hidden parent in MyHome")
			}
			if task.Title == "mira-sub" {
				foundSub = true
				if task.ParentVisible {
					t.Error("ParentVisible should be false for hidden parent")
				}
				if task.ParentTitle != "secret-parent" {
					t.Errorf("ParentTitle = %q, want secret-parent", task.ParentTitle)
				}
			}
		}
	}
	if !foundSub {
		t.Error("mira-sub missing from MyHome")
	}
}
