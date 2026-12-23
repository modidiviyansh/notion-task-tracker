package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"

	"updesk/internal/core"
)

const userCols = `id, email, name, role, active, is_manager`

// ActiveUsers lists the team by name, for assignee pickers. Show members names
// only.
func (s *Store) ActiveUsers(ctx context.Context) ([]core.User, error) {
	return collect(ctx, s.app.RDB, func(r *sql.Rows, u *core.User) error {
		return r.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager)
	}, `SELECT `+userCols+` FROM users WHERE active = 1 ORDER BY name COLLATE NOCASE, id LIMIT 500`)
}

// UserByID finds a person, active or not.
func (s *Store) UserByID(ctx context.Context, id int64) (core.User, error) {
	var u core.User
	err := s.app.RDB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// UserByName resolves what was typed after "@" (or a name from Claude) to one
// active person: their full name, else their first name, else the start of their
// name, ignoring case, spaces and punctuation. It never guesses between two people:
// that is an InputError. No match is ErrNotFound.
func (s *Store) UserByName(ctx context.Context, name string) (core.User, error) {
	users, err := s.ActiveUsers(ctx)
	if err != nil {
		return core.User{}, err
	}
	return matchUser(users, name)
}

func matchUser(users []core.User, name string) (core.User, error) {
	want := nameKey(name)
	if want == "" {
		return core.User{}, ErrNotFound
	}
	matchers := []func(u core.User) bool{
		func(u core.User) bool { return nameKey(u.Name) == want },
		func(u core.User) bool {
			first := strings.Fields(u.Name)
			return len(first) > 0 && nameKey(first[0]) == want
		},
		func(u core.User) bool { return strings.HasPrefix(nameKey(u.Name), want) },
	}
	for _, match := range matchers {
		found := slices.DeleteFunc(slices.Clone(users), func(u core.User) bool { return !match(u) })
		switch len(found) {
		case 0:
		case 1:
			return found[0], nil
		default:
			return core.User{}, InputError("More than one person matches \"" + cleanLine(name) + "\". Use their full name.")
		}
	}
	return core.User{}, ErrNotFound
}

func nameKey(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// Project is a group of tasks. Everyone sees the list; admins change it in
// UpTeam (core).
type Project struct {
	ID         int64
	Name, Slug string
	Archived   bool
}

func scanProject(r *sql.Rows, p *Project) error { return r.Scan(&p.ID, &p.Name, &p.Slug, &p.Archived) }

const projectCols = `id, name, slug, archived`

// Projects lists projects by name, archived ones (if asked for) last.
func (s *Store) Projects(ctx context.Context, includeArchived bool) ([]Project, error) {
	return collect(ctx, s.app.RDB, scanProject, `SELECT `+projectCols+` FROM projects
		WHERE archived = 0 OR ? ORDER BY archived, name COLLATE NOCASE LIMIT 200`, includeArchived)
}

func (s *Store) project(ctx context.Context, where string, arg any) (Project, error) {
	var p Project
	err := s.app.RDB.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE `+where, arg).
		Scan(&p.ID, &p.Name, &p.Slug, &p.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ProjectByID finds one project.
func (s *Store) ProjectByID(ctx context.Context, id int64) (Project, error) {
	return s.project(ctx, `id = ?`, id)
}

// ProjectBySlug resolves "#slug". A project's name works too ("School Site"
// finds "school-site").
func (s *Store) ProjectBySlug(ctx context.Context, slug string) (Project, error) {
	return s.project(ctx, `slug = ?`, core.Slug(slug))
}

func changedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
