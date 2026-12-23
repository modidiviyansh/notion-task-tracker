// Package store reads and writes tasks, projects and comments. It is the only
// place that decides which tasks a person may see:
//
//   - an admin or a team manager sees everything;
//   - a member sees a task they created or are assigned to, or whose parent they
//     created or are assigned to.
//
// Every method that takes a *core.User applies that rule and answers
// ErrNotFound for anything else, exactly as for something that does not exist.
// The user must come from a session or token (Active true); a nil or inactive
// user sees and changes nothing. Other packages that query task data join on
// Visible.
//
// Reads use the reader pool and writes open their own transaction, so never call
// a Store method from inside app.Tx (CanSee is the exception: give it the tx).
package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"

	"updesk/internal/core"
)

var (
	// ErrNotFound is "no such thing, or not yours to see".
	ErrNotFound = errors.New("not found")
	// ErrForbidden is an admin-only action tried by someone else.
	ErrForbidden = errors.New("only an admin can do that")
	// ErrHasHours means a task (or one of its subtasks) cannot be deleted
	// because hours are logged on it.
	ErrHasHours = errors.New("hours are logged on this task, so it cannot be deleted; archive it instead")
)

// InputError is a mistake in what was asked, worded for the person who asked.
// Show it (errors.As) with status 400; every other error except the ones above
// is a server error.
type InputError string

func (e InputError) Error() string { return string(e) }

// Store gives access to the data of one app.
type Store struct{ app *core.App }

// New makes a Store. It holds no state of its own.
func New(app *core.App) *Store { return &Store{app} }

// Querier is *sql.DB or *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// System is the reader for scheduled jobs, which act for nobody: it sees every
// task. It cannot write. Never use it to answer a request.
func System() *core.User { return &core.User{Name: "UpDesk", Role: core.RoleAdmin, Active: true} }

// signedIn reports whether u may look at anything.
func signedIn(u *core.User) bool { return u != nil && u.Active }

// writer reports whether u may change anything: a real, active person.
func writer(u *core.User) bool { return signedIn(u) && u.ID > 0 }

// Visible returns an SQL condition that is true for exactly the rows of the
// tasks table, known in the query as alias, that u may see, with the arguments
// for its placeholders:
//
//	vis, args := store.Visible(u, "t")
//	db.Query(`SELECT ... FROM tasks t WHERE `+vis+` AND t.status <> ?`, append(args, "done")...)
//
// Arguments are positional: place them where the condition sits in the query.
// alias is SQL written by the programmer, never input, and must not start with
// "vis_".
func Visible(u *core.User, alias string) (string, []any) {
	switch {
	case !signedIn(u):
		return "0", nil
	case u.IsLead():
		return "1", nil
	}
	cond := `(A.created_by = ?
		OR EXISTS (SELECT 1 FROM task_assignees vis_a WHERE vis_a.task_id = A.id AND vis_a.user_id = ?)
		OR EXISTS (SELECT 1 FROM tasks vis_p WHERE vis_p.id = A.parent_id AND (vis_p.created_by = ?
			OR EXISTS (SELECT 1 FROM task_assignees vis_pa WHERE vis_pa.task_id = vis_p.id AND vis_pa.user_id = ?))))`
	return strings.ReplaceAll(cond, "A.", alias+"."), []any{u.ID, u.ID, u.ID, u.ID}
}

// CanSee reports whether task id exists and u may see it. q is app.RDB, or the
// transaction that is about to write something about the task.
func CanSee(ctx context.Context, q Querier, u *core.User, id int64) (bool, error) {
	vis, args := Visible(u, "t")
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM tasks t WHERE t.id = ? AND `+vis,
		append([]any{id}, args...)...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// SeesUnassigned reports whether u would still see task id without being one of
// its assignees.
func (s *Store) SeesUnassigned(ctx context.Context, u *core.User, id int64) (bool, error) {
	if u.IsLead() {
		return true, nil
	}
	var n int
	err := s.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM tasks t LEFT JOIN tasks p ON p.id = t.parent_id
		WHERE t.id = ? AND (t.created_by = ? OR p.created_by = ?
			OR EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = p.id AND a.user_id = ?))`,
		id, u.ID, u.ID, u.ID).Scan(&n)
	return n > 0, err
}

// cleanLine makes one tidy line of a title or name.
func cleanLine(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cleanText tidies a description or comment.
func cleanText(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// marks is "?,?,?" and the ids as arguments; ids must not be empty.
func marks(ids []int64) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.Repeat(",?", len(ids))[1:], args
}

// collect runs a query and scans every row.
func collect[T any](ctx context.Context, q Querier, scan func(*sql.Rows, *T) error, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanID(r *sql.Rows, id *int64) error { return r.Scan(id) }
