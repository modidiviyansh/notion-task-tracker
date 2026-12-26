package main

// The whole program over real HTTP: everyone signs in with an emailed code,
// every page is crawled, and the main actions are done through the forms the
// pages serve, so a field or route that two packages disagree on fails here.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"updesk/internal/core"
)

const hookSecret = "example-webhook-secret"

type world struct {
	t    *testing.T
	app  *core.App
	base string

	mu    sync.Mutex
	mails []core.Mail
	chats []string
}

func boot(t *testing.T) *world {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	w := &world{t: t, base: "http://" + srv.Listener.Addr().String()}
	app, err := core.New(core.Config{
		BaseURL: w.base, AdminEmails: []string{"admin@example.com"}, DataDir: t.TempDir(),
		Port: "0", GitHubWebhookSecret: hookSecret, Dev: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	app.Log = slog.New(slog.DiscardHandler)
	app.Deliver = func(_ context.Context, m core.Mail) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.mails = append(w.mails, m)
		return nil
	}
	app.PostChat = func(_ context.Context, text string) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.chats = append(w.chats, text)
		return nil
	}
	register(app)
	w.app = app
	srv.Config.Handler = app.Handler()
	srv.Start()
	t.Cleanup(func() {
		srv.Close()
		app.Close()
	})
	return w
}

// browser is one person's cookie jar. Redirects are followed by hand so that
// each step can be checked.
type browser struct {
	*world
	who    string
	c      *http.Client
	hidden []string // links this person may follow only to be told there is nothing
}

func (b *browser) expect(path string) int {
	if slices.Contains(b.hidden, path) {
		return http.StatusNotFound
	}
	return http.StatusOK
}

func (w *world) browser(who string) *browser {
	jar, err := cookiejar.New(nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return &browser{world: w, who: who, c: &http.Client{
		Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type page struct {
	status int
	path   string // where it ended up, after local redirects
	body   string
	header http.Header
}

func (b *browser) do(method, path, contentType string, body io.Reader) page {
	b.t.Helper()
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", b.base)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Content-Type", contentType)
	}
	res, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return page{res.StatusCode, path, string(data), res.Header}
}

// follow goes through redirects that stay on this site.
func (b *browser) follow(p page) page {
	b.t.Helper()
	for range 5 {
		to := p.header.Get("Location")
		if p.status != http.StatusSeeOther || !strings.HasPrefix(to, "/") {
			return p
		}
		p = b.do(http.MethodGet, to, "", nil)
		p.path = to
	}
	b.t.Fatalf("%s: redirect loop at %s", b.who, p.path)
	return p
}

func (b *browser) get(path string) page {
	b.t.Helper()
	return b.follow(b.do(http.MethodGet, path, "", nil))
}

// open is get for a page that must be there.
func (b *browser) open(path string) page {
	b.t.Helper()
	p := b.get(path)
	if p.status != http.StatusOK {
		b.t.Fatalf("%s: GET %s: status %d", b.who, path, p.status)
	}
	return p
}

var (
	formRE    = regexp.MustCompile(`(?s)<form\b([^>]*)>(.*?)</form>`)
	controlRE = regexp.MustCompile(`(?s)<(input|select|textarea|button)\b([^>]*)>`)
	attrRE    = regexp.MustCompile(`([a-zA-Z-]+)(?:="([^"]*)")?`)
)

func attrs(s string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRE.FindAllStringSubmatch(s, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

type form struct {
	action string
	post   bool
	fields map[string]bool // every named control
	hidden url.Values
}

// forms reads the forms of a page. A button's formaction makes a second entry.
func forms(body string) []form {
	var out []form
	for _, m := range formRE.FindAllStringSubmatch(body, -1) {
		own := attrs(m[1])
		f := form{action: own["action"], post: strings.EqualFold(own["method"], "post"), fields: map[string]bool{}, hidden: url.Values{}}
		others := []string{}
		for _, c := range controlRE.FindAllStringSubmatch(m[2], -1) {
			a := attrs(c[2])
			if a["formaction"] != "" {
				others = append(others, a["formaction"])
			}
			if a["name"] == "" {
				continue
			}
			f.fields[a["name"]] = true
			if c[1] == "input" && a["type"] == "hidden" {
				f.hidden.Add(a["name"], a["value"])
			}
		}
		out = append(out, f)
		for _, action := range others {
			g := f
			g.action = action
			out = append(out, g)
		}
	}
	return out
}

// send fills in the form with this action on the page at `on` and submits it.
// Every value must belong to a field the form really has. The hidden fields go
// with it, as a browser would send them.
func (b *browser) send(on, action string, values url.Values) page {
	b.t.Helper()
	served := b.open(on)
	for _, f := range forms(served.body) {
		if f.action != action || !f.post {
			continue
		}
		all := url.Values{}
		for k, v := range f.hidden {
			all[k] = v
		}
		for k, v := range values {
			if !f.fields[k] {
				b.t.Fatalf("%s: the form %s on %s has no field %q", b.who, action, on, k)
			}
			all[k] = v
		}
		return b.do(http.MethodPost, action, "application/x-www-form-urlencoded", strings.NewReader(all.Encode()))
	}
	b.t.Fatalf("%s: no form posting to %s on %s", b.who, action, on)
	return page{}
}

var flashRE = regexp.MustCompile(`class="flash flash-(ok|error)" role="[a-z]+">([^<]*)<`)

// did submits a form and expects it to work: a 303 to a page that loads, with no
// complaint. It returns that page.
func (b *browser) did(on, action string, values url.Values) page {
	b.t.Helper()
	res := b.send(on, action, values)
	if res.status != http.StatusSeeOther {
		b.t.Fatalf("%s: POST %s: status %d\n%s", b.who, action, res.status, clip(res.body))
	}
	next := b.follow(res)
	if next.status != http.StatusOK {
		b.t.Fatalf("%s: after POST %s: %s gave %d", b.who, action, next.path, next.status)
	}
	if m := flashRE.FindStringSubmatch(next.body); m != nil && m[1] == "error" {
		b.t.Fatalf("%s: POST %s: %s", b.who, action, html.UnescapeString(m[2]))
	}
	return next
}

func clip(s string) string {
	if i := strings.Index(s, "<main"); i >= 0 {
		s = s[i:]
	}
	return s[:min(len(s), 900)]
}

func (w *world) codeFor(email string) string {
	w.t.Helper()
	w.app.Flush()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range slices.Backward(w.mails) {
		if m.To == email {
			return regexp.MustCompile(`\b[0-9]{6}\b`).FindString(m.Text)
		}
	}
	w.t.Fatalf("no sign-in email for %s", email)
	return ""
}

// signIn goes through both steps, starting from the page the person asked for.
func (b *browser) signIn(email, wanted string) page {
	b.t.Helper()
	first := b.do(http.MethodGet, wanted, "", nil)
	if first.status != http.StatusSeeOther || !strings.HasPrefix(first.header.Get("Location"), "/login") {
		b.t.Fatalf("signed out GET %s: %d %s", wanted, first.status, first.header.Get("Location"))
	}
	login := first.header.Get("Location")
	b.did(login, "/login", url.Values{"email": {email}})
	res := b.send("/login/code", "/login/code", url.Values{"code": {b.codeFor(email)}})
	if res.status != http.StatusSeeOther {
		b.t.Fatalf("sign in %s: %d", email, res.status)
	}
	return b.follow(res)
}

var (
	linkRE    = regexp.MustCompile(`\s(?:href|src)="(/[^"]*)"`)
	handlerRE = regexp.MustCompile(`<[a-zA-Z][^>]*\son[a-z]+\s*=`)
	scriptRE  = regexp.MustCompile(`<script\b[^>]*>`)
	sideRE    = regexp.MustCompile(`(?s)<nav class="side".*?</nav>`)
)

// check is what every HTML page must satisfy.
func (b *browser) check(p page) {
	b.t.Helper()
	for _, bad := range []string{"<no value>", "ZgotmplZ", "%!", "&lt;no value&gt;", "javascript:"} {
		if strings.Contains(p.body, bad) {
			b.t.Errorf("%s: %s contains %q", b.who, p.path, bad)
		}
	}
	if m := handlerRE.FindString(p.body); m != "" {
		b.t.Errorf("%s: %s has an inline handler: %s", b.who, p.path, m)
	}
	for _, s := range scriptRE.FindAllString(p.body, -1) {
		if !strings.Contains(s, ` src="/static/`) {
			b.t.Errorf("%s: %s has a script that the CSP blocks: %s", b.who, p.path, s)
		}
	}
	if csp := p.header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self';") {
		b.t.Errorf("%s: %s has no CSP", b.who, p.path)
	}
	if side := sideRE.FindString(p.body); side != "" && !strings.HasPrefix(p.path, "/inbox") && strings.Count(side, `aria-current="page"`) != 1 {
		b.t.Errorf("%s: %s highlights %d menu entries", b.who, p.path, strings.Count(side, `aria-current="page"`))
	}
	// Every form must post to a route that exists.
	for _, f := range forms(p.body) {
		method := http.MethodGet
		if f.post {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, b.base+f.action, nil)
		if _, pattern := b.app.Mux.Handler(req); pattern == "" || pattern == "/" {
			b.t.Errorf("%s: %s has a form for %s %s, which nothing handles", b.who, p.path, method, f.action)
		}
	}
}

func calendarStep(path string) bool {
	return strings.Contains(path, "month=") || strings.Contains(path, "day=") || strings.Contains(path, "week=")
}

// crawl follows every link from the start pages. All of them must load.
func (b *browser) crawl(start ...string) map[string]page {
	b.t.Helper()
	seen := map[string]page{}
	queue := slices.Clone(start)
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if _, ok := seen[path]; ok {
			continue
		}
		if len(seen) > 2000 {
			b.t.Fatalf("%s: the crawl does not end, now at %s", b.who, path)
		}
		p := b.get(path)
		p.path = path
		seen[path] = p
		if p.status != b.expect(path) {
			b.t.Errorf("%s: GET %s: status %d", b.who, path, p.status)
		}
		if p.status != http.StatusOK {
			continue
		}
		if !strings.HasPrefix(p.header.Get("Content-Type"), "text/html") {
			continue
		}
		b.check(p)
		for _, m := range linkRE.FindAllStringSubmatch(p.body, -1) {
			link, _, _ := strings.Cut(html.UnescapeString(m[1]), "#")
			// Months and weeks go on for ever in both directions: one step is enough.
			if calendarStep(link) && calendarStep(path) {
				continue
			}
			queue = append(queue, link)
		}
	}
	return seen
}

func (w *world) id(query string, args ...any) string {
	w.t.Helper()
	var id int64
	if err := w.app.RDB.QueryRow(query, args...).Scan(&id); err != nil {
		w.t.Fatalf("%s %v: %v", query, args, err)
	}
	return strconv.FormatInt(id, 10)
}

func (w *world) count(query string, args ...any) int {
	w.t.Helper()
	n, err := strconv.Atoi(w.id(query, args...))
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *world) taskID(title string) string {
	w.t.Helper()
	return w.id(`SELECT id FROM tasks WHERE title = ?`, title)
}

func v(pairs ...string) url.Values {
	out := url.Values{}
	for i := 0; i < len(pairs); i += 2 {
		out.Add(pairs[i], pairs[i+1])
	}
	return out
}

func TestTheWholeProduct(t *testing.T) {
	w := boot(t)
	now := time.Now().In(w.app.IST)
	today := core.Day(now)
	week := core.Day(now.AddDate(0, 0, -(int(now.Weekday())+6)%7))

	if p := w.browser("nobody").open("/healthz"); p.body != "ok\n" {
		t.Fatalf("healthz: %q", p.body)
	}

	admin := w.browser("admin")
	if p := admin.signIn("admin@example.com", "/team"); p.path != "/team" {
		t.Fatalf("after sign-in: %s", p.path)
	}

	// UpTeam: people and projects.
	admin.did("/team", "/team/people", v("name", "Mira Member", "email", "mira@example.com", "role", "member"))
	admin.did("/team", "/team/people", v("name", "Omar Other", "email", "omar@example.com", "role", "member"))
	admin.did("/team", "/team/projects", v("name", "School Site"))
	project := w.id(`SELECT id FROM projects`)
	admin.did("/team", "/team/projects/"+project, v("name", "School Website"))
	omarID := w.id(`SELECT id FROM users WHERE email = 'omar@example.com'`)
	miraID := w.id(`SELECT id FROM users WHERE email = 'mira@example.com'`)

	// UpNotices and UpLinks.
	admin.did("/notices", "/notices", v("title", "Founders day", "body", "Come **early**.", "pinned", "1", "chat", "1"))
	notice := w.id(`SELECT id FROM notices`)
	admin.did("/notices/"+notice, "/notices/"+notice, v("title", "Founders day on Friday", "body", "Come early."))
	admin.did("/notices", "/notices/"+notice+"/pin", v())
	admin.did("/links", "/links", v("name", "Example", "url", "https://example.com", "description", "A link"))
	link := w.id(`SELECT id FROM app_links WHERE name = 'Example'`)
	admin.did("/links", "/links/"+link+"/move", v("dir", "up"))
	admin.did("/links", "/links/"+link, v("name", "Example site", "url", "https://example.com", "description", ""))
	w.mu.Lock()
	posted := len(w.chats)
	w.mu.Unlock()
	if posted != 1 {
		t.Errorf("chat messages after a notice: %d", posted)
	}

	// Tasks: UpAdd and its preview, the full form, a subtask, the edit form.
	if p := admin.open("/tasks/preview?text=" + url.QueryEscape("Paint the gate tomorrow p1 @mira #school-website")); !strings.Contains(p.body, "Mira Member") || !strings.Contains(p.body, "School Website") || !strings.Contains(p.body, "P1 Urgent") {
		t.Errorf("preview: %s", p.body)
	}
	admin.did("/", "/tasks/quick", v("text", "Paint the gate tomorrow p1 @mira #school-website"))
	gate := w.taskID("Paint the gate")
	admin.did("/tasks/new", "/tasks", v("title", "Secret audit", "body", "Only Omar.", "status", "todo",
		"priority", "2", "due", today, "project", project, "assignee", omarID))
	audit := w.taskID("Secret audit")
	admin.did("/tasks/"+gate, "/tasks/"+gate+"/subtasks", v("text", "Buy the paint today @mira"))
	paint := w.taskID("Buy the paint")
	admin.did("/tasks/"+gate, "/tasks/"+gate, v("title", "Paint the main gate", "status", "doing", "priority", "1",
		"due", today, "project", project, "assignee", miraID))

	// A member.
	mira := w.browser("mira")
	if p := mira.signIn("mira@example.com", "/tasks/"+gate); p.path != "/tasks/"+gate || !strings.Contains(p.body, "Paint the main gate") {
		t.Fatalf("after sign-in: %s", p.path)
	}
	// A member's home page has "add a task for today": the task is also picked.
	mira.did("/", "/tasks/quick", v("text", "Order chairs friday"))
	chairs := w.taskID("Order chairs")
	if w.count(`SELECT count(*) FROM day_plan WHERE user_id = ? AND task_id = ?`, miraID, chairs) != 1 {
		t.Errorf("the task added for today is not picked")
	}
	// A mistyped name brings back the full form, which keeps the pick.
	if p := mira.send("/", "/tasks/quick", v("text", "Count stools @nobody")); p.status != http.StatusBadRequest ||
		!strings.Contains(p.body, `name="today" value="1"`) {
		t.Errorf("the full form lost the pick for today: %d", p.status)
	}
	stools := v("title", "Count stools", "status", "todo", "today", "1")
	if p := mira.do(http.MethodPost, "/tasks", "application/x-www-form-urlencoded", strings.NewReader(stools.Encode())); p.status != http.StatusSeeOther {
		t.Fatalf("the full form: status %d", p.status)
	}
	if w.count(`SELECT count(*) FROM day_plan WHERE user_id = ? AND task_id = ?`, miraID, w.taskID("Count stools")) != 1 {
		t.Errorf("the full form did not pick the task")
	}
	mira.did("/tasks/"+gate, "/tasks/"+gate+"/comments", v("body", "Primer is on."))
	// Status from the board's card menu comes back to the board.
	if p := mira.did("/board", "/tasks/"+chairs+"/status", v("status", "review")); p.path != "/board" {
		t.Errorf("board move went to %s", p.path)
	}
	// The one-click Done on UpNext.
	mira.did("/", "/tasks/"+paint+"/set", v())
	if p := mira.open("/tasks/" + gate); !strings.Contains(p.body, "1 of 1 done") {
		t.Errorf("subtask progress missing")
	}

	// UpDocs, linked to a task both ways.
	mira.did("/docs/new", "/docs", v("title", "Gate plan", "body", "See UP-"+gate+" and UP-"+audit+".", "parent", "0"))
	doc := w.id(`SELECT id FROM docs`)
	view := mira.open("/docs/" + doc)
	if !strings.Contains(view.body, `href="/tasks/`+gate+`"`) || !strings.Contains(view.body, "Paint the main gate") {
		t.Errorf("document does not link to its task")
	}
	if strings.Contains(view.body, "Secret audit") {
		t.Errorf("document shows a member the title of a task they cannot see")
	}
	if p := mira.open("/tasks/" + gate); !strings.Contains(p.body, `href="/docs/`+doc+`">Gate plan`) {
		t.Errorf("task does not list the document that mentions it")
	}
	mira.did("/docs/"+doc+"/edit", "/docs/"+doc, v("title", "Gate plan", "body", "Primer, then paint. UP-"+gate, "parent", "0"))
	rev := w.id(`SELECT min(id) FROM doc_revisions`)
	mira.did("/docs/"+doc+"/history/"+rev, "/docs/"+doc+"/history/"+rev+"/restore", v())
	mira.did("/docs/new?parent="+doc, "/docs", v("title", "Colours", "body", "Blue.", "parent", doc))
	if p := mira.open("/docs?q=gate"); !strings.Contains(p.body, "/docs/"+doc) {
		t.Errorf("document search found nothing")
	}

	// UpHours: from the task page and from the diary, submit the day, send it
	// back, submit again, approve.
	if p := mira.did("/tasks/"+gate, "/hours", v("day", today, "hours", "1.5", "note", "sanding")); p.path != "/tasks/"+gate+"#hours" {
		t.Errorf("logging from the task page went to %s", p.path)
	}
	diary := "/hours/day?day=" + today
	mira.did("/hours", diary, v("hours_s"+chairs, "0:45", "note_s"+chairs, "rang the shop", "do", "submit"))
	queue := "/hours/approvals/" + miraID + "/" + week
	admin.did(queue, queue+"/reject", v("note", "Which gate?"))
	if p := mira.open("/hours"); !strings.Contains(p.body, "Which gate?") {
		t.Errorf("the reason for sending back is not shown")
	}
	mira.did("/hours", diary, v("do", "submit"))
	admin.did("/hours/approvals", queue+"/approve", v())
	if p := mira.send("/tasks/"+gate, "/hours", v("day", today, "hours", "1", "note", "late")); p.status != http.StatusSeeOther {
		t.Errorf("log into an approved day: %d", p.status)
	} else if after := mira.follow(p); !strings.Contains(after.body, "flash-error") {
		t.Errorf("an approved day took more time")
	}
	csv := admin.get("/hours/export?from=" + week + "&to=" + today)
	if csv.status != 200 || !strings.Contains(csv.body, "Mira Member") || !strings.Contains(csv.body, "sanding") {
		t.Errorf("hours export: %d %s", csv.status, csv.body)
	}

	// UpLeave.
	from := core.Day(now.AddDate(0, 0, 2))
	mira.did("/leave", "/leave", v("kind", "sick", "from", from, "reason", "private-reason"))
	leave := w.id(`SELECT id FROM leave_requests`)
	admin.did("/leave/approvals", "/leave/"+leave+"/approve", v("note", "Get well"))
	omar := w.browser("omar")
	omar.signIn("omar@example.com", "/leave")
	if p := omar.open("/"); !strings.Contains(p.body, "Mira Member") {
		t.Errorf("approved leave is not on UpNext")
	}
	for _, path := range []string{"/", "/leave"} {
		if p := omar.open(path); strings.Contains(p.body, "private-reason") || strings.Contains(p.body, "<td>Sick</td>") {
			t.Errorf("%s shows another person's leave reason or kind", path)
		}
	}
	omar.did("/leave", "/leave", v("kind", "casual", "from", core.Day(now.AddDate(0, 0, 9))))
	mine := w.id(`SELECT max(id) FROM leave_requests`)
	omar.did("/leave", "/leave/"+mine+"/cancel", v())

	// GitHub webhook: a commit that names the task.
	payload := `{"ref":"refs/heads/main","commits":[{"message":"Gate hinges UP-` + gate + `","url":"https://github.com/example/repo/commit/abc","distinct":true}]}`
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write([]byte(payload))
	req, _ := http.NewRequest(http.MethodPost, w.base+"/hooks/github", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	hook, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hook.Body.Close()
	if p := mira.open("/tasks/" + gate); hook.StatusCode != 204 || !strings.Contains(p.body, "Gate hinges") {
		t.Errorf("webhook %d, link on the task: %v", hook.StatusCode, strings.Contains(p.body, "Gate hinges"))
	}

	// CSV import through UpTeam: preview, then apply.
	admin.importFile("\ufeffTask Name,Status,Priority,Assignee,Due Date,Notion ID,Parent Task\n" +
		"Imported parent,Done,P1 - Urgent,Mira Member,2026-12-01,example-1,\n" +
		"Imported child,To Do,,Nobody Known,,example-2,Imported parent\n")
	if n := w.count(`SELECT count(*) FROM tasks WHERE source = 'import'`); n != 2 {
		t.Errorf("imported %d tasks", n)
	}
	export := admin.open("/team/export")
	if !strings.Contains(export.body, "Imported child") || !strings.Contains(export.body, "Secret audit") {
		t.Errorf("task export is missing rows")
	}

	// UpConnect: Claude Code signs in and adds work.
	token := mira.connectClaude()
	who := w.tool(token, "whoami", map[string]any{})
	if !strings.Contains(who, "Mira Member") {
		t.Errorf("whoami: %s", who)
	}
	added := w.tool(token, "add_task", map[string]any{"title": "Added by Claude", "project": "School Website"})
	if !strings.Contains(added, "Added by Claude") {
		t.Errorf("add_task: %s", added)
	}
	fromClaude := w.taskID("Added by Claude")
	w.tool(token, "add_subtask", map[string]any{"parent": "UP-" + fromClaude, "title": "A step"})
	if found := w.tool(token, "find_tasks", map[string]any{}); strings.Contains(found, "Secret audit") || !strings.Contains(found, "A step") {
		t.Errorf("find_tasks: %s", found)
	}
	for _, name := range []string{"list_projects", "list_people"} {
		w.tool(token, name, map[string]any{})
	}
	if p := mira.open("/tasks/" + fromClaude); !strings.Contains(p.body, "through Claude") {
		t.Errorf("task page does not say Claude added it")
	}

	// Inbox and Chat alerts: Mira has unread items, marks one and then all read;
	// Chat received urgent task + leave requests without leave kind/reason.
	w.app.Flush()
	w.mu.Lock()
	allChats := strings.Join(w.chats, "\n")
	w.mu.Unlock()
	if !strings.Contains(allChats, "Paint the gate") || !strings.Contains(allChats, "Mira Member") {
		t.Errorf("chat missing urgent task or leave: %s", allChats)
	}
	if strings.Contains(allChats, "private-reason") || strings.Contains(strings.ToLower(allChats), "sick") {
		t.Errorf("chat leaked leave reason or kind: %s", allChats)
	}
	miraInbox := mira.open("/inbox")
	if !strings.Contains(miraInbox.body, "bell-count") || !strings.Contains(miraInbox.body, "Founders day") {
		t.Errorf("mira inbox missing expected items")
	}
	miraFirstInbox := w.id(`SELECT min(id) FROM inbox WHERE user_id = ? AND read_at IS NULL`, miraID)
	mira.did("/inbox", "/inbox/"+miraFirstInbox+"/read", v())
	mira.did("/inbox", "/inbox/read-all", v())
	if strings.Contains(mira.open("/inbox").body, "bell-count") {
		t.Errorf("mira still has unread count after Mark all read")
	}

	// A member cannot reach what is not theirs, by any screen.
	for _, path := range []string{"/tasks/" + audit, "/team", "/team/export", "/team/import",
		"/hours/approvals", "/leave/approvals", "/tasks?tab=unowned"} {
		if p := mira.get(path); p.status != 404 && p.status != 403 {
			t.Errorf("member GET %s: %d", path, p.status)
		}
	}

	// Every screen and everything it links to, for both roles.
	everywhere := []string{"/", "/board", "/tasks", "/tasks?tab=focus", "/tasks?tab=mine", "/tasks?tab=upcoming",
		"/tasks?tab=slipping", "/tasks?tab=shipped", "/tasks?tab=all", "/tasks?tab=all&q=gate", "/tasks/new",
		"/docs", "/docs?archived=1", "/docs/new", "/docs/new?template=spec", "/hours", "/leave", "/analytics",
		"/notices", "/links", "/connect"}
	adminPages := admin.crawl(append(everywhere, "/tasks?tab=unowned", "/team", "/team/import",
		"/hours/approvals", queue, "/leave/approvals")...)
	// A UP- key typed into a document is a link for everyone who reads it.
	mira.hidden = []string{"/tasks/" + audit}
	memberPages := mira.crawl(everywhere...)
	t.Logf("crawled %d pages as admin, %d as a member", len(adminPages), len(memberPages))
	for path, p := range memberPages {
		if strings.Contains(p.body, "Secret audit") {
			t.Errorf("member sees another person's task on %s", path)
		}
		if strings.Contains(p.body, `href="/team`) {
			t.Errorf("member is shown an UpTeam link on %s", path)
		}
	}
	for _, path := range []string{"/tasks/" + audit, "/team/people/" + omarID, "/notices/" + notice} {
		if _, ok := adminPages[path]; !ok {
			t.Errorf("no screen links the admin to %s", path)
		}
	}

	// Tidying up, and the other ways out.
	mira.did("/connect", "/connect/"+w.id(`SELECT id FROM oauth_grants`)+"/disconnect", v())
	if code := w.mcp(token, "ping", nil).status; code != 401 {
		t.Errorf("disconnected Claude: %d", code)
	}
	mira.did("/docs/"+doc, "/docs/"+doc+"/archive", v())
	admin.did("/docs/"+doc, "/docs/"+doc+"/delete", v())
	admin.did("/notices", "/notices/"+notice+"/expire", v())
	admin.did("/notices", "/notices/"+notice+"/delete", v())
	admin.did("/links", "/links/"+link+"/delete", v())
	admin.did("/tasks/"+audit, "/tasks/"+audit+"/delete", v())
	admin.did("/team", "/team/projects/"+project+"/archive", v())
	admin.did("/team/people/"+omarID, "/team/people/"+omarID+"/deactivate", v())
	if p := omar.do(http.MethodGet, "/", "", nil); p.status != http.StatusSeeOther {
		t.Errorf("deactivated person still signed in: %d", p.status)
	}
	admin.did("/team/people/"+omarID, "/team/people/"+omarID+"/activate", v())
	if p := mira.send("/leave", "/theme", v("theme", "dark")); p.status != 303 {
		t.Errorf("theme: %d", p.status)
	}
	if p := mira.open("/leave"); !strings.Contains(p.body, `data-theme="dark"`) {
		t.Errorf("theme did not stick")
	}
	if res := mira.send("/", "/logout", v()); res.status != 303 {
		t.Errorf("logout: %d", res.status)
	}
	if p := mira.do(http.MethodGet, "/", "", nil); p.status != http.StatusSeeOther {
		t.Errorf("signed out but still in: %d", p.status)
	}

	// The commands.
	ctx := context.Background()
	if err := w.app.Run(ctx, []string{"backup"}); err != nil {
		t.Errorf("backup: %v", err)
	}
	file := filepath.Join(t.TempDir(), "again.csv")
	if err := os.WriteFile(file, []byte("Task Name,Notion ID\nImported parent,example-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.app.Run(ctx, []string{"import", file}); err != nil {
		t.Errorf("import: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM tasks WHERE source = 'import'`); n != 2 {
		t.Errorf("re-import made %d tasks", n)
	}
}

func (b *browser) importFile(content string) {
	b.t.Helper()
	var body strings.Builder
	m := multipart.NewWriter(&body)
	part, err := m.CreateFormFile("file", "export.csv")
	if err != nil {
		b.t.Fatal(err)
	}
	io.WriteString(part, content)
	m.Close()
	preview := b.do(http.MethodPost, "/team/import", m.FormDataContentType(), strings.NewReader(body.String()))
	if preview.status != 200 || !strings.Contains(preview.body, "Nobody Known") {
		b.t.Fatalf("preview: %d %s", preview.status, clip(preview.body))
	}
	b.check(preview)
	for _, f := range forms(preview.body) {
		if f.action == "/team/import" && f.post {
			done := b.follow(b.do(http.MethodPost, f.action, "application/x-www-form-urlencoded", strings.NewReader(f.hidden.Encode())))
			if !strings.Contains(done.body, "Imported: 2 new") {
				b.t.Fatalf("apply: %s", clip(done.body))
			}
			return
		}
	}
	b.t.Fatal("the preview has no Apply form")
}

// connectClaude runs the OAuth flow as Claude Code would, with this browser
// giving consent, and returns the access token.
func (b *browser) connectClaude() string {
	b.t.Helper()
	const client = "https://claude.ai/oauth/claude-code-client-metadata"
	const redirect = "http://localhost:45123/callback"
	verifier := strings.Repeat("example-verifier-", 3)
	sum := sha256.Sum256([]byte(verifier))
	authorize := "/oauth/authorize?" + v("response_type", "code", "client_id", client, "redirect_uri", redirect,
		"state", "xyz", "code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]),
		"code_challenge_method", "S256", "resource", b.base+"/mcp").Encode()

	consent := b.open(authorize)
	b.check(consent)
	if csp := consent.header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' http://localhost:45123") {
		b.t.Errorf("consent CSP would block the redirect: %s", csp)
	}
	res := b.send(authorize, "/oauth/authorize", v("decision", "allow"))
	to, err := url.Parse(res.header.Get("Location"))
	if err != nil || res.status != 303 || to.Query().Get("code") == "" || to.Query().Get("state") != "xyz" {
		b.t.Fatalf("authorize: %d %s", res.status, res.header.Get("Location"))
	}
	token, err := http.PostForm(b.base+"/oauth/token", v("grant_type", "authorization_code", "client_id", client,
		"redirect_uri", redirect, "code", to.Query().Get("code"), "code_verifier", verifier, "resource", b.base+"/mcp"))
	if err != nil {
		b.t.Fatal(err)
	}
	defer token.Body.Close()
	var out struct {
		Access string `json:"access_token"`
	}
	if err := json.NewDecoder(token.Body).Decode(&out); err != nil || out.Access == "" {
		b.t.Fatalf("token: %d %v", token.StatusCode, err)
	}
	return out.Access
}

func (w *world) mcp(token, method string, params any) page {
	w.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		w.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, w.base+"/mcp", strings.NewReader(string(body)))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	return page{status: res.StatusCode, body: string(data), header: res.Header}
}

// tool calls an MCP tool that must work and returns its answer as JSON.
func (w *world) tool(token, name string, args map[string]any) string {
	w.t.Helper()
	res := w.mcp(token, "tools/call", map[string]any{"name": name, "arguments": args})
	if res.status != 200 || strings.Contains(res.body, `"isError":true`) || strings.Contains(res.body, `"error":{`) {
		w.t.Fatalf("%s: %d %s", name, res.status, res.body)
	}
	return res.body
}
