package tasks

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/store"
)

func TestFullNameAfterAt(t *testing.T) {
	e := setup(t)
	nila := e.AddUser("Nila Stone", "stone@example.com", core.RoleMember)
	kumar := e.AddUser("Ravi Kumar", "kumar@example.com", core.RoleMember)
	sharma := e.AddUser("Ravi Sharma", "sharma@example.com", core.RoleMember)
	tara := e.AddUser("Tara O'Neil", "tara@example.com", core.RoleMember)
	longer := e.AddUser("Ravi Kumar Verma", "verma@example.com", core.RoleMember)

	for i, c := range []struct {
		line, title, due string
		who              []*core.User
	}{
		{"Call the school @Nila Stone tomorrow", "Call the school", "2026-03-11", []*core.User{nila}},
		{"Check @Ravi Kumar", "Check", "", []*core.User{kumar}},
		{"Check @ravi  sharma, friday", "Check", "2026-03-13", []*core.User{sharma}},
		{"Check @Ravi Kumar Verma and @Tara O'Neil", "Check and", "", []*core.User{longer, tara}},
		{"Check @Nila Stonewall", "Check Stonewall", "", []*core.User{nila}},
	} {
		e.post(e.Member, "/tasks/quick", url.Values{"text": {c.line}}, 303)
		task := e.task(int64(i + 1))
		var got, want []int64
		for _, p := range task.Assignees {
			got = append(got, p.ID)
		}
		for _, u := range c.who {
			want = append(want, u.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if task.Title != c.title || task.DueDate != c.due || !slices.Equal(got, want) {
			t.Errorf("%q saved %q due %q for %v, want %v", c.line, task.Title, task.DueDate, got, want)
		}
	}

	preview := e.page(e.Member, "/tasks/preview?text="+url.QueryEscape("Check @Ravi Kumar"), 200)
	has(t, preview, "<strong>Check</strong>", "@ Ravi Kumar")
	lacks(t, preview, "More than one person")
	has(t, e.page(e.Member, "/tasks/preview?text="+url.QueryEscape("Check @Ravi"), 200), "More than one person")

	// The add-subtask box reads names the same way.
	e.post(e.Member, "/tasks/1/subtasks", url.Values{"text": {"Book the hall @Ravi Sharma"}}, 303)
	if task := e.task(6); task.Title != "Book the hall" || !task.AssignedTo(sharma.ID) {
		t.Errorf("subtask saved %+v", task)
	}
}

func TestStaleTicksChangeOnlyWhatWasTicked(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	third := e.AddUser("Tara Third", "tara@example.com", core.RoleMember)
	id := e.add(e.Member, store.NewTask{Title: "Sports day"})
	path := "/tasks/" + id64(id)
	assigned := func() []int64 {
		var ids []int64
		for _, p := range e.task(id).Assignees {
			ids = append(ids, p.ID)
		}
		slices.Sort(ids)
		return ids
	}
	set := func(ids ...int64) {
		t.Helper()
		if err := e.s.Update(ctx, e.Admin, id, store.Patch{Assignees: &ids}); err != nil {
			t.Fatal(err)
		}
	}
	tick := func(form url.Values, ids ...int64) {
		form.Del("assignee")
		for _, x := range ids {
			form.Add("assignee", id64(x))
		}
	}

	stale := e.editForm(id) // Mira only
	set(e.Member.ID, e.Other.ID)
	tick(stale, e.Member.ID, third.ID)
	e.post(e.Member, path, stale, 303)
	if got := assigned(); !slices.Equal(got, []int64{e.Member.ID, e.Other.ID, third.ID}) {
		t.Errorf("adding from an old page: %v", got)
	}

	// Someone removed a person meanwhile: an old tick does not bring them back.
	set(e.Member.ID, e.Other.ID)
	stale = e.editForm(id)
	set(e.Member.ID)
	tick(stale, e.Member.ID, e.Other.ID, third.ID)
	e.post(e.Member, path, stale, 303)
	if got := assigned(); !slices.Equal(got, []int64{e.Member.ID, third.ID}) {
		t.Errorf("an old tick undid a removal: %v", got)
	}

	// Unticking removes that person and nobody else.
	stale = e.editForm(id)
	set(e.Member.ID, e.Other.ID, third.ID)
	tick(stale, e.Member.ID)
	e.post(e.Member, path, stale, 303)
	if got := assigned(); !slices.Equal(got, []int64{e.Member.ID, e.Other.ID}) {
		t.Errorf("unticking: %v", got)
	}
}

func TestPersonChipHidesLeaversFromMembers(t *testing.T) {
	e := setup(t)
	e.exec(`UPDATE users SET active = 0 WHERE id = ?`, e.Other.ID)
	path := "/tasks?tab=all&person=" + id64(e.Other.ID)
	body := e.page(e.Member, path, 200)
	lacks(t, body, "Omar Other")
	has(t, body, `title="Remove this filter">Person &times;</a>`)
	has(t, e.page(e.Admin, path, 200), `value="`+id64(e.Other.ID)+`" selected>Omar Other</option>`)
}

// The 1, 2, 3 and Esc shortcuts hold back only for forms marked data-guard.
func TestTypingIsGuardedOnTheTaskPage(t *testing.T) {
	e := setup(t)
	id := e.add(e.Member, store.NewTask{Title: "Annual day"})
	forms := regexp.MustCompile(`(?s)<form[^>]*>.*?</form>`).FindAllString(e.page(e.Member, "/tasks/"+id64(id), 200), -1)
	typed := 0
	for _, form := range forms {
		open, _, _ := strings.Cut(form, ">")
		if strings.Contains(open, `action="/tasks/quick"`) || !strings.Contains(open, `method="post"`) {
			continue // the shell's UpAdd dialog, which shortcuts leave alone, and search
		}
		if strings.Contains(form, "<textarea") || strings.Contains(form, `type="text"`) {
			typed++
			if !strings.Contains(open, "data-guard") {
				t.Errorf("typing here can be lost to a shortcut: %s>", open)
			}
		}
	}
	if typed != 4 {
		t.Errorf("found %d forms to type in, want the task, subtask, comment and hours forms", typed)
	}
}

// A subtask title with no basis is squeezed to nothing on a phone before the row
// wraps.
func TestSubtaskTitleKeepsRoom(t *testing.T) {
	css, err := staticFiles.ReadFile("static/tasks.css")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\.list-row\.sub > \.trow-title \{ flex: 1 1 \d+px; \}`).Match(css) {
		t.Error("subtask titles have no minimum share of the row")
	}
}
