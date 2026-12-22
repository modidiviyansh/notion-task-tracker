package connect

import (
	"slices"
	"strings"
	"testing"

	"updesk/internal/core"
)

// A name nobody has must not go to whoever it happens to be the start of.
func TestAssigneeIsAFullOrFirstName(t *testing.T) {
	h := newHarness(t)
	h.AddUser("Samantha Rao", "samantha@example.com", core.RoleMember)
	token := h.connect(h.Member).access
	for _, name := range []string{"Sam", "s", "A", "Samantha R"} {
		_, problem := h.call(token, "add_task", map[string]any{"title": "x", "assignees": []string{name}})
		if !strings.Contains(problem, "Nobody on the team is called") {
			t.Errorf("%q: %q", name, problem)
		}
	}
	if n := h.count(`SELECT count(*) FROM tasks`); n != 0 {
		t.Fatalf("%d tasks made", n)
	}
	for i, name := range []string{"samantha rao", "Samantha"} {
		got := h.ok(token, "add_task", map[string]any{"title": "For her " + itoa(int64(i)), "assignees": []string{name}})
		if !slices.Equal(got["assignees"].([]any), []any{"Samantha Rao"}) {
			t.Errorf("%q: %v", name, got["assignees"])
		}
	}
}

// The reply to a repeat must not read like a second task.
func TestRepeatSaysNothingWasAdded(t *testing.T) {
	h := newHarness(t)
	h.AddProject("Alpha")
	h.AddProject("Beta")
	token := h.connect(h.Member).access
	first := h.ok(token, "add_task", map[string]any{"title": "Send invite", "project": "Alpha"})
	if first["already_existed"] != nil || first["note"] != nil {
		t.Errorf("a new task: %v", first)
	}
	again := h.ok(token, "add_task", map[string]any{"title": "Send invite", "project": "Beta",
		"assignees": []string{"Omar Other"}, "due_date": "2026-02-01"})
	if again["key"] != first["key"] || again["already_existed"] != true || again["note"] == nil {
		t.Errorf("a repeat: %v", again)
	}
	sub := map[string]any{"parent": first["key"], "title": "Book the room"}
	if got := h.ok(token, "add_subtask", sub); got["already_existed"] != nil {
		t.Errorf("a new subtask: %v", got)
	}
	if got := h.ok(token, "add_subtask", sub); got["already_existed"] != true {
		t.Errorf("a repeated subtask: %v", got)
	}
}
