package leave_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/leave"
)

type env struct {
	*coretest.Env
	t *testing.T
}

// Today is Wednesday 14 January 2026.
func setup(t *testing.T) env {
	e := coretest.New(t)
	e.SetNow(time.Date(2026, 1, 14, 6, 0, 0, 0, time.UTC))
	leave.Register(e.App)
	return env{e, t}
}

func flash(t *testing.T, res *httptest.ResponseRecorder) (kind, message string) {
	t.Helper()
	for _, c := range res.Result().Cookies() {
		if c.Name == "__Host-updesk_flash" && c.Value != "" {
			raw, err := base64.RawURLEncoding.DecodeString(c.Value)
			if err != nil {
				t.Fatal(err)
			}
			kind, message, _ = strings.Cut(string(raw), "\n")
		}
	}
	return kind, message
}

func (e env) post(u *core.User, path string, form url.Values, kind string) {
	e.t.Helper()
	res := e.Post(u, path, form)
	got, message := flash(e.t, res)
	if res.Code != http.StatusSeeOther || got != kind {
		e.t.Fatalf("POST %s as %s: status %d, flash %q %q, want %q", path, u.Name, res.Code, got, message, kind)
	}
}

// refused posts a request that must come back as the form with a complaint.
func (e env) refused(u *core.User, f url.Values) {
	e.t.Helper()
	res := e.Post(u, "/leave", f)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "flash-error") {
		e.t.Fatalf("POST /leave %v as %s: status %d, want a refusal", f, u.Name, res.Code)
	}
}

func form(from, to, reason string) url.Values {
	return url.Values{"kind": {"sick"}, "from": {from}, "to": {to}, "reason": {reason}}
}

// ask files a request that must succeed and returns its path.
func (e env) ask(u *core.User, from, to, reason string) string {
	e.t.Helper()
	e.post(u, "/leave", form(from, to, reason), "ok")
	var id int64
	if err := e.RDB.QueryRow(`SELECT max(id) FROM leave_requests`).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return "/leave/" + strconv.FormatInt(id, 10)
}

func (e env) page(u *core.User, path string) string {
	e.t.Helper()
	res := e.Get(u, path)
	if res.Code != http.StatusOK {
		e.t.Fatalf("GET %s: status %d", path, res.Code)
	}
	return res.Body.String()
}

func (e env) status(path string) (s string) {
	e.t.Helper()
	if err := e.RDB.QueryRow(`SELECT status FROM leave_requests WHERE id = ?`, strings.TrimPrefix(path, "/leave/")).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

// away is the "who is away" card of a page.
func away(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "Who is away</h2>")
	card, _, ok2 := strings.Cut(rest, "</section>")
	if !ok || !ok2 {
		t.Fatal("no who-is-away card")
	}
	return card
}

func TestPrivacyBetweenMembers(t *testing.T) {
	e := setup(t)
	path := e.ask(e.Member, "2026-01-20", "2026-01-21", "very-private-reason")

	body := e.page(e.Other, "/leave")
	if strings.Contains(body, "very-private-reason") || strings.Contains(away(t, body), "Mira") {
		t.Error("pending leave is visible to another member")
	}
	for _, p := range []string{"/leave/approvals"} {
		if res := e.Get(e.Other, p); res.Code != http.StatusForbidden {
			t.Errorf("GET %s: %d, want 403", p, res.Code)
		}
	}
	for _, action := range []string{"/approve", "/reject"} {
		if res := e.Post(e.Member, path+action, nil); res.Code != http.StatusForbidden {
			t.Errorf("member %s: %d, want 403", action, res.Code)
		}
	}
	for _, u := range []*core.User{e.Other, e.Admin} {
		if res := e.Post(u, path+"/cancel", nil); res.Code != http.StatusNotFound {
			t.Errorf("%s cancelling another's leave: %d, want 404", u.Name, res.Code)
		}
	}
	if e.status(path) != "pending" {
		t.Fatal("someone else changed the request")
	}
	if q := e.page(e.Admin, "/leave/approvals"); !strings.Contains(q, "very-private-reason") || !strings.Contains(q, "Sick") {
		t.Error("admin cannot see kind and reason")
	}

	e.post(e.Admin, path+"/approve", url.Values{"note": {"private-note"}}, "ok")
	body = e.page(e.Other, "/leave")
	card := away(t, body)
	if !strings.Contains(card, "Mira Member") || !strings.Contains(card, "20 Jan to 21 Jan") {
		t.Errorf("approved leave is not shown: %s", card)
	}
	for _, secret := range []string{"very-private-reason", "private-note"} {
		if strings.Contains(body, secret) {
			t.Errorf("another member sees %q", secret)
		}
	}
	if strings.Contains(card, "Sick") {
		t.Error("the kind of leave is public")
	}
	if own := e.page(e.Member, "/leave"); !strings.Contains(own, "very-private-reason") || !strings.Contains(own, "private-note") {
		t.Error("the owner cannot see their own request")
	}
}

func TestWhoIsAwayDropsPastAndRejected(t *testing.T) {
	e := setup(t)
	past := e.ask(e.Member, "2026-01-12", "2026-01-13", "")
	no := e.ask(e.Other, "2026-01-14", "", "")
	e.post(e.Admin, past+"/approve", nil, "ok")
	e.post(e.Admin, no+"/reject", nil, "ok")
	if card := away(t, e.page(e.Admin, "/leave")); !strings.Contains(card, "Everyone is up and about") {
		t.Errorf("card = %s", card)
	}
}

func TestOverlapRefused(t *testing.T) {
	e := setup(t)
	path := e.ask(e.Member, "2026-02-10", "2026-02-12", "")
	overlapping := []url.Values{
		form("2026-02-10", "2026-02-12", ""), form("2026-02-12", "2026-02-14", ""), form("2026-02-08", "2026-02-10", ""),
		form("2026-02-11", "", ""), form("2026-02-01", "2026-02-28", ""),
	}
	for _, f := range overlapping {
		e.refused(e.Member, f)
	}
	e.ask(e.Member, "2026-02-13", "", "") // the day after is free
	e.ask(e.Other, "2026-02-10", "", "")  // other people do not clash

	e.post(e.Admin, path+"/approve", nil, "ok")
	e.refused(e.Member, overlapping[0]) // approved blocks too

	cancelled := e.ask(e.Member, "2026-03-02", "", "")
	e.post(e.Member, cancelled+"/cancel", nil, "ok")
	rejected := e.ask(e.Member, "2026-03-02", "", "")
	e.post(e.Admin, rejected+"/reject", nil, "ok")
	e.ask(e.Member, "2026-03-02", "", "")
}

func TestOnlyPendingChanges(t *testing.T) {
	e := setup(t)
	path := e.ask(e.Member, "2026-02-02", "", "")
	e.post(e.Admin, path+"/approve", nil, "ok")
	e.post(e.Member, path+"/cancel", nil, "error")
	e.post(e.Admin, path+"/reject", nil, "error")
	if e.status(path) != "approved" {
		t.Fatal("approved leave changed")
	}
	other := e.ask(e.Member, "2026-02-03", "", "")
	e.post(e.Member, other+"/cancel", nil, "ok")
	e.post(e.Admin, other+"/approve", nil, "error")
	if e.status(other) != "cancelled" {
		t.Fatal("cancelled leave was approved")
	}
	if res := e.Post(e.Admin, "/leave/999/approve", nil); res.Code != http.StatusNotFound {
		t.Errorf("unknown request: %d", res.Code)
	}
}

func TestRequestRules(t *testing.T) {
	e := setup(t)
	half := form("2026-02-02", "2026-02-03", "")
	half.Set("half_day", "1")
	badKind := form("2026-02-02", "", "")
	badKind.Set("kind", "holiday")
	for _, f := range []url.Values{
		half, badKind, form("", "", ""), form("2026-02-30", "", ""), form("2026-02-03", "2026-02-02", ""),
		form("2026-02-02", "soon", ""), form("2026-01-01", "2027-06-01", ""), form("1999-01-01", "", ""),
		form("2026-02-02", "", strings.Repeat("x", 501)),
	} {
		e.refused(e.Member, f)
	}
	half.Set("to", "")
	e.post(e.Member, "/leave", half, "ok")
	var n int
	if err := e.RDB.QueryRow(`SELECT count(*) FROM leave_requests WHERE half_day = 1 AND end_date = start_date`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("half days = %d, %v", n, err)
	}
	if !strings.Contains(e.page(e.Member, "/leave"), "half day") {
		t.Error("half day is not shown")
	}
}

func TestLeaveInboxAndChat(t *testing.T) {
	e := setup(t)
	mgr := e.AddManager("Sam Manager", "sam@example.com")
	otherMgr := e.AddManager("Rita Manager", "rita@example.com")

	countInbox := func(uid int64, kind string) int {
		var n int
		if err := e.RDB.QueryRow(`SELECT count(*) FROM inbox WHERE user_id = ? AND kind = ?`, uid, kind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Member requests leave -> Admin and both managers get leave_asked; Member does not.
	// Google Chat gets name + dates, NEVER kind ('sick') or reason.
	path := e.ask(e.Member, "2026-02-02", "2026-02-04", "secret-medical-reason")
	if countInbox(e.Admin.ID, "leave_asked") != 1 || countInbox(mgr.ID, "leave_asked") != 1 ||
		countInbox(otherMgr.ID, "leave_asked") != 1 || countInbox(e.Member.ID, "leave_asked") != 0 {
		t.Fatalf("member request notifications wrong: admin=%d mgr=%d self=%d",
			countInbox(e.Admin.ID, "leave_asked"), countInbox(mgr.ID, "leave_asked"), countInbox(e.Member.ID, "leave_asked"))
	}
	chats := e.Chats()
	if len(chats) != 1 || !strings.Contains(chats[0], "Mira Member") || !strings.Contains(chats[0], "2 Feb to 4 Feb") ||
		strings.Contains(chats[0], "secret-medical-reason") || strings.Contains(strings.ToLower(chats[0]), "sick") {
		t.Errorf("chat = %v", chats)
	}

	// Overlapping request is refused & rolled back: no new inbox or Chat.
	e.refused(e.Member, form("2026-02-03", "", "overlap"))
	if countInbox(e.Admin.ID, "leave_asked") != 1 || len(e.Chats()) != 1 {
		t.Fatal("refused leave request created notification or chat")
	}

	// Manager approves Member's leave -> Member gets leave_approved; manager does not.
	e.post(mgr, path+"/approve", nil, "ok")
	if countInbox(e.Member.ID, "leave_approved") != 1 || countInbox(mgr.ID, "leave_approved") != 0 {
		t.Fatal("leave approve notification wrong")
	}

	// Manager requests leave -> ONLY Admin gets leave_asked (not otherMgr, not self).
	mgrPath := e.ask(mgr, "2026-02-10", "", "break")
	if countInbox(e.Admin.ID, "leave_asked") != 2 || countInbox(otherMgr.ID, "leave_asked") != 1 || countInbox(mgr.ID, "leave_asked") != 1 {
		t.Fatal("manager leave request notified non-decider")
	}
	// Admin rejects Manager's leave -> Manager gets leave_rejected.
	e.post(e.Admin, mgrPath+"/reject", nil, "ok")
	if countInbox(mgr.ID, "leave_rejected") != 1 {
		t.Fatal("manager did not receive leave_rejected")
	}
}
