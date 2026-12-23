package leave_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/core"
)

func TestTeamManagerDecidesMembersLeaveOnly(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	second := e.AddManager("Uma Lead", "uma@example.com")
	members := e.ask(e.Member, "2026-02-02", "", "dentist")
	theirs := e.ask(e.Other, "2026-02-03", "", "wedding")
	own := e.ask(lead, "2026-02-04", "", "own-reason")
	admins := e.ask(e.Admin, "2026-02-05", "", "admin-reason")
	peers := e.ask(second, "2026-02-06", "", "peer-reason")

	queue := e.page(lead, "/leave/approvals")
	for _, want := range []string{"dentist", "wedding", "Sick", members + "/approve"} {
		if !strings.Contains(queue, want) {
			t.Errorf("queue lacks %q", want)
		}
	}
	for _, not := range []string{"own-reason", "admin-reason", "peer-reason", admins + "/approve"} {
		if strings.Contains(queue, not) {
			t.Errorf("queue shows %q", not)
		}
	}
	if page := e.page(lead, "/leave"); !strings.Contains(page, `Approvals <span class="pill pill-warn">2</span>`) {
		t.Error("the count of requests to decide is wrong")
	}

	for _, refused := range []string{own, admins, peers, "/leave/999"} {
		for _, what := range []string{"/approve", "/reject"} {
			if got := e.Post(lead, refused+what, nil).Code; got != http.StatusNotFound {
				t.Errorf("POST %s%s: %d", refused, what, got)
			}
		}
	}
	for _, path := range []string{own, admins, peers} {
		if got := e.status(path); got != "pending" {
			t.Errorf("%s is %s", path, got)
		}
	}
	for _, u := range []*core.User{e.Member, e.Other} {
		if got := e.Post(u, members+"/approve", nil).Code; got != http.StatusForbidden {
			t.Errorf("%s approving: %d", u.Name, got)
		}
		if got := e.Get(u, "/leave/approvals").Code; got != http.StatusForbidden {
			t.Errorf("%s queue: %d", u.Name, got)
		}
	}

	// "next" goes back to where the button was, if it is on this site.
	for next, want := range map[string]string{"/?view=team": "/?view=team", "https://evil.example/x": "/", "//evil.example": "/"} {
		if _, err := e.DB.Exec(`UPDATE leave_requests SET status = 'pending'`); err != nil {
			t.Fatal(err)
		}
		res := e.Post(lead, members+"/approve", url.Values{"next": {next}})
		if res.Code != http.StatusSeeOther || res.Header().Get("Location") != want || e.status(members) != "approved" {
			t.Errorf("next %q: %d %q %s", next, res.Code, res.Header().Get("Location"), e.status(members))
		}
	}
	if res := e.Post(lead, theirs+"/reject", nil); res.Header().Get("Location") != "/leave/approvals" || e.status(theirs) != "rejected" {
		t.Errorf("reject: %q %s", res.Header().Get("Location"), e.status(theirs))
	}
	// An admin still decides anyone's.
	e.post(e.Admin, peers+"/approve", nil, "ok")
	e.post(e.Admin, own+"/reject", nil, "ok")
}
