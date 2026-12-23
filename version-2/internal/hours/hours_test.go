package hours_test

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/hours"
	"updesk/internal/store"
)

// Wednesday 14 January 2026; that week starts Monday the 12th.
const (
	today = "2026-01-14"
	week  = "2026-01-12"
)

type env struct {
	*coretest.Env
	t *testing.T
}

func setup(t *testing.T) env {
	e := coretest.New(t)
	e.SetNow(time.Date(2026, 1, 14, 6, 0, 0, 0, time.UTC))
	hours.Register(e.App)
	return env{e, t}
}

// task makes a task as the admin, assigned to these people.
func (e env) task(title string, parent int64, people ...*core.User) int64 {
	e.t.Helper()
	ids := []int64{}
	for _, p := range people {
		ids = append(ids, p.ID)
	}
	id, err := store.New(e.App).Create(context.Background(), e.Admin, store.NewTask{Title: title, ParentID: parent, Assignees: ids})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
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

// post expects a redirect carrying a message of the given kind.
func (e env) post(u *core.User, path string, form url.Values, kind string) string {
	e.t.Helper()
	res := e.Post(u, path, form)
	got, message := flash(e.t, res)
	if res.Code != http.StatusSeeOther || got != kind {
		e.t.Fatalf("POST %s as %s: status %d, flash %q %q, want %q", path, u.Name, res.Code, got, message, kind)
	}
	return message
}

// refused expects the page back with a complaint and the form still there.
func (e env) refused(u *core.User, path string, form url.Values) {
	e.t.Helper()
	res := e.Post(u, path, form)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "flash-error") {
		e.t.Fatalf("POST %s %v as %s: status %d, want a refusal", path, form, u.Name, res.Code)
	}
}

func entryForm(task int64, day, spent, note string) url.Values {
	return url.Values{"task_id": {strconv.FormatInt(task, 10)}, "day": {day}, "hours": {spent}, "note": {note}}
}

func (e env) count(query string, args ...any) (n int) {
	e.t.Helper()
	if err := e.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) minutes(u *core.User) int {
	return e.count(`SELECT COALESCE(sum(minutes),0) FROM time_entries WHERE user_id = ?`, u.ID)
}

func (e env) page(u *core.User, path string) string {
	e.t.Helper()
	res := e.Get(u, path)
	if res.Code != http.StatusOK {
		e.t.Fatalf("GET %s: status %d", path, res.Code)
	}
	return res.Body.String()
}

func (e env) submittedAt(u *core.User) string {
	e.t.Helper()
	var s string
	if err := e.RDB.QueryRow(`SELECT submitted_at FROM timesheets WHERE user_id = ? AND week_start = ?`, u.ID, week).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestLoggingNeedsAVisibleTask(t *testing.T) {
	e := setup(t)
	parent := e.task("Secret parent", 0, e.Other)
	child := e.task("Shared child", parent, e.Member)

	for _, id := range []int64{parent, 9999} {
		if res := e.Post(e.Member, "/hours", entryForm(id, today, "1", "")); res.Code != http.StatusNotFound {
			t.Errorf("task %d: status %d, want 404", id, res.Code)
		}
	}
	if e.minutes(e.Member) != 0 {
		t.Fatal("time was logged on a hidden task")
	}
	e.post(e.Member, "/hours", entryForm(child, today, "1:30", "pairing"), "ok")
	e.post(e.Admin, "/hours", entryForm(parent, today, "2", ""), "ok")
	if e.minutes(e.Member) != 90 || e.minutes(e.Admin) != 120 {
		t.Fatalf("minutes: member %d, admin %d", e.minutes(e.Member), e.minutes(e.Admin))
	}
	// The picker offers only what the person can see, and a hidden parent is
	// never linked or offered in the picker.
	body := e.page(e.Member, "/hours")
	sel := body[strings.Index(body, `<select name="task_id"`):]
	sel = sel[:strings.Index(sel, `</select>`)]
	if !strings.Contains(sel, "Shared child") || strings.Contains(sel, "Secret parent") {
		t.Error("picker shows the wrong tasks")
	}
	if strings.Contains(body, "/tasks/"+strconv.FormatInt(parent, 10)) {
		t.Error("hidden parent is linked")
	}
}

func TestHoursArePrivate(t *testing.T) {
	e := setup(t)
	id := e.task("Poster", 0, e.Member, e.Other)
	e.post(e.Member, "/hours", entryForm(id, today, "1", "private-note"), "ok")
	entry := e.count(`SELECT id FROM time_entries`)

	if body := e.page(e.Other, "/hours"); strings.Contains(body, "private-note") {
		t.Error("another member sees the entry")
	}
	if body := e.page(e.Admin, "/hours"); strings.Contains(body, "private-note") {
		t.Error("an admin's own week shows someone else's entry")
	}
	for _, u := range []*core.User{e.Other, e.Admin} {
		if res := e.Post(u, "/hours/"+strconv.Itoa(entry)+"/delete", nil); res.Code != http.StatusNotFound {
			t.Errorf("%s deleting another's entry: status %d, want 404", u.Name, res.Code)
		}
	}
	for _, path := range []string{"/hours/approvals", "/hours/approvals/" + strconv.FormatInt(e.Member.ID, 10) + "/" + week,
		"/hours/export?from=2026-01-01&to=2026-01-31"} {
		if res := e.Get(e.Other, path); res.Code != http.StatusForbidden {
			t.Errorf("member GET %s: status %d, want 403", path, res.Code)
		}
		if res := e.Get(nil, path); res.Code != http.StatusSeeOther {
			t.Errorf("signed out GET %s: status %d, want redirect", path, res.Code)
		}
	}

	// Losing sight of the task hides its title, but the person keeps the hours.
	if err := store.New(e.App).Update(context.Background(), e.Admin, id, store.Patch{Assignees: new([]int64{e.Other.ID})}); err != nil {
		t.Fatal(err)
	}
	body := e.page(e.Member, "/hours")
	if strings.Contains(body, "Poster") || strings.Contains(body, "UP-"+strconv.FormatInt(id, 10)) {
		t.Error("a task that is no longer shared is still named")
	}
	if !strings.Contains(body, "private-note") || !strings.Contains(body, "no longer shared") {
		t.Error("own entry disappeared")
	}
}

func TestDayLimitAndBadInput(t *testing.T) {
	e := setup(t)
	id := e.task("Long day", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(id, today, "23:30", ""), "ok")
	e.refused(e.Member, "/hours", entryForm(id, today, "0.75", ""))
	e.post(e.Member, "/hours", entryForm(id, today, "0:30", ""), "ok")
	e.refused(e.Member, "/hours", entryForm(id, today, "0:01", ""))
	e.post(e.Member, "/hours", entryForm(id, "2026-01-13", "24", ""), "ok")

	for _, f := range []url.Values{
		entryForm(id, "2026-01-12", "0", ""), entryForm(id, "2026-01-12", "25", ""), entryForm(id, "2026-01-12", "-1", ""),
		entryForm(id, "2026-01-12", "1:60", ""), entryForm(id, "2026-01-12", "abc", ""), entryForm(id, "2026-01-12", "", ""),
		entryForm(id, "2026-01-15", "1", ""), // tomorrow
		entryForm(id, "12/01/2026", "1", ""), entryForm(id, "1999-01-01", "1", ""),
		entryForm(0, "2026-01-12", "1", ""), entryForm(id, "2026-01-12", "1", strings.Repeat("x", 501)),
	} {
		e.refused(e.Member, "/hours", f)
	}
	if got := e.minutes(e.Member); got != 2*24*60 {
		t.Fatalf("minutes = %d", got)
	}
}

func TestDayLimitHoldsUnderConcurrency(t *testing.T) {
	e := setup(t)
	id := e.task("Rush", 0, e.Member)
	reqs := make([]*http.Request, 8)
	for i := range reqs {
		reqs[i] = e.Request(e.Member, http.MethodPost, "/hours", strings.NewReader(entryForm(id, today, "7", "").Encode()))
		reqs[i].Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	var wg sync.WaitGroup
	for _, r := range reqs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.Serve(r)
		}()
	}
	wg.Wait()
	if got := e.minutes(e.Member); got != 3*7*60 {
		t.Fatalf("minutes = %d, want three entries of 7h", got)
	}
}

func TestReturnAddressStaysLocal(t *testing.T) {
	e := setup(t)
	id := e.task("From the task page", 0, e.Member)
	for next, want := range map[string]string{
		"/tasks/1":               "/tasks/1",
		"https://evil.example":   "/",
		"//evil.example":         "/",
		"/\\evil.example":        "/",
		"":                       "/hours?week=" + week,
		"/login?next=/elsewhere": "/",
	} {
		f := entryForm(id, today, "0:10", "")
		f.Set("next", next)
		res := e.Post(e.Member, "/hours", f)
		if got := res.Header().Get("Location"); res.Code != http.StatusSeeOther || got != want {
			t.Errorf("next %q: %d to %q, want %q", next, res.Code, got, want)
		}
	}
}

func TestWeekLocking(t *testing.T) {
	e := setup(t)
	id := e.task("Fees", 0, e.Member)
	submit := url.Values{"week": {today}} // any day of the week
	who := strconv.FormatInt(e.Member.ID, 10)
	review := "/hours/approvals/" + who + "/" + week

	e.post(e.Member, "/hours/submit", submit, "error") // nothing logged
	e.post(e.Member, "/hours/submit", url.Values{"week": {"2026-01-19"}}, "error")
	e.post(e.Member, "/hours", entryForm(id, week, "2", ""), "ok")
	entry := "/hours/" + strconv.Itoa(e.count(`SELECT id FROM time_entries`)) + "/delete"
	e.post(e.Member, "/hours/submit", submit, "ok")
	first := e.submittedAt(e.Member)

	locked := func(when string) {
		t.Helper()
		e.post(e.Member, "/hours", entryForm(id, today, "1", ""), "error")
		e.post(e.Member, "/hours", entryForm(id, "2026-01-12", "1", ""), "error")
		e.post(e.Member, entry, nil, "error")
		e.post(e.Member, "/hours/submit", submit, "error")
		if got := e.minutes(e.Member); got != 120 {
			t.Fatalf("%s: minutes changed to %d", when, got)
		}
		if body := e.page(e.Member, "/hours"); !strings.Contains(body, "This week is locked") || strings.Contains(body, "Submit week") {
			t.Errorf("%s: page does not show the week as locked", when)
		}
	}
	locked("submitted")
	// The week before is untouched by the lock.
	e.post(e.Member, "/hours", entryForm(id, "2026-01-11", "1", ""), "ok")
	if _, err := e.DB.Exec(`DELETE FROM time_entries WHERE day = '2026-01-11'`); err != nil {
		t.Fatal(err)
	}

	if body := e.page(e.Admin, "/hours/approvals"); !strings.Contains(body, "Mira Member") {
		t.Error("queue misses the week")
	}
	if body := e.page(e.Admin, review); !strings.Contains(body, "Fees") || !strings.Contains(body, "Send back") {
		t.Error("review page is incomplete")
	}
	for _, action := range []string{"/approve", "/reject"} {
		if res := e.Post(e.Member, review+action, url.Values{"note": {"x"}, "submitted_at": {first}}); res.Code != http.StatusForbidden {
			t.Errorf("member %s: status %d, want 403", action, res.Code)
		}
	}

	e.refused(e.Admin, review+"/reject", url.Values{"note": {"  "}, "submitted_at": {first}})
	locked("rejected without a note")
	e.post(e.Admin, review+"/reject", url.Values{"note": {"Add Tuesday"}, "submitted_at": {first}}, "ok")
	if body := e.page(e.Member, "/hours"); !strings.Contains(body, "Add Tuesday") {
		t.Error("the member does not see why it came back")
	}
	if body := e.page(e.Member, "/hours?week=2026-01-05"); !strings.Contains(body, "was sent back") {
		t.Error("other weeks do not point at the one sent back")
	}

	// Reopened: remove, add, submit again.
	e.post(e.Member, entry, nil, "ok")
	e.post(e.Member, "/hours", entryForm(id, week, "2", ""), "ok")
	entry = "/hours/" + strconv.Itoa(e.count(`SELECT id FROM time_entries`)) + "/delete"
	e.SetNow(time.Date(2026, 1, 14, 7, 0, 0, 0, time.UTC))
	e.post(e.Member, "/hours/submit", submit, "ok")
	second := e.submittedAt(e.Member)

	// An approval from the old page does not cover the new submission.
	e.post(e.Admin, review+"/approve", url.Values{"submitted_at": {first}}, "error")
	e.post(e.Admin, review+"/approve", url.Values{"submitted_at": {second}}, "ok")
	locked("approved")
	e.refused(e.Admin, review+"/reject", url.Values{"note": {"late"}, "submitted_at": {second}})
	locked("after a late rejection")

	for _, path := range []string{"/hours/approvals/999/" + week, "/hours/approvals/" + who + "/2026-01-13"} {
		if res := e.Post(e.Admin, path+"/approve", nil); res.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, res.Code)
		}
	}
}

func TestExport(t *testing.T) {
	e := setup(t)
	id := e.task("=HYPERLINK(1)", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(id, "2026-01-11", "1:30", "+cmd"), "ok") // a Sunday
	e.post(e.Member, "/hours", entryForm(id, week, "0.25", "@sum"), "ok")
	e.post(e.Member, "/hours/submit", url.Values{"week": {"2026-01-11"}}, "ok")

	res := e.Get(e.Admin, "/hours/export?from=2026-01-11&to=2026-01-12")
	if res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %d %v", res.Code, res.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(res.Body.String(), "\ufeff"))).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows %d, %v", len(rows), err)
	}
	for i, want := range [][]string{
		{"2026-01-11", "Mira Member", "'=HYPERLINK(1)", "1.50", "90", "'+cmd", "submitted"},
		{"2026-01-12", "Mira Member", "'=HYPERLINK(1)", "0.25", "15", "'@sum", "open"},
	} {
		r := rows[i+1]
		got := []string{r[0], r[1], r[5], r[6], r[7], r[8], r[9]}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("row %d = %q, want %q", i+1, got, want)
		}
	}
	for _, q := range []string{"", "?from=2026-01-12&to=2026-01-11", "?from=2024-01-01&to=2026-01-01", "?from=x&to=2026-01-01"} {
		res := e.Get(e.Admin, "/hours/export"+q)
		if kind, _ := flash(t, res); res.Code != http.StatusSeeOther || kind != "error" {
			t.Errorf("export%s: status %d", q, res.Code)
		}
	}
}

func TestWeekPagesThroughEntries(t *testing.T) {
	e := setup(t)
	id := e.task("Many", 0, e.Member)
	for range core.PageSize + 1 {
		e.post(e.Member, "/hours", entryForm(id, today, "0:01", ""), "ok")
	}
	first := e.page(e.Member, "/hours")
	if !strings.Contains(first, "page=2") || !strings.Contains(first, "51m") {
		t.Error("no second page, or the total counts only one page")
	}
	if n := strings.Count(e.page(e.Member, "/hours?week="+week+"&page=2"), "/delete\""); n != 1 {
		t.Errorf("page 2 has %d entries", n)
	}
}

func TestWeekViewForm(t *testing.T) {
	e := setup(t)
	old := e.task("Old work", 0, e.Member)
	if err := store.New(e.App).SetStatus(context.Background(), e.Admin, old, "archived"); err != nil {
		t.Fatal(err)
	}
	if body := e.page(e.Member, "/hours"); strings.Contains(body, "Old work") {
		t.Error("an archived task is offered unasked")
	}
	want := `value="` + strconv.FormatInt(old, 10) + `" selected`
	if body := e.page(e.Member, "/hours?task="+strconv.FormatInt(old, 10)); !strings.Contains(body, want) {
		t.Error("the task asked for is not preselected")
	}
	if body := e.page(e.Other, "/hours?task="+strconv.FormatInt(old, 10)); strings.Contains(body, "Old work") {
		t.Error("?task= reveals a hidden task")
	}
	if body := e.page(e.Member, "/hours?week=2026-02-04"); !strings.Contains(body, "has not started") || strings.Contains(body, "Log time") {
		t.Error("a future week still takes entries")
	}
	if body := e.page(e.Member, "/hours?week=nonsense"); !strings.Contains(body, "12 Jan to 18 Jan") {
		t.Error("a bad week does not fall back to this one")
	}
}

func TestHoursInbox(t *testing.T) {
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

	// Submitting empty week fails & leaves no notification.
	e.post(e.Member, "/hours/submit", url.Values{"week": {week}}, "error")
	if countInbox(e.Admin.ID, "hours_submitted") != 0 {
		t.Fatal("failed submit created notification")
	}

	// Member logs time and submits -> Admin & managers notified, not Member.
	tid := e.task("Work", 0, e.Member, mgr)
	e.post(e.Member, "/hours", entryForm(tid, today, "1", ""), "ok")
	e.post(e.Member, "/hours/submit", url.Values{"week": {week}}, "ok")
	if countInbox(e.Admin.ID, "hours_submitted") != 1 || countInbox(mgr.ID, "hours_submitted") != 1 ||
		countInbox(otherMgr.ID, "hours_submitted") != 1 || countInbox(e.Member.ID, "hours_submitted") != 0 {
		t.Fatal("hours_submitted recipients wrong")
	}

	// Manager sends back -> Member gets hours_rejected.
	review := "/hours/approvals/" + strconv.FormatInt(e.Member.ID, 10) + "/" + week
	sub1 := e.submittedAt(e.Member)
	e.post(mgr, review+"/reject", url.Values{"note": {"Add note"}, "submitted_at": {sub1}}, "ok")
	if countInbox(e.Member.ID, "hours_rejected") != 1 {
		t.Fatal("member did not get hours_rejected")
	}

	// Member resubmits, Admin approves -> Member gets hours_approved.
	e.post(e.Member, "/hours/submit", url.Values{"week": {week}}, "ok")
	sub2 := e.submittedAt(e.Member)
	e.post(e.Admin, review+"/approve", url.Values{"submitted_at": {sub2}}, "ok")
	if countInbox(e.Member.ID, "hours_approved") != 1 || countInbox(e.Admin.ID, "hours_approved") != 0 {
		t.Fatal("hours_approved recipients wrong")
	}

	// Manager submits -> ONLY Admin gets hours_submitted (never otherMgr or self).
	e.post(mgr, "/hours", entryForm(tid, today, "2", ""), "ok")
	e.post(mgr, "/hours/submit", url.Values{"week": {week}}, "ok")
	if countInbox(e.Admin.ID, "hours_submitted") != 3 || countInbox(otherMgr.ID, "hours_submitted") != 2 || countInbox(mgr.ID, "hours_submitted") != 2 {
		t.Fatal("manager submit notified non-decider")
	}
}
