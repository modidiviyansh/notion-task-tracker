package home

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

var ctx = context.Background()

// Tuesday 22 December 2026, 10:00 in India.
var now = time.Date(2026, 12, 22, 4, 30, 0, 0, time.UTC)

func setup(t testing.TB) *coretest.Env {
	env := coretest.New(t)
	env.SetNow(now)
	Register(env.App)
	return env
}

func body(t testing.TB, res *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if res.Code != status {
		t.Fatalf("status %d, want %d: %s", res.Code, status, res.Body.String())
	}
	return res.Body.String()
}

func exec(t testing.TB, env *coretest.Env, query string, args ...any) int64 {
	t.Helper()
	res, err := env.DB.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func task(t testing.TB, env *coretest.Env, u *core.User, n store.NewTask) int64 {
	t.Helper()
	id, err := store.New(env.App).Create(ctx, u, n)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func count(t testing.TB, env *coretest.Env, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func has(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(page, s) {
			t.Errorf("page does not contain %q", s)
		}
	}
}

func hasNot(t *testing.T, page string, unwanted ...string) {
	t.Helper()
	for _, s := range unwanted {
		if strings.Contains(page, s) {
			t.Errorf("page must not contain %q", s)
		}
	}
}

func TestGreeting(t *testing.T) {
	for hour, want := range map[int]string{0: "Up late", 4: "Up late", 5: "Good morning", 11: "Good morning",
		12: "Good afternoon", 16: "Good afternoon", 17: "Good evening", 23: "Good evening"} {
		if got := greeting(hour); got != want {
			t.Errorf("greeting(%d) = %q, want %q", hour, got, want)
		}
	}
}

func TestUpNextShowsOnlyMyUrgentAndDueWork(t *testing.T) {
	env := setup(t)
	mira := env.Member
	task(t, env, mira, store.NewTask{Title: "overdue-mine", DueDate: "2026-12-19"})
	task(t, env, mira, store.NewTask{Title: "today-mine", DueDate: "2026-12-22"})
	task(t, env, mira, store.NewTask{Title: "urgent-mine", Priority: 1})
	task(t, env, mira, store.NewTask{Title: "later-mine", DueDate: "2026-12-23", Priority: 2})
	task(t, env, mira, store.NewTask{Title: "undated-mine"})
	task(t, env, mira, store.NewTask{Title: "finished-mine", Priority: 1, Status: "done"})
	task(t, env, mira, store.NewTask{Title: "given-away", Priority: 1, Assignees: []int64{env.Other.ID}})
	task(t, env, env.Other, store.NewTask{Title: "omar-private", Priority: 1, DueDate: "2026-12-01"})

	page := body(t, env.Get(mira, "/"), http.StatusOK)
	has(t, page, "Good morning, <em>Mira.</em>", "Tuesday, 22 December", "3 things are up next.",
		"overdue-mine", "3 days overdue", "today-mine", "Due today", "urgent-mine", "P1 Urgent", "/static/home/home.css?v=")
	hasNot(t, page, "later-mine", "undated-mine", "finished-mine", "given-away", "omar-private", "Manage links")

	// An admin sees every task elsewhere, but "mine" still means assigned.
	page = body(t, env.Get(env.Admin, "/"), http.StatusOK)
	has(t, page, "All caught", "Manage links")
	hasNot(t, page, "overdue-mine", "omar-private")

	if res := env.Get(nil, "/"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out got %d", res.Code)
	}
	if res := env.Get(mira, "/static/home/home.css"); res.Code != http.StatusOK {
		t.Errorf("stylesheet: %d", res.Code)
	}
}

func TestUpNextCountsMoreThanItShows(t *testing.T) {
	env := setup(t)
	for i := range nextTasks + 3 {
		task(t, env, env.Member, store.NewTask{Title: "urgent " + strconv.Itoa(i), Priority: 1})
	}
	page := body(t, env.Get(env.Member, "/"), http.StatusOK)
	has(t, page, "11 things are up next.", "3 more in My work")
	if got := strings.Count(page, `/done">`); got != nextTasks {
		t.Errorf("%d Done buttons, want %d", got, nextTasks)
	}
}

func TestOneClickDone(t *testing.T) {
	env := setup(t)
	mine := task(t, env, env.Member, store.NewTask{Title: "ship me", Priority: 1})
	theirs := task(t, env, env.Other, store.NewTask{Title: "not yours", Priority: 1})
	path := func(id int64) string { return "/next/tasks/" + strconv.FormatInt(id, 10) + "/done" }
	done := func(id int64) bool {
		return count(t, env, `SELECT count(*) FROM tasks WHERE id = ? AND status = 'done' AND completed_at IS NOT NULL`, id) == 1
	}

	body(t, env.Post(env.Member, path(theirs), nil), http.StatusNotFound)
	body(t, env.Post(env.Member, path(99999), nil), http.StatusNotFound)
	body(t, env.Post(env.Member, "/next/tasks/x/done", nil), http.StatusNotFound)
	if res := env.Post(nil, path(mine), nil); res.Header().Get("Location") == "/" {
		t.Error("signed out was accepted")
	}
	cross := env.Request(env.Member, http.MethodPost, path(mine), nil)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Origin", "https://evil.example")
	body(t, env.Serve(cross), http.StatusForbidden)
	if res := env.Get(env.Member, path(mine)); res.Code == http.StatusSeeOther {
		t.Error("GET marked a task done")
	}
	if done(mine) || done(theirs) {
		t.Fatal("a refused request changed a task")
	}

	res := env.Post(env.Member, path(mine), nil)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/" || !done(mine) {
		t.Fatalf("done: %d %q done=%v", res.Code, res.Header().Get("Location"), done(mine))
	}
}

func TestNoticesAreAdminOnlyToChange(t *testing.T) {
	env := setup(t)
	id := exec(t, env, `INSERT INTO notices (title, created_by, created_at, updated_at) VALUES ('keep me',?,?,?)`,
		env.Admin.ID, core.Stamp(now), core.Stamp(now))
	base := "/notices/" + strconv.FormatInt(id, 10)
	form := url.Values{"title": {"hijacked"}, "pinned": {"1"}}
	for _, path := range []string{"/notices", base, base + "/pin", base + "/expire", base + "/delete"} {
		body(t, env.Post(env.Member, path, form), http.StatusForbidden)
	}
	body(t, env.Get(env.Member, base), http.StatusForbidden)
	if count(t, env, `SELECT count(*) FROM notices WHERE title = 'keep me' AND pinned = 0 AND expires_on IS NULL`) != 1 ||
		count(t, env, `SELECT count(*) FROM notices`) != 1 {
		t.Fatal("a member changed a notice")
	}
	page := body(t, env.Get(env.Member, "/notices"), http.StatusOK)
	has(t, page, "keep me")
	hasNot(t, page, "Post a notice", base+"/delete")
	has(t, body(t, env.Get(env.Admin, "/notices"), http.StatusOK), "Post a notice", base+"/delete")
}

func TestPostNoticeAndChat(t *testing.T) {
	env := setup(t)
	res := env.Post(env.Admin, "/notices", url.Values{"title": {"  Office\r\nclosed <users/all> "},
		"body": {"Back **Monday**.\r\n<script>alert(1)</script>"}, "chat": {"1"}})
	if res.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", res.Code)
	}
	chats := env.Chats()
	if len(chats) != 1 {
		t.Fatalf("chats: %q", chats)
	}
	has(t, chats[0], "Office closed ‹users/all›", "Back **Monday**.", coretest.BaseURL+"/notices")
	hasNot(t, chats[0], "<", ">")

	body(t, env.Post(env.Admin, "/notices", url.Values{"title": {"Quiet one"}}), http.StatusSeeOther)
	if len(env.Chats()) != 1 {
		t.Error("posted to Chat without being asked")
	}

	for _, path := range []string{"/", "/notices"} {
		page := body(t, env.Get(env.Member, path), http.StatusOK)
		has(t, page, "<strong>Monday</strong>", "Quiet one")
		hasNot(t, page, "<script>alert", "<users/all>")
	}
	// The form offers Chat ticked.
	has(t, body(t, env.Get(env.Admin, "/notices"), http.StatusOK), `name="chat" value="1" checked`)
}

func TestNoticeValidation(t *testing.T) {
	env := setup(t)
	for name, form := range map[string]url.Values{
		"no title":   {"title": {"   "}, "body": {"typed text"}},
		"long title": {"title": {strings.Repeat("x", 201)}, "body": {"typed text"}},
		"long body":  {"title": {"t"}, "body": {strings.Repeat("x", 10_001)}},
		"bad date":   {"title": {"t"}, "body": {"typed text"}, "expires_on": {"31/12/2026"}},
		"past date":  {"title": {"t"}, "body": {"typed text"}, "expires_on": {"2026-12-21"}},
	} {
		form.Set("chat", "1")
		page := body(t, env.Post(env.Admin, "/notices", form), http.StatusBadRequest)
		has(t, page, "flash-error")
		if name != "long body" && !strings.Contains(page, "typed text") {
			t.Errorf("%s: the typed message was lost", name)
		}
	}
	if count(t, env, `SELECT count(*) FROM notices`) != 0 || len(env.Chats()) != 0 {
		t.Error("a refused notice was saved or sent")
	}
}

func TestNoticeExpiryPinEditDelete(t *testing.T) {
	env := setup(t)
	post := func(title, expires string) string {
		body(t, env.Post(env.Admin, "/notices", url.Values{"title": {title}, "expires_on": {expires}}), http.StatusSeeOther)
		var id int64
		if err := env.RDB.QueryRow(`SELECT id FROM notices WHERE title = ?`, title).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return "/notices/" + strconv.FormatInt(id, 10)
	}
	first := post("alpha-notice", "2026-12-22") // shown on its last day
	second := post("bravo-notice", "")
	order := func() []string {
		list, err := (&handler{app: env.App}).noticeList(ctx, false, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range list {
			out = append(out, n.Title)
		}
		return out
	}
	if got := strings.Join(order(), ","); got != "bravo-notice,alpha-notice" {
		t.Errorf("newest first: %s", got)
	}
	body(t, env.Post(env.Admin, first+"/pin", url.Values{"pinned": {"1"}}), http.StatusSeeOther)
	if got := strings.Join(order(), ","); got != "alpha-notice,bravo-notice" {
		t.Errorf("pinned first: %s", got)
	}

	// The next day the first one has gone, pinned or not, except for admins.
	env.SetNow(now.AddDate(0, 0, 1))
	for _, path := range []string{"/", "/notices"} {
		hasNot(t, body(t, env.Get(env.Member, path), http.StatusOK), "alpha-notice")
	}
	hasNot(t, body(t, env.Get(env.Admin, "/"), http.StatusOK), "alpha-notice")
	has(t, body(t, env.Get(env.Admin, "/notices"), http.StatusOK), "alpha-notice", "Expired 22 Dec")

	body(t, env.Post(env.Admin, second+"/expire", nil), http.StatusSeeOther)
	hasNot(t, body(t, env.Get(env.Member, "/notices"), http.StatusOK), "bravo-notice")

	has(t, body(t, env.Get(env.Admin, second), http.StatusOK), "bravo-notice")
	body(t, env.Post(env.Admin, second, url.Values{"title": {""}}), http.StatusBadRequest)
	body(t, env.Post(env.Admin, second, url.Values{"title": {"charlie-notice"}}), http.StatusSeeOther)
	has(t, body(t, env.Get(env.Member, "/notices"), http.StatusOK), "charlie-notice")
	if len(env.Chats()) != 0 {
		t.Error("editing sent a Chat message")
	}

	body(t, env.Post(env.Admin, second+"/delete", nil), http.StatusSeeOther)
	body(t, env.Post(env.Admin, second+"/delete", nil), http.StatusNotFound)
	body(t, env.Get(env.Admin, second), http.StatusNotFound)
	body(t, env.Post(env.Admin, second, url.Values{"title": {"ghost"}}), http.StatusNotFound)
	if count(t, env, `SELECT count(*) FROM notices`) != 1 {
		t.Error("delete removed the wrong number of notices")
	}
}

func TestNoticePages(t *testing.T) {
	env := setup(t)
	for i := range core.PageSize + 1 {
		exec(t, env, `INSERT INTO notices (title, created_by, created_at, updated_at) VALUES (?,?,?,?)`,
			"note-"+strconv.Itoa(i)+".", env.Admin.ID, core.Stamp(now.Add(time.Duration(i)*time.Minute)), core.Stamp(now))
	}
	page := body(t, env.Get(env.Member, "/notices"), http.StatusOK)
	has(t, page, "/notices?page=2", "note-50.")
	hasNot(t, page, "note-0.<")
	has(t, body(t, env.Get(env.Member, "/notices?page=2"), http.StatusOK), "note-0.")
	has(t, body(t, env.Get(env.Member, "/"), http.StatusOK), "All notices")
}

func TestWhoIsAwayNeverSaysWhy(t *testing.T) {
	env := setup(t)
	leave := func(u *core.User, from, to, status, reason string, half int) {
		exec(t, env, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, half_day, reason, status, decided_note, created_at)
			VALUES (?,'sick',?,?,?,?,?,'secret-note',?)`, u.ID, from, to, half, reason, status, core.Stamp(now))
	}
	leave(env.Other, "2026-12-21", "2026-12-24", "approved", "secret-reason", 0)
	leave(env.Admin, "2026-12-28", "2026-12-28", "approved", "secret-reason", 1)
	pending := env.AddUser("Pia Pending", "pia@example.com", core.RoleMember)
	leave(pending, "2026-12-22", "2026-12-23", "pending", "secret-reason", 0)
	leave(pending, "2026-12-22", "2026-12-23", "rejected", "secret-reason", 0)
	leave(pending, "2026-12-22", "2026-12-23", "cancelled", "secret-reason", 0)
	leave(pending, "2026-12-10", "2026-12-21", "approved", "secret-reason", 0) // over
	leave(pending, "2026-12-30", "2026-12-31", "approved", "secret-reason", 0) // too far ahead

	page := body(t, env.Get(env.Member, "/"), http.StatusOK)
	has(t, page, "Omar Other", "Away today", "21 Dec to 24 Dec", "Asha Admin", "28 Dec, half day")
	hasNot(t, page, "Pia Pending", "secret-reason", "secret-note", "sick", "Sick")
}

func TestWeekHoursAreMineAndThisWeek(t *testing.T) {
	env := setup(t)
	mine := task(t, env, env.Member, store.NewTask{Title: "work"})
	theirs := task(t, env, env.Other, store.NewTask{Title: "other work"})
	log := func(u *core.User, id int64, day string, minutes int) {
		exec(t, env, `INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,?,?,?)`,
			u.ID, id, day, minutes, core.Stamp(now))
	}
	log(env.Member, mine, "2026-12-21", 90)  // Monday
	log(env.Member, mine, "2026-12-27", 30)  // Sunday
	log(env.Member, mine, "2026-12-20", 600) // last week
	log(env.Member, mine, "2026-12-28", 600) // next week
	log(env.Other, theirs, "2026-12-22", 600)
	exec(t, env, `INSERT INTO timesheets (user_id, week_start, status, submitted_at) VALUES (?,'2026-12-21','submitted',?)`,
		env.Member.ID, core.Stamp(now))

	d, err := (&handler{app: env.App, store: store.New(env.App)}).nextData(ctx, env.Member)
	if err != nil {
		t.Fatal(err)
	}
	if d.Minutes != 120 || len(d.Week) != 7 || d.Week[0].Minutes != 90 || d.Week[6].Minutes != 30 ||
		!d.Week[1].Today || d.Submission != "submitted" {
		t.Errorf("week: %d %+v %q", d.Minutes, d.Week, d.Submission)
	}
	has(t, body(t, env.Get(env.Member, "/"), http.StatusOK), "2h", "Submitted")
}

func TestLinksAreSeededOnce(t *testing.T) {
	env := setup(t)
	page := body(t, env.Get(env.Member, "/links"), http.StatusOK)
	has(t, page, "https://theupliftco.com", "https://www.gcmconventschool.in", "https://pay.gcmconventschool.in",
		"https://ulib.gcmconventschool.in", "https://notify.gcmconventschool.in", `rel="noopener noreferrer"`)
	if n := count(t, env, `SELECT count(*) FROM app_links`); n != 5 {
		t.Errorf("%d links, want 5", n)
	}
	has(t, body(t, env.Get(env.Member, "/"), http.StatusOK), "Smart Pay", "GCM Notified")
}

func TestWebURL(t *testing.T) {
	for _, ok := range []string{"https://example.com", "http://example.com/a?b=c#d", "HTTPS://Example.com/x",
		" https://sub.example.com:8443/ ", "https://example.com/\n"} {
		if _, fine := webURL(ok); !fine {
			t.Errorf("%q was refused", ok)
		}
	}
	for _, bad := range []string{"", "example.com", "/tasks", "//example.com", "javascript:alert(1)",
		"JavaScript:alert(1)", "data:text/html,x", "ftp://example.com", "mailto:a@example.com", "https://", "https:example.com",
		"https://:443", "https://user:pass@example.com", "https://exa mple.com", "https://example.com\\@evil.example",
		"https://example.com/a\nb", "https://example.com/" + strings.Repeat("a", 500)} {
		if got, fine := webURL(bad); fine {
			t.Errorf("%q was accepted as %q", bad, got)
		}
	}
}

func TestManageLinks(t *testing.T) {
	env := setup(t)
	names := func() string {
		list, err := (&handler{app: env.App}).linkList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range list {
			out = append(out, l.Name)
		}
		return strings.Join(out, ",")
	}
	seeded := names()
	path := func(name, suffix string) string {
		var id int64
		if err := env.RDB.QueryRow(`SELECT id FROM app_links WHERE name = ?`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return "/links/" + strconv.FormatInt(id, 10) + suffix
	}

	good := url.Values{"name": {"Wiki"}, "url": {"https://wiki.example.com"}, "description": {"Notes"}}
	for _, p := range []string{"/links", path("uLib", ""), path("uLib", "/move"), path("uLib", "/delete")} {
		body(t, env.Post(env.Member, p, good), http.StatusForbidden)
	}
	hasNot(t, body(t, env.Get(env.Member, "/links"), http.StatusOK), "Add a link", "/delete")
	has(t, body(t, env.Get(env.Admin, "/links"), http.StatusOK), "Add a link", "/delete")
	if names() != seeded {
		t.Fatalf("a member changed the links: %s", names())
	}

	for _, bad := range []url.Values{
		{"name": {"x"}, "url": {"javascript:alert(1)"}},
		{"name": {""}, "url": {"https://example.com"}},
		{"name": {"x"}, "url": {"https://example.com"}, "description": {strings.Repeat("d", 121)}},
	} {
		body(t, env.Post(env.Admin, "/links", bad), http.StatusBadRequest)
		body(t, env.Post(env.Admin, path("uLib", ""), bad), http.StatusBadRequest)
	}
	if names() != seeded || count(t, env, `SELECT count(*) FROM app_links WHERE url LIKE 'javascript%'`) != 0 {
		t.Fatalf("bad input was saved: %s", names())
	}

	body(t, env.Post(env.Admin, "/links", good), http.StatusSeeOther)
	body(t, env.Post(env.Admin, path("Wiki", "/move"), url.Values{"dir": {"up"}}), http.StatusSeeOther)
	body(t, env.Post(env.Admin, path("The Uplift Co", "/move"), url.Values{"dir": {"up"}}), http.StatusSeeOther) // already first
	body(t, env.Post(env.Admin, path("The Uplift Co", "/move"), url.Values{"dir": {"down"}}), http.StatusSeeOther)
	want := "GCM Convent School,The Uplift Co,Smart Pay,uLib,Wiki,GCM Notified"
	if names() != want {
		t.Errorf("order: %s, want %s", names(), want)
	}
	body(t, env.Post(env.Admin, path("uLib", "/move"), url.Values{"dir": {"sideways"}}), http.StatusBadRequest)
	body(t, env.Post(env.Admin, "/links/99999/move", url.Values{"dir": {"up"}}), http.StatusNotFound)
	body(t, env.Post(env.Admin, "/links/99999", good), http.StatusNotFound)
	body(t, env.Post(env.Admin, "/links/99999/delete", nil), http.StatusNotFound)

	body(t, env.Post(env.Admin, path("Wiki", ""), url.Values{"name": {"Handbook"}, "url": {"http://handbook.example.com"}}), http.StatusSeeOther)
	body(t, env.Post(env.Admin, path("Handbook", "/delete"), nil), http.StatusSeeOther)
	if strings.Contains(names(), "Handbook") || strings.Count(names(), ",") != 4 {
		t.Errorf("after delete: %s", names())
	}

	for i := 5; i < maxLinks; i++ {
		body(t, env.Post(env.Admin, "/links", good), http.StatusSeeOther)
	}
	has(t, body(t, env.Post(env.Admin, "/links", good), http.StatusBadRequest), "UpLinks is full")
	if n := count(t, env, `SELECT count(*) FROM app_links`); n != maxLinks {
		t.Errorf("%d links", n)
	}
}
