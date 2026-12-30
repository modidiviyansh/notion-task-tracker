package hours_test

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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
	today     = "2026-01-14"
	yesterday = "2026-01-13"
	week      = "2026-01-12"
)

type env struct {
	*coretest.Env
	t *testing.T
}

func setup(t *testing.T) env {
	e := coretest.New(t)
	e.SetNow(time.Date(2026, 1, 14, 6, 0, 0, 0, time.UTC))
	hours.Register(e.App)
	x := env{e, t}
	x.exec(`UPDATE users SET created_at = '2025-01-01T00:00:00Z'`) // they were here already
	return x
}

func (e env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.DB.Exec(query, args...); err != nil {
		e.t.Fatal(err)
	}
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

func (e env) status(u *core.User, task int64, status string) {
	e.t.Helper()
	if err := store.New(e.App).SetStatus(context.Background(), u, task, status); err != nil {
		e.t.Fatal(err)
	}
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
		e.t.Fatalf("POST %s %v as %s: status %d, flash %q %q, want %q", path, form, u.Name, res.Code, got, message, kind)
	}
	return message
}

// shows expects the page back with a complaint and these things on it.
func shows(t *testing.T, res *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "flash-error") {
		kind, message := flash(t, res)
		t.Fatalf("status %d (%s %s), want the page back with a complaint", res.Code, kind, message)
	}
	for _, w := range want {
		if !strings.Contains(res.Body.String(), w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

func entryForm(task int64, day, spent, note string) url.Values {
	return url.Values{"task_id": {num(task)}, "day": {day}, "hours": {spent}, "note": {note}}
}

func num(n int64) string { return strconv.FormatInt(n, 10) }

func (e env) count(query string, args ...any) (n int) {
	e.t.Helper()
	if err := e.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) str(query string, args ...any) (s string) {
	e.t.Helper()
	if err := e.RDB.QueryRow(query, args...).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e env) minutes(u *core.User) int {
	return e.count(`SELECT COALESCE(sum(minutes),0) FROM all_time WHERE user_id = ?`, u.ID)
}

func (e env) page(u *core.User, path string) string {
	e.t.Helper()
	res := e.Get(u, path)
	if res.Code != http.StatusOK {
		e.t.Fatalf("GET %s: status %d", path, res.Code)
	}
	return res.Body.String()
}

var (
	tagRE      = regexp.MustCompile(`(?s)<input\b[^>]*>|<textarea\b[^>]*>.*?</textarea>|<select\b[^>]*>.*?</select>`)
	nameRE     = regexp.MustCompile(`\sname="([^"]*)"`)
	valueRE    = regexp.MustCompile(`\svalue="([^"]*)"`)
	optionRE   = regexp.MustCompile(`<option value="([^"]*)"( selected)?`)
	textareaRE = regexp.MustCompile(`(?s)<textarea\b[^>]*>(.*)</textarea>`)
)

func first(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

// fields reads the diary's form as a browser would send it.
func fields(t *testing.T, body string) url.Values {
	t.Helper()
	i := strings.Index(body, `<form method="post" action="/hours/day`)
	if i < 0 {
		t.Fatal("no diary form on the page")
	}
	body = body[i:]
	body = body[:strings.Index(body, "</form>")]
	f := url.Values{}
	for _, tag := range tagRE.FindAllString(body, -1) {
		head := tag[:strings.Index(tag, ">")+1]
		name := first(nameRE, head)
		switch {
		case strings.HasPrefix(tag, "<textarea"):
			f.Add(name, first(textareaRE, tag))
		case strings.HasPrefix(tag, "<select"):
			chosen := ""
			for i, o := range optionRE.FindAllStringSubmatch(tag, -1) {
				if i == 0 || o[2] != "" {
					chosen = o[1]
				}
			}
			f.Add(name, chosen)
		case strings.Contains(head, `type="checkbox"`) && !strings.Contains(head, " checked"):
		default:
			f.Add(name, first(valueRE, head))
		}
	}
	return f
}

// diary opens a day's form.
func (e env) diary(u *core.User, day string) url.Values {
	e.t.Helper()
	return fields(e.t, e.page(u, "/hours?day="+day))
}

// press sends the form with one button, and returns the form that came back.
func (e env) press(u *core.User, f url.Values, button, value string) (url.Values, string) {
	e.t.Helper()
	f.Set(button, value)
	res := e.Post(u, "/hours/day", f)
	f.Del(button)
	if res.Code != http.StatusOK {
		kind, message := flash(e.t, res)
		e.t.Fatalf("%s=%s: status %d, %s %s", button, value, res.Code, kind, message)
	}
	return fields(e.t, res.Body.String()), res.Body.String()
}

// log adds one entry the way the task page does.
func (e env) log(u *core.User, task int64, day, spent, note string) {
	e.t.Helper()
	e.post(u, "/hours", entryForm(task, day, spent, note), "ok")
}

// submit submits a day with whatever is saved on it.
func (e env) submit(u *core.User, day string) {
	e.t.Helper()
	f := e.diary(u, day)
	f.Set("do", "submit")
	e.post(u, "/hours/day", f, "ok")
}

func (e env) dayStatus(u *core.User, day string) string {
	e.t.Helper()
	s, err := store.DayStatus(context.Background(), e.RDB, u.ID, day)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// token is what a lead's page holds for this week.
func (e env) token(u *core.User) string {
	e.t.Helper()
	return e.str(`SELECT COALESCE(max(submitted_at),'') FROM diary_days WHERE user_id = ? AND status = 'submitted'`, u.ID)
}

func review(u *core.User) string { return "/hours/approvals/" + num(u.ID) + "/" + week }

func TestLoggingNeedsAVisibleTask(t *testing.T) {
	e := setup(t)
	parent := e.task("Secret parent", 0, e.Other)
	child := e.task("Shared child", parent, e.Member)

	for _, id := range []int64{parent, 9999} {
		if res := e.Post(e.Member, "/hours", entryForm(id, today, "1", "x")); res.Code != http.StatusNotFound {
			t.Errorf("task %d: status %d, want 404", id, res.Code)
		}
	}
	res := e.Post(e.Member, "/hours", entryForm(parent, today, "abc", "x"))
	if res.Code != http.StatusBadRequest || strings.Contains(res.Body.String(), "Secret parent") {
		t.Errorf("a refused form names a hidden task (status %d)", res.Code)
	}
	if e.minutes(e.Member) != 0 {
		t.Fatal("time was logged on a hidden task")
	}
	e.log(e.Member, child, today, "1:30", "pairing")
	e.log(e.Admin, parent, today, "2", "review")
	if e.minutes(e.Member) != 90 || e.minutes(e.Admin) != 120 {
		t.Fatalf("minutes: member %d, admin %d", e.minutes(e.Member), e.minutes(e.Admin))
	}
	body := e.page(e.Member, "/hours")
	if strings.Contains(body, "/tasks/"+num(parent)) {
		t.Error("hidden parent is linked")
	}
}

func TestHoursArePrivate(t *testing.T) {
	e := setup(t)
	id := e.task("Poster", 0, e.Member, e.Other)
	e.log(e.Member, id, today, "1", "private-note")
	f := e.diary(e.Member, today)
	f, _ = e.press(e.Member, f, "add", "meeting")
	f.Set("hours_n1", "1")
	f.Set("note_n1", "secret-meeting")
	f.Set("blockers", "secret-blocker")
	e.post(e.Member, "/hours/day", f, "ok")
	entry := num(int64(e.count(`SELECT id FROM time_entries`)))
	other := num(int64(e.count(`SELECT id FROM other_time`)))

	// Nobody else's diary or week shows it, a lead's included.
	for _, u := range []*core.User{e.Other, e.Admin} {
		for _, path := range []string{"/hours", "/hours?day=" + today, "/hours?week=" + week} {
			body := e.page(u, path)
			for _, secret := range []string{"private-note", "secret-meeting", "secret-blocker"} {
				if strings.Contains(body, secret) {
					t.Errorf("%s sees %s on %s", u.Name, secret, path)
				}
			}
		}
		// Nor can it be edited or removed.
		for _, key := range []string{"t" + entry, "o" + other} {
			if res := e.Post(u, "/hours/day", url.Values{"day": {today}, "remove": {key}}); res.Code != http.StatusNotFound {
				t.Errorf("%s removing %s: status %d, want 404", u.Name, key, res.Code)
			}
			res := e.Post(u, "/hours/day", url.Values{"day": {today}, "row": {key},
				"hours_" + key: {"5"}, "note_" + key: {"hacked"}, "was_hours_" + key: {"1"}, "was_note_" + key: {"x"}})
			if res.Code != http.StatusNotFound {
				t.Errorf("%s editing %s: status %d, want 404", u.Name, key, res.Code)
			}
		}
	}
	if e.minutes(e.Member) != 120 {
		t.Fatal("someone else changed the hours")
	}
	for _, path := range []string{"/hours/approvals", review(e.Member), "/hours/team",
		"/hours/export?from=2026-01-01&to=2026-01-31"} {
		if res := e.Get(e.Other, path); res.Code != http.StatusForbidden {
			t.Errorf("member GET %s: status %d, want 403", path, res.Code)
		}
		if res := e.Get(nil, path); res.Code != http.StatusSeeOther {
			t.Errorf("signed out GET %s: status %d, want redirect", path, res.Code)
		}
	}
	for _, path := range []string{"/hours", "/hours/day", "/hours/reopen"} {
		if res := e.Post(nil, path, url.Values{"day": {today}}); res.Code != http.StatusSeeOther {
			t.Errorf("signed out POST %s: status %d", path, res.Code)
		}
	}

	// Losing sight of the task hides its title, but the person keeps the hours.
	if err := store.New(e.App).Update(context.Background(), e.Admin, id, store.Patch{Assignees: new([]int64{e.Other.ID})}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/hours", "/hours?week=" + week} {
		body := e.page(e.Member, path)
		if strings.Contains(body, "Poster") || strings.Contains(body, core.Key(id)) || strings.Contains(body, `name="hours_t`+entry) {
			t.Errorf("%s names or offers to edit a task no longer shared", path)
		}
		if !strings.Contains(body, "private-note") || !strings.Contains(body, "no longer shared") {
			t.Errorf("%s: own entry disappeared", path)
		}
	}
	// The rest of the day still saves, and the entry can be removed.
	f = e.diary(e.Member, today)
	f.Set("blockers", "still saves")
	e.post(e.Member, "/hours/day", f, "ok")
	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "remove": {"t" + entry}}, "ok")
}

func TestDayHolds24HoursAndBadInput(t *testing.T) {
	e := setup(t)
	id := e.task("Long day", 0, e.Member)
	e.log(e.Member, id, today, "23:30", "long")

	// Meetings count towards the same day.
	f, _ := e.press(e.Member, e.diary(e.Member, today), "add", "meeting")
	f.Set("hours_n1", "0:45")
	f.Set("note_n1", "too much")
	shows(t, e.Post(e.Member, "/hours/day", f), "24 hours", `value="0:45"`, `value="too much"`)
	f.Set("hours_n1", "30m")
	e.post(e.Member, "/hours/day", f, "ok")
	shows(t, e.Post(e.Member, "/hours", entryForm(id, today, "0:01", "over")), "24 hours")
	e.log(e.Member, id, yesterday, "24", "all of it")

	for _, form := range []url.Values{
		entryForm(id, week, "0", "x"), entryForm(id, week, "25", "x"), entryForm(id, week, "-1", "x"),
		entryForm(id, week, "1:60", "x"), entryForm(id, week, "abc", "x"), entryForm(id, week, "", "x"),
		entryForm(id, "2026-01-15", "1", "x"), // tomorrow
		entryForm(id, "12/01/2026", "1", "x"), entryForm(id, "1999-01-01", "1", "x"),
		entryForm(0, week, "1", "x"), entryForm(id, week, "1", ""), entryForm(id, week, "1", "  "),
		entryForm(id, week, "1", strings.Repeat("x", 501)),
	} {
		shows(t, e.Post(e.Member, "/hours", form))
	}
	back := entryForm(id, week, "nope", "kept words")
	back.Set("next", "/tasks/1#hours")
	shows(t, e.Post(e.Member, "/hours", back), "Write hours like", `value="`+num(id)+`" selected`,
		`value="nope"`, `value="kept words"`, `value="`+week+`"`, `name="next" value="/tasks/1#hours"`)
	if got := e.minutes(e.Member); got != 2*24*60 {
		t.Fatalf("minutes = %d", got)
	}
}

func TestDayLimitHoldsUnderConcurrency(t *testing.T) {
	e := setup(t)
	id := e.task("Rush", 0, e.Member)
	reqs := make([]*http.Request, 8)
	for i := range reqs {
		reqs[i] = e.Request(e.Member, http.MethodPost, "/hours", strings.NewReader(entryForm(id, today, "7", "rush").Encode()))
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
		"":                       "/hours?day=" + today,
		"/login?next=/elsewhere": "/",
	} {
		f := entryForm(id, today, "0:10", "x")
		f.Set("next", next)
		res := e.Post(e.Member, "/hours", f)
		if got := res.Header().Get("Location"); res.Code != http.StatusSeeOther || got != want {
			t.Errorf("next %q: %d to %q, want %q", next, res.Code, got, want)
		}
		res = e.Post(e.Member, "/hours/reopen", url.Values{"day": {today}, "next": {next}})
		if got := res.Header().Get("Location"); res.Code != http.StatusSeeOther || got != want {
			t.Errorf("reopen next %q: %d to %q, want %q", next, res.Code, got, want)
		}
	}
}

// Every state of a day, against every way of writing to it.
func TestDayLockStates(t *testing.T) {
	e := setup(t)
	id := e.task("Fees", 0, e.Member)
	e.log(e.Member, id, today, "2", "counting")
	f, _ := e.press(e.Member, e.diary(e.Member, today), "add", "standup")
	e.post(e.Member, "/hours/day", f, "ok")
	entry := "t" + num(int64(e.count(`SELECT id FROM time_entries`)))
	other := "o" + num(int64(e.count(`SELECT id FROM other_time`)))
	stale := e.diary(e.Member, today) // a tab left open
	stale.Set("hours_"+entry, "5")
	stale.Set("blockers", "stale")

	open := func(when string) {
		t.Helper()
		body := e.page(e.Member, "/hours")
		for _, want := range []string{`action="/hours/day`, `value="submit"`, `name="hours_` + entry, `value="standup"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the day lacks %q", when, want)
			}
		}
		f := e.diary(e.Member, today)
		f.Set("blockers", when)
		e.post(e.Member, "/hours/day", f, "ok")
		e.log(e.Member, id, today, "0:01", when)
		last := "t" + num(int64(e.count(`SELECT max(id) FROM time_entries`)))
		e.post(e.Member, "/hours/day", url.Values{"day": {today}, "remove": {last}}, "ok")
		e.press(e.Member, e.diary(e.Member, today), "add", "meeting")
	}
	locked := func(when string) {
		t.Helper()
		before := e.str(`SELECT group_concat(minutes || note) FROM all_time`) + e.str(`SELECT blockers FROM diary_days`)
		e.post(e.Member, "/hours/day", stale, "error")
		submit := url.Values{"day": {today}, "do": {"submit"}}
		e.post(e.Member, "/hours/day", submit, "error")
		for _, add := range []string{"standup", "meeting", "other", "task"} {
			e.post(e.Member, "/hours/day", url.Values{"day": {today}, "add": {add}, "add_task": {num(id)}}, "error")
		}
		for _, key := range []string{entry, other} {
			e.post(e.Member, "/hours/day", url.Values{"day": {today}, "remove": {key}}, "error")
		}
		e.post(e.Member, "/hours", entryForm(id, today, "1", "late"), "error")
		if got := e.str(`SELECT group_concat(minutes || note) FROM all_time`) + e.str(`SELECT blockers FROM diary_days`); got != before {
			t.Fatalf("%s: the day changed from %q to %q", when, before, got)
		}
		body := e.page(e.Member, "/hours")
		if strings.Contains(body, `action="/hours/day`) || strings.Contains(body, "Submit and lock day") || !strings.Contains(body, "locked") {
			t.Errorf("%s: the day is not shown as locked", when)
		}
	}

	open("draft")
	e.submit(e.Member, today)
	locked("submitted")
	if body := e.page(e.Member, "/hours"); !strings.Contains(body, `action="/hours/reopen"`) {
		t.Error("no way to reopen a submitted day")
	}
	// Other days are untouched by the lock.
	e.log(e.Member, id, yesterday, "1", "the day before")
	// From the task page, the message goes back to the task.
	form := entryForm(id, today, "1", "late")
	form.Set("next", "/tasks/1#hours")
	res := e.Post(e.Member, "/hours", form)
	if kind, msg := flash(t, res); res.Header().Get("Location") != "/tasks/1#hours" || kind != "error" || !strings.Contains(msg, "Reopen it") {
		t.Errorf("from the task page: %q %q %q", res.Header().Get("Location"), kind, msg)
	}

	// Only your own day reopens.
	e.post(e.Admin, "/hours/reopen", url.Values{"day": {today}}, "ok")
	if e.dayStatus(e.Member, today) != store.DaySubmitted {
		t.Fatal("someone else reopened the day")
	}
	e.post(e.Member, "/hours/reopen", url.Values{"day": {today}}, "ok")
	e.post(e.Member, "/hours/reopen", url.Values{"day": {today}}, "ok") // already open
	open("reopened")

	e.submit(e.Member, today)
	e.post(e.Admin, review(e.Member)+"/reject", url.Values{"note": {"Add the receipts"}, "submitted_at": {e.token(e.Member)}}, "ok")
	if body := e.page(e.Member, "/hours"); !strings.Contains(body, "Add the receipts") {
		t.Error("the member does not see why it came back")
	}
	for _, path := range []string{"/hours?day=" + yesterday, "/hours?week=2026-01-05"} {
		if body := e.page(e.Member, path); !strings.Contains(body, "was sent back") {
			t.Errorf("%s does not point at the day sent back", path)
		}
	}
	open("sent back")
	if e.dayStatus(e.Member, today) != store.DaySentBack {
		t.Fatal("saving took the day out of sent back")
	}

	e.submit(e.Member, today)
	e.post(e.Admin, review(e.Member)+"/approve", url.Values{"submitted_at": {e.token(e.Member)}}, "ok")
	locked("approved")
	e.post(e.Member, "/hours/reopen", url.Values{"day": {today}}, "error")
	if e.dayStatus(e.Member, today) != store.DayApproved {
		t.Fatal("an approved day was reopened")
	}
	if body := e.page(e.Member, "/hours"); strings.Contains(body, `action="/hours/reopen"`) {
		t.Error("an approved day offers to reopen")
	}
}

func TestWeekDecision(t *testing.T) {
	e := setup(t)
	id := e.task("Fees", 0, e.Member)
	path := review(e.Member)
	at := func(token string) url.Values { return url.Values{"submitted_at": {token}} }

	// A week with nothing in it opens, with nothing to decide.
	if body := e.page(e.Admin, path); strings.Contains(body, "Send back") || strings.Contains(body, "Approve submitted") {
		t.Error("an empty week offers a decision")
	}
	if res := e.Post(e.Admin, path+"/approve", nil); res.Code != http.StatusNotFound {
		t.Errorf("approving a week with no days: %d", res.Code)
	}
	e.log(e.Member, id, week, "2", "monday")
	e.log(e.Member, id, yesterday, "3", "tuesday")
	e.submit(e.Member, week)
	old := e.token(e.Member)
	e.submit(e.Member, yesterday) // the clock has not moved: still newer
	if e.token(e.Member) == old {
		t.Fatal("a second submission looks as old as the first")
	}
	queue := e.page(e.Admin, "/hours/approvals")
	if strings.Count(queue, `href="`+path+`"`) != 1 || !strings.Contains(queue, `<td class="num">5h</td>`) {
		t.Error("the queue does not hold one row for the week")
	}
	// A day submitted after the lead looked is not decided by the old page.
	e.post(e.Admin, path+"/approve", at(old), "error")
	e.post(e.Admin, path+"/approve", nil, "error")
	shows(t, e.Post(e.Admin, path+"/reject", url.Values{"note": {"Tuesday?"}, "submitted_at": {old}}),
		"submitted again", `value="Tuesday?"`, `value="`+e.token(e.Member)+`"`)
	shows(t, e.Post(e.Admin, path+"/reject", url.Values{"note": {" "}, "submitted_at": {e.token(e.Member)}}), "Say why")
	if e.dayStatus(e.Member, week) != store.DaySubmitted {
		t.Fatal("a refused decision changed a day")
	}
	form := at(e.token(e.Member))
	form.Set("next", "/?view=team")
	res := e.Post(e.Admin, path+"/approve", form)
	if res.Header().Get("Location") != "/?view=team" || e.dayStatus(e.Member, week) != "approved" || e.dayStatus(e.Member, yesterday) != "approved" {
		t.Fatalf("approve: %q", res.Header().Get("Location"))
	}
	if body := e.page(e.Admin, "/hours/approvals"); strings.Contains(body, path) {
		t.Error("the approved week still waits")
	}
	e.post(e.Admin, path+"/approve", at(""), "error")

	// A day submitted afterwards shows up as that week again, and approving it
	// leaves the others as they are.
	e.log(e.Member, id, today, "1", "wednesday")
	e.submit(e.Member, today)
	queue = e.page(e.Admin, "/hours/approvals")
	if !strings.Contains(queue, path) || !strings.Contains(queue, `<td class="num">1h</td>`) {
		t.Error("the new day does not wait")
	}
	body := e.page(e.Admin, path)
	for _, want := range []string{"Fees", "monday", "wednesday", "Approve submitted days", "Send back"} {
		if !strings.Contains(body, want) {
			t.Errorf("review lacks %q", want)
		}
	}
	// Sending back returns the submitted and the approved days.
	e.post(e.Admin, path+"/reject", url.Values{"note": {"Again"}, "submitted_at": {e.token(e.Member)}}, "ok")
	for _, day := range []string{week, yesterday, today} {
		if got := e.dayStatus(e.Member, day); got != store.DaySentBack {
			t.Errorf("%s is %s", day, got)
		}
	}
	// Nothing is left to send back.
	shows(t, e.Post(e.Admin, path+"/reject", url.Values{"note": {"Twice"}, "submitted_at": {""}}), "nothing waiting")
}

func TestExport(t *testing.T) {
	e := setup(t)
	id := e.task("=HYPERLINK(1)", 0, e.Member)
	e.log(e.Member, id, "2026-01-11", "1:30", "+cmd") // a Sunday
	e.log(e.Member, id, week, "0.25", "@sum")
	e.submit(e.Member, "2026-01-11")
	e.exec(`INSERT INTO other_time (user_id, day, kind, minutes, note, created_at) VALUES (?,?,'meeting',30,'=plan',?)`,
		e.Member.ID, week, "2026-01-14T06:00:01Z")

	res := e.Get(e.Admin, "/hours/export?from=2026-01-11&to=2026-01-12")
	if res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %d %v", res.Code, res.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(res.Body.String(), "\ufeff"))).ReadAll()
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows %d, %v", len(rows), err)
	}
	for i, want := range []string{
		"Date|Person|Email|Kind|Project|Task|Title|Hours|Minutes|Note|Day status",
		"2026-01-11|Mira Member|mira@example.com|task||" + core.Key(id) + "|'=HYPERLINK(1)|1.50|90|'+cmd|submitted",
		"2026-01-12|Mira Member|mira@example.com|task||" + core.Key(id) + "|'=HYPERLINK(1)|0.25|15|'@sum|draft",
		"2026-01-12|Mira Member|mira@example.com|meeting||||0.50|30|'=plan|draft",
	} {
		if got := strings.Join(rows[i], "|"); got != want {
			t.Errorf("row %d = %q, want %q", i, got, want)
		}
	}
	for _, q := range []string{"", "?from=2026-01-12&to=2026-01-11", "?from=2024-01-01&to=2026-01-01", "?from=x&to=2026-01-01"} {
		res := e.Get(e.Admin, "/hours/export"+q)
		if kind, _ := flash(t, res); res.Code != http.StatusSeeOther || kind != "error" {
			t.Errorf("export%s: status %d", q, res.Code)
		}
	}
}

func TestWeekIsAReadOnlySummary(t *testing.T) {
	e := setup(t)
	id := e.task("Many", 0, e.Member)
	for range core.PageSize + 1 {
		e.log(e.Member, id, today, "0:01", "tick")
	}
	body := e.page(e.Member, "/hours?week="+week)
	main := body[strings.Index(body, `<main id="main">`):strings.Index(body, "</main>")]
	if strings.Contains(main, "<form") || strings.Contains(main, "Submit") {
		t.Error("the week view offers to change something")
	}
	if !strings.Contains(main, "page=2") || !strings.Contains(main, "51m") {
		t.Error("no second page, or the total counts only one page")
	}
	if n := strings.Count(e.page(e.Member, "/hours?week="+week+"&page=2"), ">tick<"); n != 1 {
		t.Errorf("page 2 has %d entries", n)
	}
	if body := e.page(e.Member, "/hours?view=week"); !strings.Contains(body, "My entries") {
		t.Error("?view=week did not open the week")
	}
	if body := e.page(e.Member, "/hours?week=nonsense"); !strings.Contains(body, "12 Jan to 18 Jan") {
		t.Error("a bad week does not fall back to this one")
	}
}

func TestHoursInbox(t *testing.T) {
	e := setup(t)
	mgr := e.AddManager("Sam Manager", "sam@example.com")
	otherMgr := e.AddManager("Rita Manager", "rita@example.com")
	e.exec(`UPDATE users SET created_at = '2025-01-01T00:00:00Z'`)
	got := func(u *core.User, kind string) int {
		return e.count(`SELECT count(*) FROM inbox WHERE user_id = ? AND kind = ? AND week_start = ?`, u.ID, kind, week)
	}

	tid := e.task("Work", 0, e.Member, mgr)
	f := e.diary(e.Member, today)
	f.Set("do", "submit")
	shows(t, e.Post(e.Member, "/hours/day", f), "Log something")
	if got(e.Admin, "hours_submitted") != 0 || e.count(`SELECT count(*) FROM diary_days`) != 0 {
		t.Fatal("a refused submit left something behind")
	}

	e.log(e.Member, tid, week, "1", "x")
	e.log(e.Member, tid, yesterday, "1", "x")
	e.log(e.Member, tid, today, "1", "x")
	e.submit(e.Member, week)
	e.submit(e.Member, yesterday)
	if got(e.Admin, "hours_submitted") != 1 || got(mgr, "hours_submitted") != 1 ||
		got(otherMgr, "hours_submitted") != 1 || got(e.Member, "hours_submitted") != 0 {
		t.Fatalf("after two days: admin %d, manager %d", got(e.Admin, "hours_submitted"), got(mgr, "hours_submitted"))
	}
	// Whoever has read theirs hears of the next day; the others are not told twice.
	e.exec(`UPDATE inbox SET read_at = ? WHERE user_id = ?`, "2026-01-14T06:00:00Z", e.Admin.ID)
	e.submit(e.Member, today)
	if got(e.Admin, "hours_submitted") != 2 || got(mgr, "hours_submitted") != 1 {
		t.Fatalf("after reading: admin %d, manager %d", got(e.Admin, "hours_submitted"), got(mgr, "hours_submitted"))
	}

	e.post(mgr, review(e.Member)+"/reject", url.Values{"note": {"Add note"}, "submitted_at": {e.token(e.Member)}}, "ok")
	e.submit(e.Member, today)
	e.post(e.Admin, review(e.Member)+"/approve", url.Values{"submitted_at": {e.token(e.Member)}}, "ok")
	if got(e.Member, "hours_rejected") != 1 || got(e.Member, "hours_approved") != 1 || got(e.Admin, "hours_approved") != 0 {
		t.Fatal("the member was not told")
	}

	// A manager's day is for an admin only.
	e.exec(`DELETE FROM inbox`)
	e.log(mgr, tid, today, "2", "x")
	e.submit(mgr, today)
	if got(e.Admin, "hours_submitted") != 1 || got(otherMgr, "hours_submitted") != 0 || got(mgr, "hours_submitted") != 0 {
		t.Fatal("manager submit notified a non-decider")
	}
}

func TestTeamTab(t *testing.T) {
	e := setup(t)
	away := e.AddUser("Lee Leave", "lee@example.com", core.RoleMember)
	e.AddUser("Nina New", "nina@example.com", core.RoleMember)
	e.exec(`UPDATE users SET created_at = '2025-01-01T00:00:00Z' WHERE email <> 'nina@example.com'`)
	e.exec(`UPDATE users SET created_at = '2026-02-01T00:00:00Z' WHERE email = 'nina@example.com'`)
	e.exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, reason, created_at)
		VALUES (?,'sick',?,?,'approved','flu-reason',?)`, away.ID, today, today, "2026-01-10T00:00:00Z")

	id := e.task("Banner", 0, e.Member)
	e.exec(`UPDATE tasks SET expected_minutes = 60 WHERE id = ?`, id)
	e.log(e.Member, id, today, "1:30", "design")
	f, _ := e.press(e.Member, e.diary(e.Member, today), "add", "standup")
	f.Set("blockers", "waiting for the printer")
	f.Set("pick", num(id))
	f.Set("do", "submit")
	e.post(e.Member, "/hours/day", f, "ok")

	body := e.page(e.Admin, "/hours/team")
	body = body[strings.Index(body, `<main id="main">`):]
	row := func(name string) string {
		t.Helper()
		i := strings.Index(body, " "+name+"</span></td>")
		if i < 0 {
			t.Fatalf("no row for %s", name)
		}
		return body[i : i+strings.Index(body[i:], "</tr>")]
	}
	for name, want := range map[string][]string{
		"Mira Member": {"Submitted", `>1h 30m<`, `>15m<`, review(e.Member)},
		"Omar Other":  {"Nothing logged"},
		"Lee Leave":   {"On leave"},
	} {
		for _, w := range want {
			if !strings.Contains(row(name), w) {
				t.Errorf("%s: row lacks %q: %s", name, w, row(name))
			}
		}
	}
	for _, want := range []string{"waiting for the printer", "1h 30m of 1h", "Banner", "Picked for tomorrow"} {
		if !strings.Contains(body, want) {
			t.Errorf("team lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Nina New", "flu-reason", "sick"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("team shows %q", unwanted)
		}
	}
	if body := e.page(e.Admin, "/hours/team?day="+yesterday); strings.Contains(body, "waiting for the printer") || strings.Contains(body, "On leave") {
		t.Error("another day shows today's")
	}
	if !strings.Contains(e.page(e.Admin, "/hours"), "/hours/team") || strings.Contains(e.page(e.Member, "/hours"), "/hours/team") {
		t.Error("the Team tab is for leads")
	}
}

func TestHoursScreenWordsAndHelp(t *testing.T) {
	e := setup(t)
	page := e.page(e.Member, "/hours")
	for _, want := range []string{"My <em>hours.</em>", "Submit and lock day", "No approval needed to lock it."} {
		if !strings.Contains(page, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
	doc := func(title string, archived int) {
		e.exec(`INSERT INTO docs (title, body, archived, created_by, updated_by, created_at, updated_at)
			VALUES (?, '', ?, ?, ?, '', '')`, title, archived, e.Admin.ID, e.Admin.ID)
	}
	linked := func(want string) {
		t.Helper()
		page := e.page(e.Member, "/hours")
		if want == "" && strings.Contains(page, "How this works") {
			t.Error("a link with no page to open")
		}
		if want != "" && !strings.Contains(page, `href="`+want+`">How this works</a>`) {
			t.Errorf("no link to %s", want)
		}
	}
	doc("Another page", 0)
	doc(store.HoursFAQ, 1) // archived
	linked("")
	doc(store.HoursFAQ, 0)
	linked("/docs/3")
	doc(store.HoursFAQ, 0) // a later one does not take over
	linked("/docs/3")
}
