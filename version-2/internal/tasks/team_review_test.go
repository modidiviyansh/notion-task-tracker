package tasks

import (
	"strings"
	"testing"

	"updesk/internal/store"
)

// A lead can see the whole team's finished and unfinished work, person by person.
func TestTeamStatusReview(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	e.add(e.Member, store.NewTask{Title: "mira-finished", Status: "done"})
	e.add(e.Member, store.NewTask{Title: "mira-pending"})
	e.add(e.Other, store.NewTask{Title: "omar-finished", Status: "done"})

	open := e.page(lead, "/tasks", 200)
	has(t, open, `href="/tasks?tab=shipped">Completed</a>`, `href="/tasks?tab=all">All</a>`, "mira-pending")
	lacks(t, open, "mira-finished")

	done := e.page(lead, "/tasks?tab=shipped", 200)
	has(t, done, "mira-finished", "omar-finished", "<h2>"+e.Member.Name+"</h2>", "1 open &middot; 1 completed")
	lacks(t, done, "mira-pending")

	all := e.page(lead, "/tasks?tab=all", 200)
	has(t, all, "mira-finished", "mira-pending", "omar-finished", "<h2>"+e.Other.Name+"</h2>", "0 open &middot; 1 completed")
	if strings.Index(all, "mira-pending") > strings.Index(all, "mira-finished") {
		t.Error("pending work should come before finished work")
	}

	// A member still sees only their own.
	mine := e.page(e.Member, "/tasks?tab=all", 200)
	has(t, mine, "mira-finished", "mira-pending")
	lacks(t, mine, "omar-finished")
}
