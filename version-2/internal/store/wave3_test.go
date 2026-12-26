package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
)

func TestNextDueDate(t *testing.T) {
	// Tuesday 22 December 2026
	const today = "2026-12-22"
	for _, c := range []struct {
		repeat, oldDue, today, want string
	}{
		// daily
		{"daily", "", today, "2026-12-23"},
		{"daily", today, today, "2026-12-23"},
		{"daily", "2026-12-10", today, "2026-12-23"},
		{"daily", "2026-12-30", today, "2026-12-31"},
		// weekdays
		{"weekdays", "2026-12-25", "2026-12-25", "2026-12-28"}, // Friday -> Monday
		{"weekdays", "2026-12-26", "2026-12-26", "2026-12-28"}, // Saturday -> Monday
		{"weekdays", "", "2026-12-26", "2026-12-28"},           // Saturday with no due date -> Monday
		{"weekdays", "2026-12-10", "2026-12-25", "2026-12-28"}, // Overdue on Friday -> Monday
		{"weekdays", "2026-12-31", today, "2027-01-01"},        // Thursday -> Friday
		// weekly
		{"weekly", "", today, "2026-12-29"},
		{"weekly", "2026-12-02", "2026-12-21", "2026-12-23"}, // Past Wednesday completed on Monday -> Wednesday
		{"weekly", "2026-12-14", "2026-12-21", "2026-12-28"}, // Last Monday completed on Monday -> next Monday
		{"weekly", "2026-12-30", today, "2027-01-06"},
		// monthly
		{"monthly", "2026-01-31", "2026-01-31", "2026-02-28"}, // Clamped to Feb 28 (non-leap)
		{"monthly", "2028-01-31", "2028-01-31", "2028-02-29"}, // Clamped to Feb 29 (leap year)
		{"monthly", "2026-01-30", "2026-01-30", "2026-02-28"},
		{"monthly", "2025-12-31", "2026-02-15", "2026-02-28"}, // Skips Jan 31 (past), clamps Feb to 28
		{"monthly", "2026-03-31", "2026-03-31", "2026-04-30"}, // 31st -> 30th
		{"monthly", "", "2026-01-15", "2026-02-15"},
	} {
		if got := nextDueDate(c.repeat, c.oldDue, c.today, 0); got != c.want {
			t.Errorf("nextDueDate(%q, %q, %q) = %q, want %q", c.repeat, c.oldDue, c.today, got, c.want)
		}
	}
}

func TestRepeatValidationAndTopLevelOnly(t *testing.T) {
	f := setup(t)
	parent := f.create(f.Member, NewTask{Title: "Parent"})
	sub := f.create(f.Member, NewTask{Title: "Sub", ParentID: parent})
	other := f.create(f.Member, NewTask{Title: "Other"})

	var bad InputError
	if err := f.s.Update(ctx, f.Member, parent, Patch{Repeat: new("hourly")}); !errors.As(err, &bad) {
		t.Errorf("invalid repeat: %v", err)
	}
	if err := f.s.Update(ctx, f.Member, sub, Patch{Repeat: new("daily")}); !errors.As(err, &bad) {
		t.Errorf("repeat on subtask: %v", err)
	}
	if _, err := f.s.Create(ctx, f.Member, NewTask{Title: "Bad sub", ParentID: parent, Repeat: "weekly"}); !errors.As(err, &bad) {
		t.Errorf("create subtask with repeat: %v", err)
	}
	// A repeating top-level task cannot be moved under a parent.
	if err := f.s.Update(ctx, f.Member, other, Patch{Repeat: new("weekly")}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Update(ctx, f.Member, other, Patch{ParentID: &parent}); !errors.As(err, &bad) {
		t.Errorf("moved repeating task under parent: %v", err)
	}
	// Clearing repeat while moving is allowed.
	if err := f.s.Update(ctx, f.Member, other, Patch{ParentID: &parent, Repeat: new("")}); err != nil {
		t.Errorf("move while clearing repeat: %v", err)
	}
	// Visibility: member cannot set repeat on another member's task.
	secret := f.create(f.Other, NewTask{Title: "Secret"})
	if err := f.s.Update(ctx, f.Member, secret, Patch{Repeat: new("daily")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("repeat on hidden task: %v", err)
	}
}

func TestRepeatingTaskSpawnsNextAndArchiveDoesNot(t *testing.T) {
	f := setup(t)
	proj := f.AddProject("Ops")
	id := f.create(f.Member, NewTask{
		Title:     "Weekly review",
		Body:      "Check metrics",
		Priority:  2,
		DueDate:   "2026-12-22",
		ProjectID: proj,
		Assignees: []int64{f.Member.ID, f.Other.ID},
	})
	if err := f.s.Update(ctx, f.Member, id, Patch{Repeat: new("weekly")}); err != nil {
		t.Fatal(err)
	}
	subDone := f.create(f.Member, NewTask{Title: "Collect numbers", ParentID: id, Status: "done", Assignees: []int64{f.Other.ID}})
	subTodo := f.create(f.Member, NewTask{Title: "Send notes", ParentID: id, Assignees: []int64{f.Member.ID}})
	f.create(f.Member, NewTask{Title: "Old step", ParentID: id, Status: "archived"})

	// Archiving does NOT create a copy and preserves repeat.
	archived := f.create(f.Member, NewTask{Title: "Archive me", Repeat: "daily", DueDate: "2026-12-22"})
	if err := f.s.SetStatus(ctx, f.Member, archived, "archived"); err != nil {
		t.Fatal(err)
	}
	if got := f.get(f.Member, archived); got.Repeat != "daily" || got.RepeatNext != 0 {
		t.Errorf("archived repeating task = %+v", got)
	}

	f.LogHour(f.Member, id)
	// Marking done spawns the copy, resets subtasks, and clears repeat on finished task.
	if err := f.s.SetStatus(ctx, f.Member, id, "done"); err != nil {
		t.Fatal(err)
	}
	finished := f.get(f.Member, id)
	if finished.Repeat != "" || finished.RepeatNext == 0 || finished.Status != "done" {
		t.Fatalf("finished = %+v", finished)
	}
	copyTask := f.get(f.Member, finished.RepeatNext)
	if copyTask.Title != "Weekly review" || copyTask.Body != "Check metrics" || copyTask.Priority != 2 ||
		copyTask.ProjectID != proj || copyTask.DueDate != "2026-12-29" || copyTask.Status != "todo" ||
		copyTask.Repeat != "weekly" || copyTask.RepeatNext != 0 ||
		len(copyTask.Assignees) != 2 || !copyTask.AssignedTo(f.Member.ID) || !copyTask.AssignedTo(f.Other.ID) {
		t.Fatalf("copy = %+v", copyTask)
	}
	copySubs, err := f.s.Subtasks(ctx, f.Member, copyTask.ID)
	if err != nil || len(copySubs) != 2 {
		t.Fatalf("copy subtasks = %v %v", copySubs, err)
	}
	if copySubs[0].Title != "Collect numbers" || copySubs[0].Status != "todo" || !copySubs[0].AssignedTo(f.Other.ID) ||
		copySubs[1].Title != "Send notes" || copySubs[1].Status != "todo" || !copySubs[1].AssignedTo(f.Member.ID) {
		t.Errorf("copy subtasks = %+v", copySubs)
	}
	_ = subDone
	_ = subTodo

	// Completing the finished task again (after archiving->done or done->done) must never fire twice.
	if err := f.s.SetStatus(ctx, f.Member, id, "done"); err != nil {
		t.Fatal(err)
	}
	if got := f.get(f.Member, id).RepeatNext; got != copyTask.ID {
		t.Errorf("RepeatNext changed on no-op done: %d", got)
	}
	// Repeat rollover does not emit urgent Chat alerts.
	if chats := f.Chats(); len(chats) != 0 {
		t.Errorf("unexpected chats: %v", chats)
	}
}

func TestReopenRepeatingTask(t *testing.T) {
	f := setup(t)

	// 1. Reopening while copy is untouched deletes copy and restores repeat.
	id := f.create(f.Member, NewTask{Title: "Daily standup", DueDate: "2026-12-22", Repeat: "daily"})
	f.create(f.Member, NewTask{Title: "Check board", ParentID: id, Status: "done"})
	f.LogHour(f.Member, id)
	if err := f.s.SetStatus(ctx, f.Member, id, "done"); err != nil {
		t.Fatal(err)
	}
	copyID := f.get(f.Member, id).RepeatNext
	if copyID == 0 {
		t.Fatal("missing copy")
	}
	if err := f.s.SetStatus(ctx, f.Member, id, "todo"); err != nil {
		t.Fatal(err)
	}
	reopened := f.get(f.Member, id)
	if reopened.Repeat != "daily" || reopened.RepeatNext != 0 || reopened.Status != "todo" {
		t.Fatalf("reopened = %+v", reopened)
	}
	if _, err := f.s.Get(ctx, f.Admin, copyID); !errors.Is(err, ErrNotFound) {
		t.Errorf("untouched copy still exists: %v", err)
	}

	// 2. Touching the copy in any way (even with frozen clock!) keeps the copy and does not restore repeat.
	for _, tc := range []struct {
		name  string
		touch func(copyID int64)
	}{
		{"edited_later", func(cid int64) {
			f.SetNow(now.Add(time.Minute))
			if err := f.s.Update(ctx, f.Member, cid, Patch{Title: new("Edited title")}); err != nil {
				t.Fatal(err)
			}
			f.SetNow(now)
		}},
		{"edited_same_second", func(cid int64) {
			if err := f.s.Update(ctx, f.Member, cid, Patch{DueDate: new("2026-12-25")}); err != nil {
				t.Fatal(err)
			}
		}},
		{"status_doing", func(cid int64) {
			if err := f.s.SetStatus(ctx, f.Member, cid, "doing"); err != nil {
				t.Fatal(err)
			}
		}},
		{"status_done", func(cid int64) {
			f.LogHour(f.Member, cid)
			if err := f.s.SetStatus(ctx, f.Member, cid, "done"); err != nil {
				t.Fatal(err)
			}
		}},
		{"comment", func(cid int64) {
			if _, err := f.s.AddComment(ctx, f.Member, cid, "Note"); err != nil {
				t.Fatal(err)
			}
		}},
		{"hours", func(cid int64) {
			f.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-22',15,?)`,
				f.Member.ID, cid, core.Stamp(now))
		}},
		{"subtask_done", func(cid int64) {
			subs, err := f.s.Subtasks(ctx, f.Member, cid)
			if err != nil || len(subs) == 0 {
				t.Fatalf("subs: %v %v", subs, err)
			}
			if err := f.s.SetStatus(ctx, f.Member, subs[0].ID, "done"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tid := f.create(f.Member, NewTask{Title: "Check " + tc.name, DueDate: "2026-12-22", Repeat: "daily"})
			f.create(f.Member, NewTask{Title: "Step 1", ParentID: tid})
			f.LogHour(f.Member, tid)
			if err := f.s.SetStatus(ctx, f.Member, tid, "done"); err != nil {
				t.Fatal(err)
			}
			cid := f.get(f.Member, tid).RepeatNext
			tc.touch(cid)
			if err := f.s.SetStatus(ctx, f.Member, tid, "todo"); err != nil {
				t.Fatal(err)
			}
			got := f.get(f.Member, tid)
			if got.Repeat != "" || got.RepeatNext != 0 {
				t.Errorf("%s: got repeat=%q repeat_next=%d, want empty", tc.name, got.Repeat, got.RepeatNext)
			}
			if _, err := f.s.Get(ctx, f.Member, cid); err != nil {
				t.Errorf("%s: touched copy was deleted: %v", tc.name, err)
			}
		})
	}
}

func TestTemplatesPermissionsAndBehavior(t *testing.T) {
	f := setup(t)
	lead := f.AddManager("Tara Lead", "tara@example.com")
	proj := f.AddProject("Website")
	oldProj := f.AddProject("Old")
	f.exec(`UPDATE projects SET archived = 1 WHERE id = ?`, oldProj)

	// Member cannot create, save, or delete templates.
	ownTask := f.create(f.Member, NewTask{Title: "Member task"})
	if _, err := f.s.CreateTemplate(ctx, f.Member, NewTemplate{Name: "Nope", Title: "T"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("member CreateTemplate: %v", err)
	}
	if _, err := f.s.SaveAsTemplate(ctx, f.Member, ownTask, "Nope"); !errors.Is(err, ErrForbidden) {
		t.Errorf("member SaveAsTemplate: %v", err)
	}
	if _, err := f.s.CreateTemplate(ctx, nil, NewTemplate{Name: "Nope", Title: "T"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("nil CreateTemplate: %v", err)
	}
	if _, err := f.s.CreateFromTemplate(ctx, nil, 1); !errors.Is(err, ErrForbidden) {
		t.Errorf("nil CreateFromTemplate: %v", err)
	}

	// Lead (team manager) and Admin can create, save, and delete templates.
	t1, err := f.s.CreateTemplate(ctx, lead, NewTemplate{
		Name:      "Release Checklist",
		Title:     "Ship release",
		Body:      "Verify notes",
		Priority:  1,
		ProjectID: proj,
		Subtasks:  []string{"Run tests", "  ", "Tag version"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Validation on CreateTemplate.
	var bad InputError
	for name, nt := range map[string]NewTemplate{
		"blank_name": {Name: " ", Title: "T"},
		"dup_name":   {Name: "release checklist", Title: "T"},
		"blank_ttl":  {Name: "Other", Title: " "},
		"bad_pri":    {Name: "Other", Title: "T", Priority: 9},
		"archived":   {Name: "Other", Title: "T", ProjectID: oldProj},
		"bad_proj":   {Name: "Other", Title: "T", ProjectID: 999},
	} {
		if _, err := f.s.CreateTemplate(ctx, f.Admin, nt); !errors.As(err, &bad) {
			t.Errorf("%s: got %v, want InputError", name, err)
		}
	}

	// Member cannot delete a template.
	if err := f.s.DeleteTemplate(ctx, f.Member, t1); !errors.Is(err, ErrForbidden) {
		t.Errorf("member DeleteTemplate: %v", err)
	}

	// SaveAsTemplate copies title, body, priority, project, and non-archived subtasks;
	// never comments, hours, dates or people.
	src := f.create(f.Other, NewTask{
		Title:     "Onboarding",
		Body:      "Welcome steps",
		Priority:  2,
		DueDate:   "2026-12-30",
		ProjectID: proj,
		Assignees: []int64{f.Other.ID},
	})
	f.create(f.Other, NewTask{Title: "Create email", ParentID: src, DueDate: "2026-12-28", Assignees: []int64{f.Other.ID}})
	f.create(f.Other, NewTask{Title: "Obsolete step", ParentID: src, Status: "archived"})
	if _, err := f.s.AddComment(ctx, f.Other, src, "Private note"); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-22',120,?)`,
		f.Other.ID, src, core.Stamp(now))

	t2, err := f.s.SaveAsTemplate(ctx, f.Admin, src, "New Hire")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SaveAsTemplate(ctx, f.Admin, 9999, "Missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SaveAsTemplate missing task: %v", err)
	}

	// Everyone signed in can list and inspect templates.
	list, err := f.s.Templates(ctx, f.Member)
	if err != nil || len(list) != 2 {
		t.Fatalf("Templates = %+v %v", list, err)
	}
	if list[0].ID != t2 || list[0].Name != "New Hire" || list[0].ProjectID != proj ||
		!slices.Equal(list[0].Subtasks, []string{"Create email"}) ||
		list[1].ID != t1 || !slices.Equal(list[1].Subtasks, []string{"Run tests", "Tag version"}) {
		t.Errorf("unexpected templates: %+v", list)
	}
	if got, err := f.s.Templates(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("nil Templates = %v %v", got, err)
	}
	if _, err := f.s.TemplateByID(ctx, nil, t1); !errors.Is(err, ErrNotFound) {
		t.Errorf("nil TemplateByID: %v", err)
	}

	// Member creates a task from template t2 ("New Hire") -> assigned to Member, no date, no comments, no hours.
	createdID, err := f.s.CreateFromTemplate(ctx, f.Member, t2)
	if err != nil {
		t.Fatal(err)
	}
	created := f.get(f.Member, createdID)
	if created.Title != "Onboarding" || created.Body != "Welcome steps" || created.Priority != 2 ||
		created.ProjectID != proj || created.DueDate != "" || created.Minutes != 0 ||
		len(created.Assignees) != 1 || created.Assignees[0].ID != f.Member.ID {
		t.Errorf("created from template = %+v", created)
	}
	if comments, _, err := f.s.Comments(ctx, f.Member, createdID, 1); err != nil || len(comments) != 0 {
		t.Errorf("template task copied comments: %v %v", comments, err)
	}
	if subs, err := f.s.Subtasks(ctx, f.Member, createdID); err != nil || len(subs) != 1 ||
		subs[0].Title != "Create email" || subs[0].DueDate != "" || len(subs[0].Assignees) != 1 || subs[0].Assignees[0].ID != f.Member.ID {
		t.Errorf("template subtasks = %+v %v", subs, err)
	}

	// Urgent template sends urgent Chat alert on CreateFromTemplate.
	urgentCreated, err := f.s.CreateFromTemplate(ctx, f.Member, t1)
	if err != nil {
		t.Fatal(err)
	}
	if chats := f.Chats(); len(chats) != 1 || !strings.Contains(chats[0], core.Key(urgentCreated)) {
		t.Errorf("urgent template chat = %v", chats)
	}

	// Lead deletes template.
	if err := f.s.DeleteTemplate(ctx, lead, t1); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DeleteTemplate(ctx, lead, t1); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if _, err := f.s.CreateFromTemplate(ctx, f.Member, t1); !errors.Is(err, ErrNotFound) {
		t.Errorf("CreateFromTemplate deleted: %v", err)
	}
}

func TestCreateTreeAtomicityAndAlerts(t *testing.T) {
	f := setup(t)
	proj := f.AddProject("Launch")

	if _, _, err := f.s.CreateTree(ctx, nil, NewTask{Title: "Nope"}, nil); !errors.Is(err, ErrForbidden) {
		t.Errorf("nil CreateTree: %v", err)
	}

	// Invalid subtask rolls back the parent and sends no Chat alerts.
	var bad InputError
	_, _, err := f.s.CreateTree(ctx, f.Member,
		NewTask{Title: "Urgent launch", Priority: 1, ProjectID: proj},
		[]NewTask{
			{Title: "Step 1"},
			{Title: "Step 2", Assignees: []int64{999}},
		},
	)
	if !errors.As(err, &bad) {
		t.Fatalf("expected InputError, got %v", err)
	}
	if got := f.list(f.Admin, Filter{}); len(got) != 0 {
		t.Errorf("partial tree left tasks: %v", got)
	}
	if chats := f.Chats(); len(chats) != 0 {
		t.Errorf("failed tree sent chat: %v", chats)
	}

	// Valid tree creates parent + subtasks in one transaction, inherits project, batches urgent alerts.
	parentID, subIDs, err := f.s.CreateTree(ctx, f.Member,
		NewTask{Title: "Launch site", Priority: 1, ProjectID: proj, Assignees: []int64{f.Other.ID}},
		[]NewTask{
			{Title: "DNS cutover", Priority: 1, Assignees: []int64{f.Member.ID}},
			{Title: "Smoke check"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(subIDs) != 2 {
		t.Fatalf("subIDs = %v", subIDs)
	}
	subs, err := f.s.Subtasks(ctx, f.Member, parentID)
	if err != nil || len(subs) != 2 || subs[0].ProjectID != proj || subs[1].ProjectID != proj {
		t.Errorf("tree subtasks = %+v %v", subs, err)
	}
	if chats := f.Chats(); len(chats) != 1 || !strings.Contains(chats[0], "2 urgent tasks assigned:") {
		t.Errorf("tree urgent chat = %v", chats)
	}
}

func TestBulkUpdatePermissionsAtomicityUndoAndChatBatch(t *testing.T) {
	f := setup(t)
	proj := f.AddProject("Q1")
	m1 := f.create(f.Member, NewTask{Title: "M1", Priority: 1, Status: "todo", DueDate: "2026-12-22", Assignees: []int64{}})
	m2 := f.create(f.Member, NewTask{Title: "M2", Priority: 1, Status: "doing", Repeat: "daily", DueDate: "2026-12-22", Assignees: []int64{}})
	multi := f.create(f.Member, NewTask{Title: "Multi", Assignees: []int64{f.Member.ID, f.Other.ID}})
	secret := f.create(f.Other, NewTask{Title: "Secret"})

	// Non-writer is forbidden.
	if _, err := f.s.BulkUpdate(ctx, nil, []int64{m1}, BulkPatch{Priority: new(2)}); !errors.Is(err, ErrForbidden) {
		t.Errorf("nil BulkUpdate: %v", err)
	}

	// Over 100 IDs is refused.
	var tooMany []int64
	for i := range 101 {
		tooMany = append(tooMany, int64(i+1))
	}
	var bad InputError
	if _, err := f.s.BulkUpdate(ctx, f.Admin, tooMany, BulkPatch{Priority: new(2)}); !errors.As(err, &bad) {
		t.Errorf(">100 ids: %v", err)
	}

	// If any task is hidden from Member, NONE change.
	if _, err := f.s.BulkUpdate(ctx, f.Member, []int64{m1, secret}, BulkPatch{Priority: new(3)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("bulk with hidden task: %v", err)
	}
	if got := f.get(f.Member, m1); got.Priority != 1 {
		t.Errorf("m1 changed on failed bulk: %+v", got)
	}

	// If any task has >1 owners when setting Owner, NONE change.
	if _, err := f.s.BulkUpdate(ctx, f.Member, []int64{m1, multi}, BulkPatch{Owner: new(f.Other.ID)}); !errors.As(err, &bad) {
		t.Errorf("bulk owner on multi-owner task: %v", err)
	}
	if got := f.get(f.Member, m1); len(got.Assignees) != 0 {
		t.Errorf("m1 assigned on failed bulk: %+v", got)
	}
	if chats := f.Chats(); len(chats) != 0 {
		t.Errorf("failed bulk sent chat: %v", chats)
	}

	f.LogHour(f.Member, m1)
	f.LogHour(f.Member, m2)
	// Valid bulk change: assigns Owner (sending ONE batched urgent alert for m1+m2), sets ProjectID and Status="done" (spawns copy for m2!).
	undos, err := f.s.BulkUpdate(ctx, f.Member, []int64{m1, m2, m1}, BulkPatch{
		Owner:     new(f.Other.ID),
		ProjectID: &proj,
		Status:    new("done"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(undos) != 2 {
		t.Fatalf("undos = %d, want 2", len(undos))
	}
	if chats := f.Chats(); len(chats) != 1 || !strings.Contains(chats[0], "2 urgent tasks assigned:") {
		t.Errorf("expected 1 batched urgent chat, got %v", chats)
	}
	if g1, g2 := f.get(f.Member, m1), f.get(f.Member, m2); g1.Status != "done" || g1.ProjectID != proj || !g1.AssignedTo(f.Other.ID) ||
		g2.Status != "done" || g2.Repeat != "" || g2.RepeatNext == 0 {
		t.Errorf("after bulk: g1=%+v g2=%+v", g1, g2)
	}
	copyID := f.get(f.Member, m2).RepeatNext

	// BulkUndo reverts both tasks (and deletes m2's untouched repeat copy + restores repeat!).
	undone, err := f.s.BulkUndo(ctx, f.Member, undos)
	if err != nil || undone != 2 {
		t.Fatalf("BulkUndo = %d, %v", undone, err)
	}
	if g1, g2 := f.get(f.Member, m1), f.get(f.Member, m2); g1.Status != "todo" || g1.ProjectID != 0 || len(g1.Assignees) != 0 ||
		g2.Status != "doing" || g2.Repeat != "daily" || g2.RepeatNext != 0 {
		t.Errorf("after BulkUndo: g1=%+v g2=%+v", g1, g2)
	}
	if _, err := f.s.Get(ctx, f.Admin, copyID); !errors.Is(err, ErrNotFound) {
		t.Errorf("BulkUndo left repeat copy %d", copyID)
	}

	// If a task was changed since, BulkUndo returns ErrChanged when nothing can be undone.
	undos, err = f.s.BulkUpdate(ctx, f.Member, []int64{m1}, BulkPatch{DueDate: new("2026-12-30")})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Update(ctx, f.Member, m1, Patch{DueDate: new("2026-12-31")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.BulkUndo(ctx, f.Member, undos); !errors.Is(err, ErrChanged) {
		t.Errorf("stale BulkUndo: %v", err)
	}
}

func TestGroupTasks(t *testing.T) {
	const today = "2026-12-22"
	tasks := []Task{
		{ID: 1, DueDate: ""},
		{ID: 2, DueDate: "2026-12-30"}, // Later (today + 8)
		{ID: 3, DueDate: "2026-12-29"}, // Next 7 days (today + 7)
		{ID: 4, DueDate: "2026-12-22"}, // Today
		{ID: 5, DueDate: "2026-12-20"}, // Late
		{ID: 6, DueDate: "2026-12-23"}, // Next 7 days (today + 1)
		{ID: 7, DueDate: "2026-12-21"}, // Late
		{ID: 8, DueDate: ""},           // No date
	}
	groups := GroupTasks(tasks, today)
	var names []string
	var ids [][]int64
	for _, g := range groups {
		names = append(names, g.Name)
		ids = append(ids, idsOf(g.Tasks))
	}
	wantNames := []string{"Late", "Today", "Next 7 days", "Later", "No date"}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("group names = %v, want %v", names, wantNames)
	}
	wantIDs := [][]int64{{5, 7}, {4}, {3, 6}, {2}, {1, 8}}
	for i := range wantIDs {
		if !slices.Equal(ids[i], wantIDs[i]) {
			t.Errorf("group %s ids = %v, want %v", names[i], ids[i], wantIDs[i])
		}
	}
	// Empty groups are omitted.
	onlyToday := GroupTasks([]Task{{ID: 10, DueDate: today}}, today)
	if len(onlyToday) != 1 || onlyToday[0].Name != "Today" {
		t.Errorf("onlyToday = %+v", onlyToday)
	}
	if GroupTasks(nil, today) != nil {
		t.Error("expected nil for empty input")
	}
}

func TestProjectSummaryVisibilityAndTotals(t *testing.T) {
	f := setup(t)
	proj := f.AddProject("School App")
	f.exec(`UPDATE projects SET description = 'Main app', target_date = '2027-01-15' WHERE id = ?`, proj)
	lead := f.AddManager("Tara Lead", "tara@example.com")

	miraParent := f.create(f.Member, NewTask{Title: "Mira parent", ProjectID: proj, Status: "doing"})
	miraSub := f.create(f.Member, NewTask{Title: "Mira sub", ParentID: miraParent, Status: "done"})
	omarTask := f.create(f.Other, NewTask{Title: "Omar task", ProjectID: proj, Status: "todo"})

	// Hours: Mira logs on parent and sub; Omar logs on Mira's parent and his own task.
	for _, e := range []struct {
		user, task int64
		min        int
	}{
		{f.Member.ID, miraParent, 30},
		{f.Member.ID, miraSub, 45},
		{f.Other.ID, miraParent, 60},
		{f.Other.ID, omarTask, 120},
	} {
		f.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-22',?,?)`,
			e.user, e.task, e.min, core.Stamp(now))
	}

	// Docs: one mentions Mira's task, one mentions Omar's task only, one is archived.
	f.exec(`INSERT INTO docs (id, title, body, created_by, updated_by, created_at, updated_at) VALUES
		(1, 'Alpha Spec', 'See UP-1', ?1, ?1, ?2, ?2),
		(2, 'Secret Spec', 'See UP-3', ?1, ?1, ?2, ?2),
		(3, 'Old Spec', 'See UP-1', ?1, ?1, ?2, ?2)`, f.Admin.ID, core.Stamp(now))
	f.exec(`UPDATE docs SET archived = 1 WHERE id = 3`)
	f.exec(`INSERT INTO doc_tasks (doc_id, task_id) VALUES (1, ?), (1, ?), (2, ?), (3, ?)`,
		miraParent, miraSub, omarTask, miraParent)

	// Nil / inactive / missing project -> ErrNotFound.
	if _, err := f.s.ProjectSummary(ctx, nil, proj); !errors.Is(err, ErrNotFound) {
		t.Errorf("nil summary: %v", err)
	}
	if _, err := f.s.ProjectSummary(ctx, f.Admin, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing project summary: %v", err)
	}

	// Lead sees all 3 tasks, exact counts, all 255 minutes (no double-counting), and both non-archived docs.
	ls, err := f.s.ProjectSummary(ctx, lead, proj)
	if err != nil {
		t.Fatal(err)
	}
	if ls.Project.Description != "Main app" || ls.Project.TargetDate != "2027-01-15" ||
		ls.Total != 3 || ls.ByStatus["doing"] != 1 || ls.ByStatus["done"] != 1 || ls.ByStatus["todo"] != 1 ||
		ls.Minutes != 255 || len(ls.Tasks) != 3 ||
		len(ls.Docs) != 2 || ls.Docs[0].Title != "Alpha Spec" || ls.Docs[1].Title != "Secret Spec" {
		t.Errorf("lead summary = %+v", ls)
	}

	// Member sees only her 2 tasks, her counts, only her 75 minutes, and only Alpha Spec (not Secret Spec).
	ms, err := f.s.ProjectSummary(ctx, f.Member, proj)
	if err != nil {
		t.Fatal(err)
	}
	if ms.Total != 2 || ms.ByStatus["doing"] != 1 || ms.ByStatus["done"] != 1 || ms.ByStatus["todo"] != 0 ||
		ms.Minutes != 75 || !slices.Equal(sorted(idsOf(ms.Tasks)...), sorted(miraParent, miraSub)) ||
		len(ms.Docs) != 1 || ms.Docs[0].Title != "Alpha Spec" {
		t.Errorf("member summary = %+v", ms)
	}
	_ = fmt.Sprint(ls)
}

// A short month must not move a monthly repeat to an earlier day for good.
func TestMonthlyRepeatKeepsItsDay(t *testing.T) {
	due, anchor := "2027-01-31", 31
	for _, want := range []string{"2027-02-28", "2027-03-31", "2027-04-30", "2027-05-31"} {
		due = nextDueDate("monthly", due, "2027-01-01", anchor)
		if due != want {
			t.Fatalf("next monthly date = %s, want %s", due, want)
		}
	}
}
