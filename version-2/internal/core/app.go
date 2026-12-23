package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Roles.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// User is the signed-in (or acting) person.
type User struct {
	ID        int64
	Email     string
	Name      string
	Role      string
	Active    bool
	IsManager bool // a team manager; always false for an admin
}

// IsAdmin reports whether the person is an admin.
func (u *User) IsAdmin() bool { return u != nil && u.Role == RoleAdmin }

// IsLead reports whether the person leads the team: an admin or a team manager.
// A lead sees every task.
func (u *User) IsLead() bool { return u.IsAdmin() || u != nil && u.IsManager }

// Decides returns an SQL condition, true for the rows of the users table, known
// in the query as alias, whose hours and leave u may approve or send back:
// everyone for an admin; for a team manager, members only, so never their own,
// another manager's or an admin's. It reads who u is from the database, so a
// write that checks it inside its transaction cannot race a change of role.
// Like store.Visible it returns the arguments for its placeholders.
func Decides(u *User, alias string) (string, []any) {
	if u == nil {
		return "0", nil
	}
	cond := `EXISTS (SELECT 1 FROM users vis_me WHERE vis_me.id = ? AND vis_me.active = 1 AND (vis_me.role = 'admin'
		OR vis_me.is_manager = 1 AND A.role = 'member' AND A.is_manager = 0 AND A.id <> vis_me.id))`
	return strings.ReplaceAll(cond, "A.", alias+"."), []any{u.ID}
}

// PageFunc handles a request from a signed-in person.
type PageFunc func(w http.ResponseWriter, r *http.Request, u *User)

// CommandFunc is a command-line subcommand; args are what follows its name.
type CommandFunc func(ctx context.Context, args []string) error

// App is what every feature package receives.
type App struct {
	Config Config
	DB     *sql.DB // writer: one connection, immediate transactions
	RDB    *sql.DB // readers: four connections, read-only
	Mux    *http.ServeMux
	IST    *time.Location
	Now    func() time.Time // overridable in tests; never call time.Now directly
	Log    *slog.Logger

	// Deliver sends one email and PostChat one Chat message. Tests replace them.
	Deliver  func(ctx context.Context, m Mail) error
	PostChat func(ctx context.Context, text string) error

	limits     limiter
	ui         *Views // core's own pages
	assets     map[string]string
	commands   map[string]CommandFunc
	background []func(context.Context)
	sends      sync.WaitGroup
}

// New opens (and if needed creates) the database, runs migrations, makes sure
// the configured admins exist and registers core's routes.
func New(cfg Config) (*App, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	a := &App{
		Config:   cfg,
		Mux:      http.NewServeMux(),
		IST:      ist,
		Now:      time.Now,
		Log:      slog.Default(),
		assets:   map[string]string{},
		commands: map[string]CommandFunc{},
	}
	a.Deliver = a.resendDeliver
	a.PostChat = a.postWebhook

	var err error
	if a.DB, err = openDB(a.dbPath(), false, 1); err != nil {
		return nil, err
	}
	ctx := context.Background()
	// Starting beside an old container, wait out its long writes rather than
	// giving up. The writer pool is one connection, so this setting stays on it.
	if _, err := a.DB.Exec("PRAGMA busy_timeout = 60000"); err != nil {
		a.DB.Close()
		return nil, err
	}
	if err := migrate(ctx, a.DB); err != nil {
		a.DB.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if a.RDB, err = openDB(a.dbPath(), true, 4); err != nil {
		a.DB.Close()
		return nil, err
	}
	if err := a.bootstrapAdmins(ctx); err != nil {
		a.Close()
		return nil, fmt.Errorf("admins: %w", err)
	}
	if _, err := a.DB.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		a.Close()
		return nil, err
	}
	a.registerCore()
	return a, nil
}

func (a *App) dbPath() string { return filepath.Join(a.Config.DataDir, "updesk.db") }

// Flush waits for emails and Chat messages still being sent.
func (a *App) Flush() { a.sends.Wait() }

// Close waits for pending sends and closes the database.
func (a *App) Close() error {
	a.Flush()
	var errs []error
	if a.RDB != nil {
		errs = append(errs, a.RDB.Close())
	}
	errs = append(errs, a.DB.Close())
	return errors.Join(errs...)
}

// Page registers a route that needs sign-in. Form bodies are already parsed
// (r.PostForm, r.MultipartForm) when h runs. Use a method in the pattern
// ("GET /tasks/{id}").
func (a *App) Page(pattern string, h PageFunc) { a.page(pattern, nil, h) }

// AdminPage is Page for admins only; members get "forbidden".
func (a *App) AdminPage(pattern string, h PageFunc) { a.page(pattern, (*User).IsAdmin, h) }

// LeadPage is Page for admins and team managers only.
func (a *App) LeadPage(pattern string, h PageFunc) { a.page(pattern, (*User).IsLead, h) }

// page registers a route; allowed, when set, says who may use it.
func (a *App) page(pattern string, allowed func(*User) bool, h PageFunc) {
	a.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		u, err := a.session(r)
		if err != nil {
			a.ServerError(w, r, err)
			return
		}
		if u == nil {
			a.signedOut(w, r)
			return
		}
		if allowed != nil && !allowed(u) {
			a.Forbidden(w, r, u)
			return
		}
		if err := parseForm(r); err != nil {
			var big *http.MaxBytesError
			if errors.As(err, &big) {
				a.Fail(w, r, u, http.StatusRequestEntityTooLarge, "That is too large to send.")
			} else {
				a.BadRequest(w, r, u, "That form could not be read.")
			}
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				r.MultipartForm.RemoveAll()
			}
		}()
		h(w, r, u)
	})
}

// parseForm reads form bodies up front so that a truncated (too large) form is
// an error and not a silently shorter one.
func parseForm(r *http.Request) error {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	ct := strings.ToLower(r.Header.Get("Content-Type")) // media types ignore case
	switch {
	case strings.HasPrefix(ct, "application/x-www-form-urlencoded"):
		return r.ParseForm()
	case strings.HasPrefix(ct, "multipart/form-data"):
		return r.ParseMultipartForm(1 << 20)
	}
	return nil
}

// Public registers a route with no sign-in check. It must check its own input.
func (a *App) Public(pattern string, h http.HandlerFunc) { a.Mux.HandleFunc(pattern, h) }

// Background adds a long-running task (the scheduler). It starts when the server
// starts, never in tests or other commands, and must return when ctx ends.
func (a *App) Background(fn func(ctx context.Context)) {
	a.background = append(a.background, fn)
}

// RegisterCommand provides a subcommand such as "import" or "seed-demo".
func (a *App) RegisterCommand(name string, fn CommandFunc) { a.commands[name] = fn }

// Run dispatches the command line: nothing or "serve", "backup", or a
// registered command.
func (a *App) Run(ctx context.Context, args []string) error {
	name, rest := "serve", []string(nil)
	if len(args) > 0 {
		name, rest = args[0], args[1:]
	}
	switch name {
	case "serve":
		return a.Serve(ctx)
	case "backup":
		path, err := a.Backup(ctx)
		if err == nil {
			fmt.Println(path)
		}
		return err
	}
	if fn, ok := a.commands[name]; ok {
		return fn(ctx, rest)
	}
	known := []string{"serve", "backup"}
	for n := range a.commands {
		known = append(known, n)
	}
	sort.Strings(known)
	return fmt.Errorf("unknown command %q (available: %s)", name, strings.Join(known, ", "))
}

// Serve listens on the configured port until ctx ends, then shuts down.
func (a *App) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", ":"+a.Config.Port)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           a.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(a.Log.Handler(), slog.LevelWarn),
	}
	bg, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	for _, fn := range a.background {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					a.Log.Error("background task stopped", "panic", p)
				}
			}()
			fn(bg)
		}()
	}
	if !a.Config.Dev && a.Config.ResendAPIKey == "" {
		a.Log.Warn("RESEND_API_KEY is not set: nobody can be sent a sign-in code")
	}
	a.Log.Info("UpDesk is up", "addr", ln.Addr().String(), "base", a.Config.BaseURL, "dev", a.Config.Dev)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	select {
	case err = <-failed:
	case <-ctx.Done():
		a.Log.Info("shutting down")
		deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = srv.Shutdown(deadline)
	}
	stop()
	wg.Wait()
	a.Flush()
	return err
}
