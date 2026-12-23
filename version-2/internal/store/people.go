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
	ID          int64
	Name, Slug  string
	Description string
	TargetDate  string // "YYYY-MM-DD" or ""
	Archived    bool
}

func scanProject(r *sql.Rows, p *Project) error {
	return r.Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.TargetDate, &p.Archived)
}

const projectCols = `id, name, slug, description, COALESCE(target_date,''), archived`

// Projects lists projects by name, archived ones (if asked for) last.
func (s *Store) Projects(ctx context.Context, includeArchived bool) ([]Project, error) {
	return collect(ctx, s.app.RDB, scanProject, `SELECT `+projectCols+` FROM projects
		WHERE archived = 0 OR ? ORDER BY archived, name COLLATE NOCASE LIMIT 200`, includeArchived)
}

func (s *Store) project(ctx context.Context, where string, arg any) (Project, error) {
	var p Project
	err := s.app.RDB.QueryRowContext(ctx, `SELECT `+projectCols+` FROM projects WHERE `+where, arg).
		Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.TargetDate, &p.Archived)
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

// DocRef is a document that mentions one or more visible tasks.
type DocRef struct {
	ID    int64
	Title string
}

// ProjectSummary holds one viewer's view of a project: its details, visible
// tasks, counts by status, logged minutes on those tasks, and documents that
// mention them.
type ProjectSummary struct {
	Project  Project
	Tasks    []Task
	ByStatus map[string]int
	Total    int
	Minutes  int
	Docs     []DocRef
	Late     int // open tasks past their date, counted over all of them
}

// ProjectSummary returns one person's summary of project id, or ErrNotFound.
func (s *Store) ProjectSummary(ctx context.Context, u *core.User, id int64) (ProjectSummary, error) {
	if !signedIn(u) {
		return ProjectSummary{}, ErrNotFound
	}
	proj, err := s.ProjectByID(ctx, id)
	if err != nil {
		return ProjectSummary{}, err
	}
	out := ProjectSummary{
		Project:  proj,
		ByStatus: make(map[string]int, len(core.Statuses)),
	}
	for _, st := range core.Statuses {
		out.ByStatus[st] = 0
	}

	vis, visArgs := Visible(u, "t")
	args := append([]any{id}, visArgs...)

	rows, err := s.app.RDB.QueryContext(ctx, `SELECT t.status, count(*) FROM tasks t
		WHERE t.project_id = ? AND `+vis+` GROUP BY t.status`, args...)
	if err != nil {
		return ProjectSummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return ProjectSummary{}, err
		}
		out.ByStatus[status] = n
		out.Total += n
	}
	if err := rows.Err(); err != nil {
		return ProjectSummary{}, err
	}
	rows.Close()

	ids, err := collect(ctx, s.app.RDB, scanID, `SELECT t.id FROM tasks t
		WHERE t.project_id = ? AND t.status NOT IN ('done','archived') AND `+vis+`
		ORDER BY t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id
		LIMIT 500`, args...)
	if err != nil {
		return ProjectSummary{}, err
	}
	done, err := collect(ctx, s.app.RDB, scanID, `SELECT t.id FROM tasks t
		WHERE t.project_id = ? AND t.status = 'done' AND `+vis+`
		ORDER BY t.completed_at DESC, t.id DESC LIMIT 50`, args...)
	if err != nil {
		return ProjectSummary{}, err
	}
	ids = append(ids, done...)
	if err := s.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM tasks t
		WHERE t.project_id = ? AND t.status NOT IN ('done','archived') AND t.due_date < ? AND `+vis,
		append([]any{id, s.app.Today()}, visArgs...)...).Scan(&out.Late); err != nil {
		return ProjectSummary{}, err
	}
	if out.Tasks, err = s.load(ctx, u, ids, false); err != nil {
		return ProjectSummary{}, err
	}

	minQuery := `SELECT COALESCE(sum(e.minutes),0) FROM time_entries e
		JOIN tasks t ON t.id = e.task_id
		WHERE t.project_id = ? AND ` + vis
	minArgs := slices.Clone(args)
	if !u.IsLead() {
		minQuery += ` AND e.user_id = ?`
		minArgs = append(minArgs, u.ID)
	}
	if err := s.app.RDB.QueryRowContext(ctx, minQuery, minArgs...).Scan(&out.Minutes); err != nil {
		return ProjectSummary{}, err
	}

	out.Docs, err = collect(ctx, s.app.RDB, func(r *sql.Rows, d *DocRef) error {
		return r.Scan(&d.ID, &d.Title)
	}, `SELECT DISTINCT d.id, d.title FROM doc_tasks x
		JOIN docs d ON d.id = x.doc_id
		JOIN tasks t ON t.id = x.task_id
		WHERE t.project_id = ? AND d.archived = 0 AND `+vis+`
		ORDER BY d.title COLLATE NOCASE, d.id LIMIT 200`, args...)
	if err != nil {
		return ProjectSummary{}, err
	}
	return out, nil
}
