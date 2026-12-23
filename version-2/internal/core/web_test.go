package core_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestSecurityHeaders(t *testing.T) {
	env := coretest.New(t)
	h := env.Get(nil, "/login").Header()
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{
		"script-src 'self';", "style-src 'self' 'unsafe-inline' https://fonts.googleapis.com;",
		"font-src https://fonts.gstatic.com;", "frame-ancestors 'none'", "form-action 'self'",
	} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP lacks %q: %s", want, csp)
		}
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Strict-Transport-Security") == "" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", h)
	}

	env.Public("GET /consent", func(w http.ResponseWriter, r *http.Request) {
		core.SetFormAction(w, "https://claude.ai", "http://localhost:5123", "https://x.example.com; script-src *", "*")
	})
	csp = env.Get(nil, "/consent").Header().Get("Content-Security-Policy")
	if !strings.HasSuffix(csp, "form-action 'self' https://claude.ai http://localhost:5123") {
		t.Errorf("consent CSP: %s", csp)
	}
}

func TestCrossSitePostsAreRefused(t *testing.T) {
	env := coretest.New(t)
	for _, p := range []string{"POST /echo", "POST /mcp", "POST /oauth/token", "POST /oauth/register", "POST /hooks/github"} {
		env.Public(p, func(w http.ResponseWriter, r *http.Request) {})
	}
	post := func(path string) int {
		r := env.Request(nil, "POST", path, nil)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://evil.example.com")
		return env.Serve(r).Code
	}
	for _, path := range []string{"/echo", "/theme", "/logout", "/login", "/team/people"} {
		if got := post(path); got != http.StatusForbidden {
			t.Errorf("cross-site POST %s: %d", path, got)
		}
	}
	for _, path := range []string{"/mcp", "/oauth/token", "/oauth/register", "/hooks/github"} {
		if got := post(path); got != http.StatusOK {
			t.Errorf("cookie-less endpoint %s: %d", path, got)
		}
	}
}

func TestBodyLimits(t *testing.T) {
	env := coretest.New(t)
	ran := false
	env.Page("POST /save", func(w http.ResponseWriter, r *http.Request, u *core.User) { ran = true })
	env.AdminPage("POST /team/import", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	})
	big := url.Values{"text": {strings.Repeat("a", 2<<20)}}
	if got := env.Post(env.Member, "/save", big).Code; got != http.StatusRequestEntityTooLarge || ran {
		t.Fatalf("2 MB form: %d, handler ran: %v", got, ran)
	}
	send := func(n int) int {
		r := env.Request(env.Admin, "POST", "/team/import", strings.NewReader(strings.Repeat("a", n)))
		r.Header.Set("Content-Type", "text/csv")
		return env.Serve(r).Code
	}
	if got := send(4 << 20); got != http.StatusOK {
		t.Fatalf("4 MB import: %d", got)
	}
	if got := send(6 << 20); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("6 MB import: %d", got)
	}
}

func TestPanicsBecome500(t *testing.T) {
	env := coretest.New(t)
	env.Public("GET /boom", func(http.ResponseWriter, *http.Request) { panic("boom") })
	w := env.Get(nil, "/boom")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "boom") {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
}

func TestAbandonedRequestIsNotAServerError(t *testing.T) {
	env := coretest.New(t)
	env.Public("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		env.ServerError(w, r, fmt.Errorf("query: %w", context.Canceled))
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := env.Serve(env.Request(nil, "GET", "/slow", nil).WithContext(ctx)).Code; got != 499 {
		t.Errorf("abandoned: %d", got)
	}
	// Cancelled for any other reason, it is still ours.
	if got := env.Get(nil, "/slow").Code; got != http.StatusInternalServerError {
		t.Errorf("still connected: %d", got)
	}
}

func TestClientIP(t *testing.T) {
	env := coretest.New(t)
	for _, c := range []struct{ remote, forwarded, want string }{
		{"10.0.1.5:44", "198.51.100.9, 203.0.113.4", "203.0.113.4"}, // the proxy's own entry, not the client's claim
		{"127.0.0.1:44", "", "127.0.0.1"},
		{"203.0.113.50:44", "1.2.3.4", "203.0.113.50"}, // no proxy: the header is ignored
		{"10.0.1.5:44", "junk", "10.0.1.5"},
	} {
		r := env.Request(nil, "GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		if got := env.ClientIP(r); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
}

// What a feature package does: parse pages, render them, flash and fragments.
func TestFeatureViews(t *testing.T) {
	env := coretest.New(t)
	files := fstest.MapFS{
		"t/_bit.html": {Data: []byte(`{{define "bit"}}<li>{{.}}</li>{{end}}`)},
		"t/a.html": {Data: []byte(`{{define "head"}}<script src="{{asset "f/a.js"}}" defer></script>{{end}}` +
			`{{define "content"}}<p>A {{.User.Name}} {{taskkey .Data.ID}} {{priority .Data.P}} {{status .Data.S}} {{template "priority" .Data.P}}{{template "bit" "x"}}</p>{{end}}`)},
		"t/b.html":    {Data: []byte(`{{define "content"}}<p>B page</p>{{end}}`)},
		"static/a.js": {Data: []byte(`// a`)},
	}
	type status string
	env.Static("f", fstest.MapFS{"a.js": files["static/a.js"]})
	views := env.Views(files, "t/*.html")
	env.Page("GET /a", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		views.Render(w, r, u, "a.html", core.Page{Title: "Alpha", Nav: "tasks", Data: map[string]any{"ID": int64(7), "P": 1, "S": status("doing")}})
	})
	env.Page("POST /a", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		env.Flash(w, "ok", "Saved <b>")
		http.Redirect(w, r, "/a", http.StatusSeeOther)
	})
	env.Public("GET /frag", func(w http.ResponseWriter, r *http.Request) { views.Fragment(w, r, "bit", "<i>") })

	body := env.Get(env.Member, "/a").Body.String()
	for _, want := range []string{
		"<title>Alpha · UpDesk</title>", "A Mira Member UP-7 P1 Urgent In Progress", `<span class="pill p1">P1 Urgent</span>`,
		"<li>x</li>", "/static/f/a.js?v=", `href="/tasks" aria-current="page"`, `action="/tasks/quick"`, "data-upadd",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `href="/team"`) || !strings.Contains(env.Get(env.Admin, "/a").Body.String(), `href="/team"`) {
		t.Error("the People page belongs to admins only")
	}
	if strings.Contains(body, "onclick=") || strings.Count(body, "<script") != strings.Count(body, "<script src=") {
		t.Error("only external scripts are allowed")
	}
	if got := env.Get(nil, "/frag").Body.String(); got != "<li>&lt;i&gt;</li>" {
		t.Errorf("fragment: %q", got)
	}

	posted := env.Post(env.Member, "/a", nil)
	r := env.Request(env.Member, "GET", "/a", nil)
	for _, c := range posted.Result().Cookies() {
		r.AddCookie(c)
	}
	w := env.Serve(r)
	if !strings.Contains(w.Body.String(), "Saved &lt;b&gt;") {
		t.Error("flash message missing")
	}
	if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].MaxAge >= 0 {
		t.Errorf("flash cookie not cleared: %v", cs)
	}
}

func TestStaticThemeAndPWA(t *testing.T) {
	env := coretest.New(t)
	for path, contentType := range map[string]string{
		"/static/core/app.css": "text/css", "/static/core/app.js": "text/javascript", "/static/core/icon-192.png": "image/png",
		"/static/core/icon-512.png": "image/png", "/static/core/logo.svg": "image/svg+xml",
		"/manifest.webmanifest": "application/manifest+json", "/sw.js": "text/javascript", "/healthz": "text/plain",
	} {
		w := env.Get(nil, path)
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), contentType) {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if strings.Contains(env.Get(nil, "/sw.js").Body.String(), "__VERSION__") {
		t.Error("service worker version not filled in")
	}
	if got := env.Get(nil, "/static/core/../layout.html").Code; got == http.StatusOK {
		t.Error("static escaped its directory")
	}

	w := env.Post(nil, "/theme", url.Values{"theme": {"dark"}, "next": {"//evil.example.com"}})
	cookies := w.Result().Cookies()
	if w.Header().Get("Location") != "/" || len(cookies) != 1 || cookies[0].Value != "dark" {
		t.Fatalf("theme: %q %v", w.Header().Get("Location"), cookies)
	}
	r := env.Request(nil, "GET", "/login", nil)
	r.AddCookie(cookies[0])
	if !strings.Contains(env.Serve(r).Body.String(), `data-theme="dark"`) {
		t.Error("theme cookie not applied")
	}
}

func TestFlashUndoCookieSizeGuard(t *testing.T) {
	env := coretest.New(t)
	env.Page("POST /oversized-next", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		env.FlashUndo(w, "UP-1 updated.", core.Undo{
			Task: 1, Field: "title", Value: "A", From: "B",
			Next: "/tasks?q=" + strings.Repeat("अ", 400),
		})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	env.Page("POST /oversized-value", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		env.FlashUndo(w, "UP-1 updated.", core.Undo{
			Task: 1, Field: "title", Value: strings.Repeat("अ", 500), From: "B", Next: "/tasks",
		})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	env.Page("GET /check", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		env.Views(fstest.MapFS{"p.html": {Data: []byte(`{{define "content"}}ok{{end}}`)}}, "p.html").Render(w, r, u, "p.html", core.Page{})
	})

	check := func(path string, wantUndo bool) {
		t.Helper()
		res := env.Post(env.Member, path, nil)
		cs := res.Result().Cookies()
		if len(cs) != 1 || len(cs[0].Name)+1+len(cs[0].Value) > 3800 {
			t.Fatalf("%s: cookie too large or missing: %v", path, cs)
		}
		r := env.Request(env.Member, "GET", "/check", nil)
		r.AddCookie(cs[0])
		body := env.Serve(r).Body.String()
		if !strings.Contains(body, "UP-1 updated.") {
			t.Errorf("%s: confirmation vanished: %s", path, body)
		}
		if hasUndo := strings.Contains(body, "<div data-undo "); hasUndo != wantUndo {
			t.Errorf("%s: hasUndo = %v, want %v", path, hasUndo, wantUndo)
		}
	}
	check("/oversized-next", true)
	check("/oversized-value", false)
}
