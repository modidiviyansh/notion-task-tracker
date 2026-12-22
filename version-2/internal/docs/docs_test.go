package docs

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

func setup(t *testing.T) *coretest.Env {
	t.Helper()
	env := coretest.New(t)
	Register(env.App)
	return env
}

func form(title, body string, extra ...string) url.Values {
	v := url.Values{"title": {title}, "body": {body}}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return v
}

func want(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d\n%s", w.Code, status, w.Body.String())
	}
	return w.Body.String()
}

// create posts a new page and returns its id.
func create(t *testing.T, env *coretest.Env, u *core.User, title, body string, parent int64) int64 {
	t.Helper()
	w := env.Post(u, "/docs", form(title, body, "parent", strconv.FormatInt(parent, 10)))
	want(t, w, http.StatusSeeOther)
	id := number(strings.TrimPrefix(w.Header().Get("Location"), "/docs/"))
	if id == 0 {
		t.Fatalf("no id in %q", w.Header().Get("Location"))
	}
	return id
}

func load(t *testing.T, env *coretest.Env, id int64) doc {
	t.Helper()
	d, err := get(context.Background(), env.RDB, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func scalar(t *testing.T, env *coretest.Env, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// save is an edit by someone who started from the given version.
func save(env *coretest.Env, u *core.User, id, version int64, title, body string, extra ...string) *httptest.ResponseRecorder {
	v := form(title, body, "version", strconv.FormatInt(version, 10))
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return env.Post(u, path(id), v)
}

func checkIndex(t *testing.T, env *coretest.Env) {
	t.Helper()
	if _, err := env.DB.Exec(`INSERT INTO docs_fts(docs_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
		t.Fatalf("search index does not match the pages: %v", err)
	}
}

func TestPagesAreSharedAndNeedSignIn(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, "  Office   keys ", "Ask at the **desk**.\r\nSecond line", 0)
	if d := load(t, env, id); d.Title != "Office keys" || d.Body != "Ask at the **desk**.\nSecond line" || d.Version != 1 {
		t.Fatalf("stored %+v", d)
	}
	body := want(t, env.Get(env.Other, path(id)), 200)
	if !strings.Contains(body, "<strong>desk</strong>") || strings.Contains(body, "Delete for good") {
		t.Fatalf("another member should read it and see no delete:\n%s", body)
	}
	want(t, save(env, env.Other, id, 1, "Office keys", "Moved to reception."), http.StatusSeeOther)
	for _, p := range []string{"/docs", "/docs/new", path(id), path(id) + "/edit", path(id) + "/history"} {
		want(t, env.Get(env.Member, p), 200)
		want(t, env.Get(nil, p), http.StatusSeeOther)
	}
	want(t, env.Post(nil, "/docs", form("x", "y")), http.StatusSeeOther)
	if scalar(t, env, `SELECT count(*) FROM docs`) != 1 {
		t.Fatal("a signed-out post created a page")
	}
	for _, p := range []string{"/docs/999", "/docs/abc", "/docs/-1", "/docs/999/edit", "/docs/999/history"} {
		want(t, env.Get(env.Member, p), 404)
	}
}

func TestBadInputKeepsTheText(t *testing.T) {
	env := setup(t)
	body := want(t, env.Post(env.Member, "/docs", form("   ", "precious words")), 400)
	if !strings.Contains(body, "precious words") || !strings.Contains(body, "Give the page a title") {
		t.Fatal(body)
	}
	long := strings.Repeat("é", maxText+1)
	want(t, env.Post(env.Member, "/docs", form("Long", long)), 400)
	body = want(t, env.Post(env.Member, "/docs", form("Orphan", "precious words", "parent", "77")), 400)
	if !strings.Contains(body, "precious words") || scalar(t, env, `SELECT count(*) FROM docs`) != 0 {
		t.Fatal("a missing parent must refuse and keep the text")
	}
}

func TestMarkdownCannotInjectScript(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, `<script>alert(1)</script>`,
		"<script>alert(2)</script>\n\n[x](javascript:alert(3))\n\n</textarea><script>alert(4)</script>", 0)
	for _, p := range []string{"/docs", path(id), path(id) + "/edit", path(id) + "/history"} {
		out := want(t, env.Get(env.Other, p), 200)
		for _, bad := range []string{"<script>alert", "href=\"javascript:", "</textarea><script"} {
			if strings.Contains(out, bad) {
				t.Errorf("%s contains %q", p, bad)
			}
		}
	}
}

func TestNestingRefusesCycles(t *testing.T) {
	env := setup(t)
	a := create(t, env, env.Member, "Alpha", "", 0)
	b := create(t, env, env.Member, "Bravo", "", a)
	c := create(t, env, env.Member, "Charlie", "", b)

	move := func(id, parent int64) *httptest.ResponseRecorder {
		d := load(t, env, id)
		return save(env, env.Member, id, d.Version, d.Title, d.Body,
			"parent", strconv.FormatInt(parent, 10), "parent_was", strconv.FormatInt(d.Parent, 10))
	}
	for _, parent := range []int64{a, b, c} {
		want(t, move(a, parent), 400)
	}
	if load(t, env, a).Parent != 0 {
		t.Fatal("a cycle was stored")
	}
	want(t, move(c, a), http.StatusSeeOther)
	if d := load(t, env, c); d.Parent != a || d.Version != 1 {
		t.Fatalf("move: %+v", d)
	}
	// The picker never offers the page or its sub-pages.
	edit := want(t, env.Get(env.Member, path(a)+"/edit"), 200)
	for _, id := range []int64{a, b, c} {
		if strings.Contains(edit, fmt.Sprintf(`<option value="%d"`, id)) {
			t.Errorf("page %d offered as parent of %d", id, a)
		}
	}
	view := want(t, env.Get(env.Member, path(b)), 200)
	if !strings.Contains(view, fmt.Sprintf(`<a href="/docs/%d">Alpha</a>`, a)) {
		t.Error("no breadcrumb")
	}
}

func TestSaveOfAnOlderVersionWarnsAndKeepsText(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, "Plan", "first", 0)
	want(t, save(env, env.Other, id, 1, "Plan", "theirs"), http.StatusSeeOther)

	out := want(t, save(env, env.Member, id, 1, "Plan", "mine, typed with care"), http.StatusConflict)
	for _, part := range []string{"mine, typed with care", "theirs", "Omar Other saved this page first", `name="over" value="2"`, `name="version" value="1"`} {
		if !strings.Contains(out, part) {
			t.Errorf("warning page lacks %q", part)
		}
	}
	if d := load(t, env, id); d.Body != "theirs" || d.Version != 2 {
		t.Fatalf("a stale save changed the page: %+v", d)
	}
	// Pressing Save again without agreeing still warns, and preview keeps the warning.
	want(t, save(env, env.Member, id, 1, "Plan", "mine, typed with care"), http.StatusConflict)
	out = want(t, save(env, env.Member, id, 1, "Plan", "mine", "preview", "1"), 200)
	if !strings.Contains(out, "saved this page first") || load(t, env, id).Body != "theirs" {
		t.Fatal("preview lost the warning or saved")
	}
	// Agreement to replace version 2 does not cover a version 3.
	want(t, save(env, env.Admin, id, 2, "Plan", "third"), http.StatusSeeOther)
	want(t, save(env, env.Member, id, 1, "Plan", "mine", "over", "2"), http.StatusConflict)
	want(t, save(env, env.Member, id, 1, "Plan", "mine", "over", "3"), http.StatusSeeOther)
	if d := load(t, env, id); d.Body != "mine" || d.Version != 4 {
		t.Fatalf("overwrite: %+v", d)
	}
	if scalar(t, env, `SELECT count(*) FROM doc_revisions WHERE doc_id = ? AND body = 'third' AND user_id = ?`, id, env.Admin.ID) != 1 {
		t.Fatal("the replaced text is not in history under its author")
	}
	// A double submit of the same text is not a conflict.
	want(t, save(env, env.Member, id, 3, "Plan", "mine"), http.StatusSeeOther)
	if load(t, env, id).Version != 4 {
		t.Fatal("an unchanged save made a version")
	}
	// A missing version number counts as stale.
	want(t, env.Post(env.Member, path(id), form("Plan", "blind write")), http.StatusConflict)
}

func TestDeletedWhileEditing(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, "Gone", "old", 0)
	want(t, env.Post(env.Admin, path(id)+"/delete", nil), http.StatusSeeOther)
	out := want(t, save(env, env.Member, id, 1, "Gone", "an hour of work"), http.StatusConflict)
	if !strings.Contains(out, "an hour of work") || !strings.Contains(out, `action="/docs"`) {
		t.Fatal("text lost after delete:\n" + out)
	}
}

func TestPreviewStoresNothing(t *testing.T) {
	env := setup(t)
	w := env.Post(env.Member, "/docs/preview", url.Values{"body": {"# Hi <img src=x onerror=alert(1)>"}})
	out := want(t, w, 200)
	if !strings.Contains(out, `<div class="prose"><h1>Hi`) || strings.Contains(out, "onerror") || strings.Contains(out, "<html") {
		t.Fatal(out)
	}
	out = want(t, env.Post(env.Member, "/docs", form("", "**bold**", "preview", "1")), 200)
	if !strings.Contains(out, "<strong>bold</strong>") || scalar(t, env, `SELECT count(*) FROM docs`) != 0 {
		t.Fatal("preview without a script")
	}
	want(t, env.Post(nil, "/docs/preview", url.Values{"body": {"x"}}), http.StatusSeeOther)
}

func TestHistoryKeepsTwentyAndRestores(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, "Log", "v1", 0)
	other := create(t, env, env.Member, "Other", "other", 0)
	for v := 1; v <= 25; v++ {
		want(t, save(env, env.Member, id, int64(v), "Log", fmt.Sprintf("v%d", v+1)), http.StatusSeeOther)
	}
	if n := scalar(t, env, `SELECT count(*) FROM doc_revisions WHERE doc_id = ?`, id); n != keepRevisions {
		t.Fatalf("%d revisions kept", n)
	}
	rev := scalar(t, env, `SELECT id FROM doc_revisions WHERE doc_id = ? AND body = 'v6'`, id)
	at := path(id) + "/history/" + strconv.Itoa(rev)
	if out := want(t, env.Get(env.Other, at), 200); !strings.Contains(out, "v6") {
		t.Fatal(out)
	}
	// A revision belongs to its page only.
	want(t, env.Get(env.Member, path(other)+"/history/"+strconv.Itoa(rev)), 404)
	want(t, env.Post(env.Member, path(other)+"/history/"+strconv.Itoa(rev)+"/restore", url.Values{"version": {"1"}}), 404)

	// Restoring from a page that has since changed does nothing.
	w := env.Post(env.Member, at+"/restore", url.Values{"version": {"25"}})
	want(t, w, http.StatusSeeOther)
	if load(t, env, id).Body != "v26" || !strings.HasSuffix(w.Header().Get("Location"), "/history") {
		t.Fatal("stale restore")
	}
	want(t, env.Post(env.Member, at+"/restore", url.Values{"version": {"26"}}), http.StatusSeeOther)
	if d := load(t, env, id); d.Body != "v6" || d.Version != 27 {
		t.Fatalf("restore: %+v", d)
	}
	if scalar(t, env, `SELECT count(*) FROM doc_revisions WHERE doc_id = ? AND body = 'v26'`, id) != 1 {
		t.Fatal("restore lost the current text")
	}
	checkIndex(t, env)
}

func TestMentionsFollowTheTextAndTaskVisibility(t *testing.T) {
	env := setup(t)
	s := store.New(env.App)
	task := func(u *core.User, title string) int64 {
		id, err := s.Create(context.Background(), u, store.NewTask{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mine := task(env.Member, "Member visible job")
	secret := task(env.Other, "Quarterly secret job")

	id := create(t, env, env.Member, "Notes", fmt.Sprintf("See %s and %s, and UP-999.", core.Key(mine), core.Key(secret)), 0)
	linked := func() []int64 {
		rows, err := env.RDB.Query(`SELECT task_id FROM doc_tasks WHERE doc_id = ? ORDER BY task_id`, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []int64
		for rows.Next() {
			var n int64
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	if !slices.Equal(linked(), []int64{mine, secret}) {
		t.Fatal(linked())
	}
	member := want(t, env.Get(env.Member, path(id)), 200)
	if !strings.Contains(member, "Member visible job") || strings.Contains(member, "Quarterly secret job") {
		t.Fatal("task titles must follow visibility:\n" + member)
	}
	for _, p := range []string{path(id) + "/edit", path(id) + "/history", "/docs?q=Notes"} {
		if strings.Contains(want(t, env.Get(env.Member, p), 200), "Quarterly secret job") {
			t.Error(p, "leaks a title")
		}
	}
	if admin := want(t, env.Get(env.Admin, path(id)), 200); !strings.Contains(admin, "Quarterly secret job") {
		t.Fatal("admin should see both")
	}
	want(t, save(env, env.Member, id, 1, "Notes about "+core.Key(secret), "nothing else"), http.StatusSeeOther)
	if !slices.Equal(linked(), []int64{secret}) {
		t.Fatal("after edit", linked())
	}
	rev := scalar(t, env, `SELECT max(id) FROM doc_revisions WHERE doc_id = ?`, id)
	want(t, env.Post(env.Member, fmt.Sprintf("%s/history/%d/restore", path(id), rev), url.Values{"version": {"2"}}), http.StatusSeeOther)
	if !slices.Equal(linked(), []int64{mine, secret}) {
		t.Fatal("after restore", linked())
	}
}

var markRE = regexp.MustCompile(`<mark>([^<]*)</mark>`)

func TestSearch(t *testing.T) {
	env := setup(t)
	id := create(t, env, env.Member, "Printer <b>guide</b>", "Load the <img src=x> toner tray, then restart. हिन्दी पाठ", 0)
	create(t, env, env.Member, "Unrelated", "nothing here", 0)

	out := want(t, env.Get(env.Other, "/docs?q=ton"), 200)
	if m := markRE.FindStringSubmatch(out); m == nil || m[1] != "toner" {
		t.Fatal("no highlighted snippet:\n" + out)
	}
	if strings.Contains(out, "<img src=x>") || strings.Contains(out, "<b>guide") || !strings.Contains(out, "&lt;img src=x&gt;") {
		t.Fatal("snippet or title not escaped:\n" + out)
	}
	if strings.Contains(out, "Unrelated") {
		t.Fatal("search matched everything")
	}
	if out := want(t, env.Get(env.Other, "/docs?q="+url.QueryEscape("हिन्दी")), 200); !strings.Contains(out, path(id)) {
		t.Error("Hindi search found nothing")
	}
	// Nothing typed may reach FTS5 as syntax.
	for _, q := range []string{`"`, `""`, `*`, `(`, `a AND`, `OR`, `NEAR(a b)`, `title:toner`, `-x`, `^a`, `a"b`, `{body}: x`,
		"\x00", "\u0301", "\u0301\u0301 x", "a\u200db", "'; DROP TABLE docs; --", "💥", strings.Repeat("w ", 500), strings.Repeat("z", 5000), "%_"} {
		w := env.Get(env.Member, "/docs?q="+url.QueryEscape(q))
		if w.Code != 200 {
			t.Errorf("q=%q: status %d", q, w.Code)
		}
	}
	// Archived pages leave the search and join the archived one.
	want(t, env.Post(env.Member, path(id)+"/archive", url.Values{"archived": {"1"}}), http.StatusSeeOther)
	if strings.Contains(want(t, env.Get(env.Member, "/docs?q=toner"), 200), path(id)+`"`) {
		t.Error("archived page in search")
	}
	if !strings.Contains(want(t, env.Get(env.Member, "/docs?q=toner&archived=1"), 200), path(id)+`"`) {
		t.Error("archived search")
	}
	want(t, env.Post(env.Member, path(id)+"/archive", url.Values{"archived": {"0"}}), http.StatusSeeOther)
	// The index follows edits and deletes.
	want(t, save(env, env.Member, id, 1, "Printer", "ribbon only"), http.StatusSeeOther)
	if strings.Contains(want(t, env.Get(env.Member, "/docs?q=toner"), 200), path(id)+`"`) {
		t.Error("old text still found")
	}
	want(t, env.Post(env.Admin, path(id)+"/delete", nil), http.StatusSeeOther)
	if strings.Contains(want(t, env.Get(env.Member, "/docs?q=ribbon"), 200), path(id)+`"`) {
		t.Error("deleted page found")
	}
	checkIndex(t, env)
}

func TestArchiveAndDelete(t *testing.T) {
	env := setup(t)
	top := create(t, env, env.Member, "Top", "", 0)
	mid := create(t, env, env.Member, "Middle", "", top)
	leaf := create(t, env, env.Member, "Leaf", "", mid)

	want(t, env.Post(env.Member, path(mid)+"/archive", url.Values{"archived": {"1"}}), http.StatusSeeOther)
	list := want(t, env.Get(env.Member, "/docs"), 200)
	if strings.Contains(list, ">Middle<") || !strings.Contains(list, ">Leaf<") {
		t.Fatal("tree after archive:\n" + list)
	}
	if !strings.Contains(want(t, env.Get(env.Member, path(top)), 200), ">Leaf<") {
		t.Fatal("leaf should show under top")
	}
	// Saving the leaf must not move it out of its archived parent.
	edit := want(t, env.Get(env.Member, path(leaf)+"/edit"), 200)
	if !strings.Contains(edit, fmt.Sprintf(`<option value="%d" selected>Middle (archived)</option>`, mid)) {
		t.Fatal("archived parent not kept:\n" + html.UnescapeString(edit))
	}

	want(t, env.Post(env.Member, path(mid)+"/delete", nil), http.StatusForbidden)
	want(t, env.Post(env.Admin, path(mid)+"/delete", nil), http.StatusSeeOther)
	if load(t, env, leaf).Parent != top {
		t.Fatal("sub-pages should move up a level")
	}
	want(t, env.Get(env.Member, path(mid)), 404)
	want(t, env.Post(env.Admin, path(mid)+"/delete", nil), 404)
	want(t, env.Post(env.Member, path(mid)+"/archive", url.Values{"archived": {"1"}}), 404)
	checkIndex(t, env)
}

func TestTreeIsPaged(t *testing.T) {
	env := setup(t)
	root := create(t, env, env.Member, "Root", "", 0)
	for i := range core.PageSize + 5 {
		create(t, env, env.Member, fmt.Sprintf("Child %03d", i), "", root)
	}
	first := want(t, env.Get(env.Member, "/docs"), 200)
	second := want(t, env.Get(env.Member, "/docs?page=2"), 200)
	if strings.Contains(first, "Child 049") || !strings.Contains(second, "Child 049") || !strings.Contains(second, "Continuing under Root") {
		t.Fatal("tree paging")
	}
	want(t, env.Get(env.Member, "/docs?page=99999"), 200)
	want(t, env.Get(env.Member, path(root)+"?page=2"), 200)
}

func TestTreeSurvivesALoopInTheData(t *testing.T) {
	ix := index{1: {ID: 1, Parent: 2, Title: "a"}, 2: {ID: 2, Parent: 1, Title: "b"}}
	ix.tree()
	ix.ancestors(1)
	ix.parents(1, 2)
}

func TestStarters(t *testing.T) {
	env := setup(t)
	for _, s := range starters[1:] {
		out := want(t, env.Get(env.Member, "/docs/new?template="+s.Key), 200)
		title, body := (&docs{app: env.App}).startWith(s.Key)
		if strings.Contains(title+body, "{date}") || len(core.TaskRefs(title+body)) != 0 || !strings.Contains(out, html.EscapeString(title)) {
			t.Errorf("starter %s", s.Key)
		}
	}
	want(t, env.Get(env.Member, "/docs/new?template=nope&parent=999"), 200)
	want(t, env.Get(env.Member, "/static/docs/docs.js"), 200)
	want(t, env.Get(env.Member, "/static/docs/docs.css"), 200)
}
