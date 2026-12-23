package hours_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core"
)

func TestTeamManagerDecidesMembersWeeksOnly(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	second := e.AddManager("Uma Lead", "uma@example.com")
	everyone := []*core.User{e.Member, e.Other, lead, e.Admin, second}
	task := e.task("Shared job", 0, everyone...)
	for _, u := range everyone {
		e.post(u, "/hours", entryForm(task, today, "1", "note-of-"+u.Email), "ok")
		e.post(u, "/hours/submit", url.Values{"week": {week}}, "ok")
	}
	path := func(u *core.User) string { return "/hours/approvals/" + strconv.FormatInt(u.ID, 10) + "/" + week }
	at := func(u *core.User) url.Values { return url.Values{"submitted_at": {e.submittedAt(u)}} }
	status := func(u *core.User) string {
		t.Helper()
		var s string
		if err := e.RDB.QueryRow(`SELECT status FROM timesheets WHERE user_id = ?`, u.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	queue := e.page(lead, "/hours/approvals")
	if !strings.Contains(queue, path(e.Member)) || !strings.Contains(queue, path(e.Other)) {
		t.Error("queue lacks the members")
	}
	for _, u := range []*core.User{lead, e.Admin, second} {
		if strings.Contains(queue, path(u)) {
			t.Errorf("queue shows %s", u.Name)
		}
		if got := e.Get(lead, path(u)).Code; got != http.StatusNotFound {
			t.Errorf("review of %s: %d", u.Name, got)
		}
		send := at(u)
		send.Set("note", "no")
		if a, b := e.Post(lead, path(u)+"/approve", at(u)).Code, e.Post(lead, path(u)+"/reject", send).Code; a != 404 || b != 404 {
			t.Errorf("deciding %s: %d %d", u.Name, a, b)
		}
		if got := e.Post(lead, path(u)+"/reject", at(u)).Code; got != http.StatusNotFound { // without a reason
			t.Errorf("reject form of %s: %d", u.Name, got)
		}
		if got := status(u); got != "submitted" {
			t.Errorf("%s is %s", u.Name, got)
		}
	}
	if strings.Contains(queue, "Export hours") || strings.Contains(queue, "/hours/export") {
		t.Error("a manager is offered the export")
	}
	if got := e.Get(lead, "/hours/export?from="+today+"&to="+today).Code; got != http.StatusForbidden {
		t.Errorf("export: %d", got)
	}
	if page := e.page(lead, "/hours"); !strings.Contains(page, `Approvals <span class="pill pill-warn">2</span>`) {
		t.Error("the count of weeks to decide is wrong")
	}
	if got := e.Post(e.Member, path(e.Other)+"/approve", at(e.Other)).Code; got != http.StatusForbidden {
		t.Errorf("a member approving: %d", got)
	}

	if page := e.page(lead, path(e.Member)); !strings.Contains(page, "note-of-"+e.Member.Email) {
		t.Error("review lacks the entry")
	}
	form := at(e.Member)
	form.Set("next", "/?view=team")
	res := e.Post(lead, path(e.Member)+"/approve", form)
	if res.Header().Get("Location") != "/?view=team" || status(e.Member) != "approved" {
		t.Errorf("approve: %q %s", res.Header().Get("Location"), status(e.Member))
	}
	form = at(e.Other)
	form.Set("note", "Add the Friday")
	form.Set("next", "https://evil.example/")
	res = e.Post(lead, path(e.Other)+"/reject", form)
	if res.Header().Get("Location") != "/" || status(e.Other) != "rejected" {
		t.Errorf("reject: %q %s", res.Header().Get("Location"), status(e.Other))
	}
	e.post(e.Admin, path(second)+"/approve", at(second), "ok")
}
