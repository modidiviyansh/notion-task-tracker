// Package coretest gives feature tests a real App on a throw-away database.
//
//	env := coretest.New(t)
//	tasks.Register(env.App)          // register only your own package
//	res := env.Get(env.Member, "/tasks")
package coretest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"updesk/internal/core"
)

// BaseURL is the address the test app believes it is served from.
const BaseURL = "https://updesk.example.com"

// Env is a test application with one admin and two members. Emails and Chat
// messages are recorded, never sent.
type Env struct {
	*core.App
	Admin, Member, Other *core.User

	t     testing.TB
	mu    sync.Mutex
	mails []core.Mail
	chats []string
}

// New makes an Env that is cleaned up with the test.
func New(t testing.TB) *Env {
	t.Helper()
	app, err := core.New(core.Config{
		BaseURL:     BaseURL,
		AdminEmails: []string{"admin@example.com"},
		DataDir:     t.TempDir(),
		Port:        "0",
	})
	if err != nil {
		t.Fatalf("coretest: %v", err)
	}
	t.Cleanup(func() { app.Close() })
	app.Log = slog.New(slog.DiscardHandler)
	e := &Env{App: app, t: t}
	app.Deliver = func(_ context.Context, m core.Mail) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.mails = append(e.mails, m)
		return nil
	}
	app.PostChat = func(_ context.Context, text string) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.chats = append(e.chats, text)
		return nil
	}
	if _, err := app.DB.Exec(`UPDATE users SET name = 'Asha Admin' WHERE email = 'admin@example.com'`); err != nil {
		t.Fatalf("coretest: %v", err)
	}
	e.Admin = e.lookup("admin@example.com")
	e.Member = e.AddUser("Mira Member", "mira@example.com", core.RoleMember)
	e.Other = e.AddUser("Omar Other", "omar@example.com", core.RoleMember)
	return e
}

// AddUser inserts an active person.
func (e *Env) AddUser(name, email, role string) *core.User {
	e.t.Helper()
	if _, err := e.DB.Exec(`INSERT INTO users (email, name, role, active, created_at) VALUES (?,?,?,1,?)`,
		email, name, role, core.Stamp(e.Now())); err != nil {
		e.t.Fatalf("coretest: add user: %v", err)
	}
	return e.lookup(email)
}

func (e *Env) lookup(email string) *core.User {
	e.t.Helper()
	u := &core.User{}
	if err := e.RDB.QueryRow(`SELECT id, email, name, role, active, is_manager FROM users WHERE email = ?`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager); err != nil {
		e.t.Fatalf("coretest: user %s: %v", email, err)
	}
	return u
}

// AddManager inserts an active team manager.
func (e *Env) AddManager(name, email string) *core.User {
	e.t.Helper()
	e.AddUser(name, email, core.RoleMember)
	if _, err := e.DB.Exec(`UPDATE users SET is_manager = 1 WHERE email = ?`, email); err != nil {
		e.t.Fatalf("coretest: add manager: %v", err)
	}
	return e.lookup(email)
}

// AddProject inserts a project and returns its id.
func (e *Env) AddProject(name string) int64 {
	e.t.Helper()
	res, err := e.DB.Exec(`INSERT INTO projects (name, slug, created_at) VALUES (?,?,?)`,
		name, core.Slug(name), core.Stamp(e.Now()))
	if err != nil {
		e.t.Fatalf("coretest: add project: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		e.t.Fatalf("coretest: add project: %v", err)
	}
	return id
}

// SetNow freezes the app's clock.
func (e *Env) SetNow(t time.Time) { e.Now = func() time.Time { return t } }

// Request builds a same-origin request, with a fresh real session cookie when u
// is not nil. Set Content-Type yourself when there is a body.
func (e *Env) Request(u *core.User, method, path string, body io.Reader) *http.Request {
	e.t.Helper()
	r := httptest.NewRequest(method, BaseURL+path, body)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", BaseURL)
	if u != nil {
		c, err := e.StartSession(context.Background(), u.ID)
		if err != nil {
			e.t.Fatalf("coretest: session: %v", err)
		}
		r.AddCookie(c)
	}
	return r
}

// Serve runs a request through the whole handler, middleware included.
func (e *Env) Serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.Handler().ServeHTTP(w, r)
	return w
}

// Get fetches path as u (nil for signed out).
func (e *Env) Get(u *core.User, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.Serve(e.Request(u, http.MethodGet, path, nil))
}

// Post submits a form to path as u.
func (e *Env) Post(u *core.User, path string, form url.Values) *httptest.ResponseRecorder {
	e.t.Helper()
	r := e.Request(u, http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.Serve(r)
}

// Mails waits for pending sends and returns every email so far.
func (e *Env) Mails() []core.Mail {
	e.Flush()
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.mails)
}

// Chats waits for pending sends and returns every Chat message so far.
func (e *Env) Chats() []string {
	e.Flush()
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.chats)
}

// Finish marks a task done as it was before hours were required, so a test can
// start from a finished task without logging time that would show in totals.
func (e *Env) Finish(task int64) {
	e.t.Helper()
	at := core.Stamp(e.Now())
	if _, err := e.DB.Exec(`UPDATE tasks SET status = 'done', completed_at = ? WHERE id = ?`, at, task); err != nil {
		e.t.Fatalf("coretest: finish: %v", err)
	}
}

// LogHour puts one hour, today, on a task for u.
func (e *Env) LogHour(u *core.User, task int64) {
	e.t.Helper()
	if _, err := e.DB.Exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
		VALUES (?,?,?,60,'worked on it',?)`, u.ID, task, e.Today(), core.Stamp(e.Now())); err != nil {
		e.t.Fatalf("coretest: log hour: %v", err)
	}
}
