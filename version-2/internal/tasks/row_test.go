package tasks

import (
	"net/url"
	"strings"
	"testing"

	"updesk/internal/store"
)

func TestRowsAndCardsChangeATaskInPlace(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Order chairs", DueDate: "2026-03-05"})
	path := "/tasks/" + id64(id)
	for _, on := range []string{"/tasks?tab=all", "/board"} {
		body := e.page(e.Member, on, 200)
		has(t, body, "5 days late",
			`action="`+path+`/status" data-quick`, `aria-label="Status of UP-1"`, `aria-label="Priority of UP-1"`,
			`aria-label="Owner of UP-1"`, `aria-label="Due date of UP-1"`, `aria-label="Mark done: Order chairs"`,
			`name="value" value="2026-03-05" class="is-late"`, `value="`+id64(e.Member.ID)+`" selected>Mira Member`,
			`name="next" value="`+strings.ReplaceAll(on, "&", "&amp;")+`"`)

		// The card menu and board drag offer Undo, back to the same page.
		res := e.post(e.Member, path+"/status", url.Values{"status": {"review"}, "next": {on}}, 303)
		undo := e.undo(e.Member, res)
		if res.Header().Get("Location") != on || undo.Get("field") != "status" || undo.Get("value") != "todo" {
			t.Errorf("%s: %q %v", on, res.Header().Get("Location"), undo)
		}
		e.post(e.Member, path+"/set", undo, 303)
	}

	// A done task's tick reopens it.
	e.LogHour(e.Member, id)
	e.post(e.Member, path+"/set", set("status", "done"), 303)
	has(t, e.page(e.Member, "/board", 200), `name="value" value="todo" aria-label="Reopen: Order chairs"`)

	// Several owners are shown as such, so that a pick cannot drop any.
	e.add(e.Member, store.NewTask{Title: "Both of us", Assignees: []int64{e.Member.ID, e.Other.ID}})
	body := e.page(e.Member, "/tasks?tab=focus", 200)
	has(t, body, `title="Mira Member, Omar Other">`, `several owners</span></a>`)
	lacks(t, body, `aria-label="Owner of UP-2"`)

	// An owner who has left is still shown on their task, and offered on no other.
	e.add(e.Admin, store.NewTask{Title: "Left behind", Assignees: []int64{e.Other.ID}})
	e.add(e.Admin, store.NewTask{Title: "Current", Assignees: []int64{e.Member.ID}})
	e.exec(`UPDATE users SET active = 0 WHERE id = ?`, e.Other.ID)
	body = e.page(e.Admin, "/tasks?tab=focus", 200)
	option := `value="` + id64(e.Other.ID) + `" selected>Omar Other</option>`
	if strings.Count(body, ">Omar Other</option>") != 1 || !strings.Contains(body, option) {
		t.Error("the owner who left is not shown on their task alone")
	}
}

func TestLeadsFilterListsByPerson(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	mira := id64(e.Member.ID)
	body := e.page(lead, "/tasks?tab=slipping&person="+mira, 200)
	has(t, body, `<select name="person" data-autosubmit aria-label="Person">`, `value="`+mira+`" selected>Mira Member`,
		"/tasks?person="+mira+"&amp;tab=all", `href="/tasks?tab=unowned"`)
	lacks(t, body, `<input type="hidden" name="person"`)
	has(t, e.page(lead, "/tasks?tab=upcoming&person="+mira, 200), "person="+mira+"&amp;tab=upcoming&amp;month=")
	lacks(t, e.page(lead, "/tasks?tab=unowned", 200), `aria-label="Person"`)
	lacks(t, e.page(e.Member, "/tasks?tab=all", 200), `aria-label="Person"`)
}
