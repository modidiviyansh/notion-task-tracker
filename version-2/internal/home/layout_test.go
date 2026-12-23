package home

import (
	"net/http"
	"net/url"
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
		".shell.has-panel .next-grid { grid-template-columns: minmax(0, 1fr); }")
	exec(t, env, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at)
		VALUES (?, 'casual', '2026-12-22', '2026-12-24', 'approved', '2026-12-01T00:00:00Z')`, env.Other.ID)
	has(t, body(t, env.Get(env.Member, "/"), http.StatusOK), `class="grow truncate away-name"`)
}
