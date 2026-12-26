package hours_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/core"
)

func TestTeamManagerDecidesMembersWeeksOnly(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	second := e.AddManager("Uma Lead", "uma@example.com")
	e.exec(`UPDATE users SET created_at = '2025-01-01T00:00:00Z'`)
	everyone := []*core.User{e.Member, e.Other, lead, e.Admin, second}
	task := e.task("Shared job", 0, everyone...)
	for _, u := range everyone {
		e.log(u, task, today, "1", "note-of-"+u.Email)
		e.submit(u, today)
	}
	at := func(u *core.User) url.Values { return url.Values{"submitted_at": {e.token(u)}} }

	queue := e.page(lead, "/hours/approvals")
	if !strings.Contains(queue, review(e.Member)) || !strings.Contains(queue, review(e.Other)) {
		t.Error("queue lacks the members")
	}
	for _, u := range []*core.User{lead, e.Admin, second} {
		if strings.Contains(queue, review(u)) {
			t.Errorf("queue shows %s", u.Name)
		}
		if got := e.Get(lead, review(u)).Code; got != http.StatusNotFound {
			t.Errorf("review of %s: %d", u.Name, got)
		}
		send := at(u)
		send.Set("note", "no")
		if a, b := e.Post(lead, review(u)+"/approve", at(u)).Code, e.Post(lead, review(u)+"/reject", send).Code; a != 404 || b != 404 {
			t.Errorf("deciding %s: %d %d", u.Name, a, b)
		}
		if got := e.dayStatus(u, today); got != "submitted" {
			t.Errorf("%s is %s", u.Name, got)
		}
	}
	for _, path := range []string{"/hours/approvals/999/" + week, strings.TrimSuffix(review(e.Member), week) + yesterday} {
		if res := e.Post(e.Admin, path+"/approve", nil); res.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, res.Code)
		}
	}
	if strings.Contains(queue, "Export hours") || strings.Contains(queue, "/hours/export") {
		t.Error("a manager is offered the export")
	}
	if got := e.Get(lead, "/hours/export?from="+today+"&to="+today).Code; got != http.StatusForbidden {
		t.Errorf("export: %d", got)
	}
	if page := e.page(lead, "/hours?week="+week); !strings.Contains(page, `Approvals <span class="pill pill-warn">2</span>`) {
		t.Error("the count of weeks to decide is wrong")
	}
	for _, action := range []string{"/approve", "/reject"} {
		form := at(e.Other)
		form.Set("note", "x")
		if got := e.Post(e.Member, review(e.Other)+action, form).Code; got != http.StatusForbidden {
			t.Errorf("a member %s: %d", action, got)
		}
	}

	form := at(e.Other)
	form.Set("note", "Add the Friday")
	form.Set("next", "https://evil.example/")
	res := e.Post(lead, review(e.Other)+"/reject", form)
	if res.Header().Get("Location") != "/" || e.dayStatus(e.Other, today) != "sent_back" {
		t.Errorf("reject: %q %s", res.Header().Get("Location"), e.dayStatus(e.Other, today))
	}
	e.post(e.Admin, review(second)+"/approve", at(second), "ok")
}
