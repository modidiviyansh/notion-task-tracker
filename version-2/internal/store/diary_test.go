package store

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"updesk/internal/core"
)

func TestNoHoursNoDone(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "main"})
	sub := f.create(f.Member, NewTask{Title: "step", ParentID: id})

	var none NoHours
	var bad InputError
	err := f.s.SetStatus(ctx, f.Member, id, "done")
	if !errors.As(err, &none) || !errors.As(err, &bad) || !slices.Equal(none, NoHours{id}) {
		t.Fatalf("done without hours: %v", err)
	}
	if err := f.s.SetStatus(ctx, f.Admin, id, "done"); !errors.As(err, &none) {
		t.Errorf("a lead got past the rule: %v", err)
	}
	if _, err := f.s.Create(ctx, f.Member, NewTask{Title: "born done", Status: "done"}); !errors.As(err, &bad) {
		t.Errorf("created a main task as done: %v", err)
	}
	// Subtasks tick freely, and hours on one of them count for the main task.
	if err := f.s.SetStatus(ctx, f.Member, sub, "done"); err != nil {
		t.Fatalf("subtask: %v", err)
	}
	if needs, err := f.s.NeedsHours(ctx, f.Member, id); err != nil || !needs {
		t.Errorf("NeedsHours = %v %v", needs, err)
	}
	if needs, _ := f.s.NeedsHours(ctx, f.Member, sub); needs {
		t.Error("a subtask needs no hours")
	}
	f.LogHour(f.Member, sub)
	if needs, _ := f.s.NeedsHours(ctx, f.Member, id); needs {
		t.Error("the subtask's hours should count")
	}
	if err := f.s.SetStatus(ctx, f.Member, id, "done"); err != nil {
		t.Fatalf("done with a subtask's hours: %v", err)
	}
}

func TestLogAndFinish(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "main"})
	done := func(l TimeLog) error {
		return f.s.Update(ctx, f.Member, id, Patch{Status: new("done"), Log: &l})
	}
	var bad InputError
	for name, l := range map[string]TimeLog{
		"no note":  {Minutes: 30, Note: "  "},
		"no hours": {Note: "x"},
		"too long": {Minutes: MaxDayMinutes + 1, Note: "x"},
		"future":   {Day: "2099-01-01", Minutes: 30, Note: "x"},
		"bad day":  {Day: "soon", Minutes: 30, Note: "x"},
	} {
		if err := done(l); !errors.As(err, &bad) {
			t.Errorf("%s: %v", name, err)
		}
	}
	today := f.Today()
	for _, status := range []string{DaySubmitted, DayApproved} {
		f.exec(`INSERT INTO diary_days (user_id, day, status) VALUES (?,?,?)
			ON CONFLICT (user_id, day) DO UPDATE SET status = excluded.status`, f.Member.ID, today, status)
		if err := done(TimeLog{Minutes: 30, Note: "x"}); !errors.As(err, &bad) {
			t.Errorf("%s day took time: %v", status, err)
		}
	}
	if got := f.get(f.Member, id); got.Status != "todo" || got.Minutes != 0 {
		t.Fatalf("a refused finish changed something: %+v", got)
	}
	f.exec(`UPDATE diary_days SET status = 'sent_back'`)
	if err := done(TimeLog{Minutes: 30, Note: " wrote\nit "}); err != nil {
		t.Fatal(err)
	}
	if got := f.get(f.Member, id); got.Status != "done" || got.Minutes != 30 {
		t.Errorf("after log and finish: %+v", got)
	}
	// The only proof of a finished task stays.
	err := f.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM time_entries WHERE task_id = ?`, id); err != nil {
			return err
		}
		return StillProven(ctx, tx, id)
	})
	if !errors.As(err, &bad) {
		t.Errorf("removed the only time of a finished task: %v", err)
	}
	if got := f.get(f.Member, id); got.Minutes != 30 {
		t.Errorf("entry gone: %+v", got)
	}
}

func TestEarlierFinishCanBeRestored(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "old", Status: "done"}) // finished before hours were required
	if err := f.s.SetStatus(ctx, f.Member, id, "archived"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetStatus(ctx, f.Member, id, "done"); err != nil {
		t.Errorf("archived after finishing: %v", err)
	}
	if err := f.s.SetStatus(ctx, f.Member, id, "todo"); err != nil {
		t.Fatal(err)
	}
	undo := Patch{Status: new("done"), IfStill: &Patch{Status: new("todo")}}
	if err := f.s.Update(ctx, f.Member, id, undo); err != nil {
		t.Errorf("undo of a reopen: %v", err)
	}
	if got := f.get(f.Member, id); got.Status != "done" || got.CompletedAt != core.Stamp(now) {
		t.Errorf("restored %+v", got)
	}
}
