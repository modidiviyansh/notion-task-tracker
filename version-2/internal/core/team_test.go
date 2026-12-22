package core_test

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func id(u *core.User) string { return strconv.FormatInt(u.ID, 10) }

func TestMembersCannotUseUpTeam(t *testing.T) {
	env := coretest.New(t)
	for _, path := range []string{"/team/people", "/team/people/" + id(env.Admin), "/team/people/" + id(env.Other) + "/deactivate",
		"/team/people/" + id(env.Other) + "/activate", "/team/projects", "/team/projects/1", "/team/projects/1/archive"} {
		if got := env.Post(env.Member, path, url.Values{"name": {"x"}, "email": {"x@example.com"}, "role": {"admin"}}).Code; got != http.StatusForbidden {
			t.Errorf("member POST %s: %d", path, got)
		}
	}
	if n := count(t, env, `SELECT count(*) FROM users`) + count(t, env, `SELECT count(*) FROM projects`); n != 3 {
		t.Fatalf("something changed: %d", n)
	}
}

func TestAddEditAndDeactivatePeople(t *testing.T) {
	env := coretest.New(t)
	add := url.Values{"name": {" Priya  Test "}, "email": {"Priya@Example.com"}, "role": {"member"}}
	env.Post(env.Admin, "/team/people", add)
	env.Post(env.Admin, "/team/people", add) // duplicate
	env.Post(env.Admin, "/team/people", url.Values{"name": {"N"}, "email": {"not-an-address"}, "role": {"member"}})
	env.Post(env.Admin, "/team/people", url.Values{"name": {"N"}, "email": {"n@example.com"}, "role": {"owner"}})
	if n := count(t, env, `SELECT count(*) FROM users`); n != 4 {
		t.Fatalf("users: %d", n)
	}
	if n := count(t, env, `SELECT count(*) FROM users WHERE name = 'Priya Test' AND email = 'priya@example.com'`); n != 1 {
		t.Fatal("name and address not tidied")
	}

	// Deactivating ends the session, the Claude grant and its tokens.
	m := env.Member.ID
	session := env.Request(env.Member, "GET", "/team", nil)
	for _, q := range []string{
		`INSERT INTO oauth_grants (id, user_id, client_id, client_name, created_at) VALUES (1, ?, 'c', 'Claude', '2026-01-01T00:00:00Z')`,
		`INSERT INTO oauth_tokens (token_hash, kind, grant_id, resource, expires_at) SELECT 'h', 'access', id, 'r', '2099-01-01T00:00:00Z' FROM oauth_grants WHERE user_id = ?`,
		`INSERT INTO oauth_codes (code_hash, client_id, user_id, redirect_uri, challenge, resource, expires_at) VALUES ('k', 'c', ?, 'u', 'ch', 'r', '2099-01-01T00:00:00Z')`,
	} {
		if _, err := env.DB.Exec(q, m); err != nil {
			t.Fatal(err)
		}
	}
	env.Post(env.Admin, "/team/people/"+id(env.Member)+"/deactivate", nil)
	for _, q := range []string{
		`SELECT count(*) FROM users WHERE active = 1 AND id = ?`,
		`SELECT count(*) FROM sessions WHERE user_id = ?`,
		`SELECT count(*) FROM oauth_grants WHERE user_id = ? AND revoked_at IS NULL`,
		`SELECT count(*) FROM oauth_tokens t JOIN oauth_grants g ON g.id = t.grant_id WHERE g.user_id = ?`,
		`SELECT count(*) FROM oauth_codes WHERE user_id = ?`,
	} {
		if n := count(t, env, q, m); n != 0 {
			t.Errorf("still %d: %s", n, q)
		}
	}
	if got := env.Serve(session).Code; got != http.StatusSeeOther {
		t.Errorf("old session: %d", got)
	}
	env.Post(env.Admin, "/team/people/"+id(env.Member)+"/activate", nil)
	if n := count(t, env, `SELECT count(*) FROM users WHERE active = 1 AND id = ?`, m); n != 1 {
		t.Error("not reactivated")
	}
	if n := count(t, env, `SELECT count(*) FROM oauth_grants WHERE user_id = ? AND revoked_at IS NULL`, m); n != 0 {
		t.Error("reactivation must not revive Claude access")
	}

	// A changed address ends access too.
	before := env.Request(env.Other, "GET", "/team", nil)
	env.Post(env.Admin, "/team/people/"+id(env.Other), url.Values{"name": {"Omar"}, "email": {"omar.new@example.com"}, "role": {"member"}})
	if got := env.Serve(before).Code; got != http.StatusSeeOther {
		t.Errorf("session after email change: %d", got)
	}
	if got := env.Get(env.Admin, "/team/people/999").Code; got != http.StatusNotFound {
		t.Errorf("unknown person: %d", got)
	}
}

func TestAdminsCannotLockThemselvesOut(t *testing.T) {
	env := coretest.New(t)
	second := env.AddUser("Sam Second", "sam@example.com", core.RoleAdmin)
	for _, who := range []*core.User{env.Admin, second} {
		env.Post(second, "/team/people/"+id(who)+"/deactivate", nil) // self, and the configured admin
		env.Post(second, "/team/people/"+id(who), url.Values{"name": {"Changed"}, "email": {who.Email}, "role": {"member"}})
	}
	env.Post(second, "/team/people/"+id(env.Admin), url.Values{"name": {"A"}, "email": {"else@example.com"}, "role": {"admin"}})
	if n := count(t, env, `SELECT count(*) FROM users WHERE role = 'admin' AND active = 1 AND email IN ('admin@example.com','sam@example.com')`); n != 2 {
		t.Fatalf("active admins: %d", n)
	}
}

func TestConfiguredAdminsAreRestoredAtStart(t *testing.T) {
	cfg := core.Config{BaseURL: coretest.BaseURL, DataDir: t.TempDir(), Port: "0", AdminEmails: []string{"jo.boss@example.com"}}
	app, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec(`UPDATE users SET role = 'member', active = 0`); err != nil {
		t.Fatal(err)
	}
	app.Close()
	app, err = core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var name, role string
	var active bool
	if err := app.RDB.QueryRow(`SELECT name, role, active FROM users`).Scan(&name, &role, &active); err != nil {
		t.Fatal(err)
	}
	if name != "Jo Boss" || role != "admin" || !active {
		t.Fatal(name, role, active)
	}
}

func TestProjects(t *testing.T) {
	env := coretest.New(t)
	env.Post(env.Admin, "/team/projects", url.Values{"name": {"Admissions 2027"}})
	env.Post(env.Admin, "/team/projects", url.Values{"name": {"admissions-2027"}}) // same #slug
	env.Post(env.Admin, "/team/projects", url.Values{"name": {"!!!"}})
	if n := count(t, env, `SELECT count(*) FROM projects`); n != 1 {
		t.Fatalf("projects: %d", n)
	}
	env.Post(env.Admin, "/team/projects/1", url.Values{"name": {"Web Site"}})
	env.Post(env.Admin, "/team/projects/1/archive", url.Values{"archived": {"1"}})
	if n := count(t, env, `SELECT count(*) FROM projects WHERE slug = 'web-site' AND archived = 1`); n != 1 {
		t.Fatal("rename or archive did not happen")
	}
	if got := env.Post(env.Admin, "/team/projects/9", url.Values{"name": {"x"}}).Code; got != http.StatusNotFound {
		t.Errorf("unknown project: %d", got)
	}
}
