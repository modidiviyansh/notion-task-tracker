package store_test

import (
	"context"
	"errors"
	"testing"

	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

func TestTeamManagerSeesEveryTask(t *testing.T) {
	env := coretest.New(t)
	s, ctx := store.New(env.App), context.Background()
	lead := env.AddManager("Tara Lead", "tara@example.com")
	id, err := s.Create(ctx, env.Member, store.NewTask{Title: "private"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.Exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at)
		VALUES (?,?,'2026-01-05',30,'2026-01-05T00:00:00Z')`, env.Member.ID, id); err != nil {
		t.Fatal(err)
	}
	task, err := s.Get(ctx, lead, id)
	if err != nil || task.Minutes != 30 {
		t.Fatalf("lead: %v %d", err, task.Minutes)
	}
	if _, err := s.Get(ctx, env.Other, id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("member: %v", err)
	}
	if err := s.Delete(ctx, lead, id); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("delete: %v", err)
	}
	// Claude acts as the person the token names, read the same way.
	if u, err := s.UserByID(ctx, lead.ID); err != nil || !u.IsLead() {
		t.Fatalf("UserByID: %+v %v", u, err)
	}
}

func TestDayPlan(t *testing.T) {
	env := coretest.New(t)
	s, ctx := store.New(env.App), context.Background()
	mine, err := s.Create(ctx, env.Member, store.NewTask{Title: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := s.Create(ctx, env.Other, store.NewTask{Title: "theirs"})
	if err != nil {
		t.Fatal(err)
	}
	picks := func() (ids []int64) {
		t.Helper()
		tasks, err := s.PickedTasks(ctx, env.Member)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
		return ids
	}
	for range 2 { // picking twice is one pick
		if err := s.SetToday(ctx, env.Member, mine, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetToday(ctx, env.Member, theirs, true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("someone else's: %v", err)
	}
	if err := s.SetToday(ctx, env.Admin, theirs, true); err != nil { // picks are each person's own
		t.Fatal(err)
	}
	if got := picks(); len(got) != 1 || got[0] != mine {
		t.Fatalf("picks: %v", got)
	}
	// Done puts it aside; reopening (Undo) brings it back.
	env.LogHour(env.Member, mine)
	if err := s.SetStatus(ctx, env.Member, mine, "done"); err != nil {
		t.Fatal(err)
	}
	if got := picks(); len(got) != 0 {
		t.Fatalf("after done: %v", got)
	}
	if err := s.SetStatus(ctx, env.Member, mine, "todo"); err != nil {
		t.Fatal(err)
	}
	if got := picks(); len(got) != 1 {
		t.Fatalf("after reopening: %v", got)
	}
	if err := s.SetToday(ctx, env.Member, mine, false); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Picked(ctx, env.Member, mine); ok || err != nil {
		t.Fatalf("removed: %v %v", ok, err)
	}
	// Deleting the task takes its picks.
	if err := s.Delete(ctx, env.Admin, theirs); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := env.RDB.QueryRow(`SELECT count(*) FROM day_plan`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("left: %d %v", n, err)
	}
}

func TestOwnerReplacesOneAssignee(t *testing.T) {
	env := coretest.New(t)
	s, ctx := store.New(env.App), context.Background()
	id, err := s.Create(ctx, env.Member, store.NewTask{Title: "t", Assignees: []int64{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, owner := range []int64{env.Member.ID, env.Other.ID, 0} {
		if err := s.Update(ctx, env.Member, id, store.Patch{Owner: new(owner)}); err != nil {
			t.Fatal(owner, err)
		}
	}
	both := []int64{env.Member.ID, env.Other.ID}
	if err := s.Update(ctx, env.Member, id, store.Patch{Assignees: &both}); err != nil {
		t.Fatal(err)
	}
	var bad store.InputError
	if err := s.Update(ctx, env.Member, id, store.Patch{Owner: new(int64(0))}); !errors.As(err, &bad) {
		t.Fatalf("several owners: %v", err)
	}
	if task, err := s.Get(ctx, env.Member, id); err != nil || len(task.Assignees) != 2 {
		t.Fatalf("lost an owner: %v %v", task.Assignees, err)
	}
}
