package home

import (
	"net/http"
	"net/url"
	osexec "os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// A refused edit shows the row again with what was typed, and saves nothing.
func TestRefusedLinkEditKeepsTheText(t *testing.T) {
	env := setup(t)
	var id int64
	if err := env.RDB.QueryRow(`SELECT id FROM app_links WHERE name = 'uLib'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	bad := url.Values{"name": {"Library desk"}, "url": {"ftp://files.example.com"}, "description": {"Books and more"}}
	page := body(t, env.Post(env.Admin, "/links/"+strconv.FormatInt(id, 10), bad), http.StatusBadRequest)
	has(t, page, "must be a full web address", `value="Library desk"`, `value="ftp://files.example.com"`, `value="Books and more"`)
	if strings.Count(page, "Library desk") != 1 {
		t.Error("unsaved text shows outside its form")
	}
	body(t, env.Post(env.Admin, "/links/99999", bad), http.StatusNotFound)
}

// Rules that keep these pages readable on a phone and in both themes.
func TestStyles(t *testing.T) {
	env := setup(t)
	css := body(t, env.Get(nil, "/static/home/home.css"), http.StatusOK)
	has(t, css,
		".notice.is-expired { border-style: dashed; }", // fading the card made its grey text too faint
		".link-row .form-row { margin: 0; flex-basis: 260px; }",
		".list-row .away-name { flex: 1 1 120px; }",
		"body.has-panel .lanes",
		"@media (max-width: 860px)",
		".lanes {\n    grid-template-columns: minmax(0, 1fr);",
		":root[data-theme=\"dark\"] .needs-summary")
	// Never hard-code hex colors in home.css: always use app.css tokens.
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}`).FindString(css); m != "" {
		t.Errorf("home.css has hard-coded color %q; use CSS tokens instead", m)
	}
	exec(t, env, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at)
		VALUES (?, 'casual', '2026-12-22', '2026-12-24', 'approved', '2026-12-01T00:00:00Z')`, env.Other.ID)
	has(t, body(t, env.Get(env.Member, "/"), http.StatusOK), `class="grow truncate away-name"`)
}

// home.js drag-and-drop and popover Escape handling, run against a pretend page.
func TestHomeScript(t *testing.T) {
	node, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := osexec.Command(node, "testdata/home_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
