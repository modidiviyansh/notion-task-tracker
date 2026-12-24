package tasks

import (
	"strings"
	"testing"

	"updesk/internal/store"
)

// Subtasks sit under their task, folded until asked for, and are never split
// from it.
func TestSubtasksNestUnderTheirTask(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	parent := e.add(e.Member, store.NewTask{Title: "family-head", Expected: 600})
	e.add(e.Member, store.NewTask{Title: "first-step", ParentID: parent, Expected: 420})
	e.add(e.Member, store.NewTask{Title: "second-step", ParentID: parent, Expected: 300, Priority: 1})
	e.add(e.Member, store.NewTask{Title: "finished-step", ParentID: parent, Status: "done"})
	e.add(e.Other, store.NewTask{Title: "urgent-elsewhere", Priority: 1})
	under := `data-under="` + id64(parent) + `"`

	page := e.page(lead, "/tasks", 200)
	has(t, page, `data-twist="`+id64(parent)+`" aria-expanded="false"`, "Expand all", "Collapse all",
		"is-child is-folded", "1 completed subtask", "Subtasks add up to 12h, more than the 10h estimate", "10h est")
	lacks(t, page, "finished-step")
	// Parent first, then its subtasks in the order they were written.
	at := func(s string) int { return strings.Index(page, `>`+s+`</a>`) }
	if !(at("family-head") < at("first-step") && at("first-step") < at("second-step")) {
		t.Error("the family is out of order")
	}
	if n := strings.Count(page, under); n != 3 { // two subtasks and the line about the third
		t.Errorf("%d rows under the parent", n)
	}
	// An urgent subtask lifts its family, not itself out of it.
	if at("second-step") < at("family-head") {
		t.Error("a subtask left its family")
	}

	// A search opens what it finds, and names the parent that holds it.
	found := e.page(lead, "/tasks?q=second-step", 200)
	has(t, found, `data-twist="`+id64(parent)+`" aria-expanded="true"`, "is-context", "family-head", "second-step")
	lacks(t, found, "first-step")

	// Completed: the open parent is there only to hold the finished subtask.
	done := e.page(lead, "/tasks?tab=shipped", 200)
	has(t, done, "is-context", "finished-step", under)

	// One page counts families, so none is cut in half.
	branches, more, err := e.s.ListTree(t.Context(), lead, store.Filter{Tab: store.TabFocus, PerPage: 1}, "")
	if err != nil || !more || len(branches) != 1 {
		t.Fatalf("page of one = %d branches, more=%v, %v", len(branches), more, err)
	}
}
