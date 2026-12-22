package core_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

// What was typed must survive a session that ended while it was being typed.
func TestPostWithoutASessionKeepsTheText(t *testing.T) {
	env := coretest.New(t)
	wrote := 0
	handler := func(w http.ResponseWriter, r *http.Request, u *core.User) { wrote++ }
	env.Page("POST /note/{id}", handler)
	env.Page("POST /oauth/authorize", handler)

	post := func(path, kind, body string) (int, string, string) {
		r := env.Request(nil, http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", kind)
		r.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8") // a browser sending a form
		res := env.Serve(r)
		return res.Code, res.Header().Get("Location"), res.Body.String()
	}
	const urlencoded = "application/x-www-form-urlencoded"
	form := url.Values{"body": {"\nFirst line\r\n</textarea><b>second"}, "title": {"Plan for the fair"}, "version": {"3"},
		"who": {"7", "9"}}

	code, _, page := post("/note/1?from=list", urlencoded, form.Encode())
	for _, want := range []string{"Nothing was saved", `action="/note/1?from=list"`, `href="/login"`, `target="_blank"`,
		"\n\nFirst line", "&lt;/textarea&gt;&lt;b&gt;second", "Plan for the fair", `name="version" value="3"`,
		`name="who" value="7"`, `name="who" value="9"`} {
		if !strings.Contains(page, want) {
			t.Errorf("urlencoded: no %q", want)
		}
	}
	if code != http.StatusUnauthorized || strings.Contains(page, "<b>second") || strings.Contains(page, "multipart") {
		t.Errorf("urlencoded: %d %s", code, page)
	}

	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	m.WriteField("body", "A long document, typed for an hour")
	m.Close()
	code, _, page = post("/note/1", m.FormDataContentType(), body.String())
	if code != http.StatusUnauthorized || !strings.Contains(page, "typed for an hour") || !strings.Contains(page, `enctype="multipart/form-data"`) {
		t.Errorf("multipart: %d %s", code, page)
	}

	// Nothing typed, too much to show, or a consent: sign in as before.
	many := url.Values{}
	for i := range 101 {
		many.Set("f"+strings.Repeat("x", i), "1")
	}
	for name, c := range map[string]struct{ path, body string }{
		"empty":    {"/note/1", ""},
		"too big":  {"/note/1", "body=" + strings.Repeat("a", 1<<20)},
		"too many": {"/note/1", many.Encode()},
		"consent":  {"/oauth/authorize", "decision=allow"},
	} {
		if code, to, _ := post(c.path, urlencoded, c.body); code != http.StatusSeeOther || to != "/login" {
			t.Errorf("%s: %d %q", name, code, to)
		}
	}
	// A script's request (not a page) is still redirected.
	if res := env.Post(nil, "/note/1", form); res.Code != http.StatusSeeOther {
		t.Errorf("script: %d", res.Code)
	}
	if wrote != 0 {
		t.Fatalf("the handler ran %d times", wrote)
	}
}
