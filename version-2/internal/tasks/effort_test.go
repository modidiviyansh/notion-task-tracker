package tasks

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/store"
)

func TestExpectedHours(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	// Typed into quick add, with the words around it left in the title.
	e.post(e.Member, "/tasks/quick", url.Values{"text": {"Draft the brochure 4h"}}, 303)
	parent := e.task(1)
	if parent.Title != "Draft the brochure" || parent.OwnExpected != 240 || parent.Expected != 240 {
		t.Fatalf("quick add: %q %d %d", parent.Title, parent.OwnExpected, parent.Expected)
	}
	path := "/tasks/" + id64(parent.ID)

	// Cleared, the task adds up its subtasks.
	res := e.post(e.Member, path+"/set", url.Values{"field": {"expected"}, "value": {""}, "next": {path}}, 303)
	undo := e.undo(e.Member, res)
	sub := e.add(e.Member, store.NewTask{Title: "Write copy", ParentID: parent.ID, Expected: 90})
	e.add(e.Member, store.NewTask{Title: "Lay it out", ParentID: parent.ID, Expected: 60})
	if got := e.task(parent.ID); got.Expected != 150 || got.OwnExpected != 0 {
		t.Errorf("sum: %d %d", got.Expected, got.OwnExpected)
	}
	has(t, e.page(e.Member, path, 200), "from subtasks", "2h 30m")

	// Undo puts the typed value back.
	e.post(e.Member, path+"/set", undo, 303)
	if got := e.task(parent.ID); got.OwnExpected != 240 {
		t.Errorf("undo: %d", got.OwnExpected)
	}

	// Over, once more is logged than expected.
	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,?,?,'',?)`,
		e.Member.ID, sub, "2026-03-10", 300, "2026-03-10T05:00:00Z")
	if got := e.task(parent.ID); !got.Over() || got.Minutes != 300 {
		t.Errorf("over: %d of %d", got.Minutes, got.Expected)
	}
	has(t, e.page(e.Member, path, 200), "5h of 4h", "1h over")
	has(t, e.page(e.Member, "/tasks?tab=all", 200), "5h of 4h")

	// The full form saves it, and refuses nonsense without losing the page.
	form := e.editForm(parent.ID)
	form.Set("was_expected", "4h")
	form.Set("expected", "soon")
	has(t, e.post(e.Member, path, form, 400).Body.String(), "Write expected hours", `value="soon"`)
	form.Set("expected", "6:30")
	e.post(e.Member, path, form, 303)
	if got := e.task(parent.ID); got.OwnExpected != 390 {
		t.Errorf("form: %d", got.OwnExpected)
	}

	// A repeat keeps the expected hours.
	r := e.add(e.Member, store.NewTask{Title: "Weekly report", Repeat: "weekly", DueDate: "2026-03-10", Expected: 45})
	e.LogHour(e.Member, r)
	if err := e.s.SetStatus(ctx, e.Member, r, "done"); err != nil {
		t.Fatal(err)
	}
	if next := e.task(e.task(r).RepeatNext); next.OwnExpected != 45 {
		t.Errorf("repeat copy: %d", next.OwnExpected)
	}
}

func TestCommentTypes(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Call the printer"})
	path := "/tasks/" + id64(id)

	// Plain updates alone need no filter.
	e.post(e.Member, path+"/comments", url.Values{"body": {"Started"}}, 303)
	body := e.page(e.Member, path, 200)
	has(t, body, `value="update" data-no-autosubmit checked`, "Internal feedback", "Task notice", "Client note")
	lacks(t, body, "kind-filter")

	e.post(e.Member, path+"/comments", url.Values{"body": {"Waiting on artwork"}, "kind": {"blocker"}}, 303)
	for _, p := range []string{path, path + "?panel=1"} {
		body = e.page(e.Member, p, 200)
		has(t, body, `data-kind="blocker"`, `pill ck-blocker">Blocker`, "Blocker 1", "Update 1")
		if strings.Contains(body, "Link 0") {
			t.Error("a type nobody used is in the filter")
		}
	}

	e.post(e.Member, path+"/comments", url.Values{"body": {"x"}, "kind": {"shout"}}, 303)
	if n := e.count("comments"); n != 2 {
		t.Errorf("%d comments after an unknown type", n)
	}
}
