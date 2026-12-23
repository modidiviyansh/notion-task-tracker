package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"updesk/internal/core"
)

const (
	maxTemplateName = 200
	maxTemplateBody = 20_000 // the templates page renders every body
)

func checkTemplateBody(s string) error {
	if utf8.RuneCountInString(s) > maxTemplateBody {
		return InputError("That description is too long for a template.")
	}
	return nil
}

// Template is a reusable task blueprint visible to the whole team.
type Template struct {
	ID          int64
	Name        string
	Title       string
	Body        string
	Priority    int
	ProjectID   int64
	ProjectName string
	Subtasks    []string // non-blank subtask titles
	CreatedBy   int64
	CreatorName string
	CreatedAt   string
}

// NewTemplate describes a task template to create. Name and Title are required.
type NewTemplate struct {
	Name      string
	Title     string
	Body      string
	Priority  int
	ProjectID int64
	Subtasks  []string
}

func checkTemplateName(s string) (string, error) {
	s = cleanLine(s)
	if s == "" {
		return "", InputError("Give the template a name.")
	}
	if utf8.RuneCountInString(s) > maxTemplateName {
		return "", InputError("That template name is too long.")
	}
	return s, nil
}

func cleanTemplateSubtasks(lines []string) ([]string, error) {
	var out []string
	for _, raw := range lines {
		line := cleanLine(raw)
		if line == "" {
			continue
		}
		if len([]rune(line)) > maxTitle {
			return nil, InputError("That subtask title is too long.")
		}
		out = append(out, line)
		if len(out) > maxTreeSubtasks {
			return nil, InputError("A template can have at most 100 subtasks.")
		}
	}
	return out, nil
}

func splitSubtasks(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func scanTemplate(r interface{ Scan(...any) error }, t *Template) error {
	var subs string
	if err := r.Scan(&t.ID, &t.Name, &t.Title, &t.Body, &t.Priority,
		&t.ProjectID, &t.ProjectName, &subs, &t.CreatedBy, &t.CreatorName, &t.CreatedAt); err != nil {
		return err
	}
	t.Subtasks = splitSubtasks(subs)
	return nil
}

const templateSelect = `SELECT tt.id, tt.name, tt.title, tt.body, tt.priority,
		COALESCE(tt.project_id,0), COALESCE(pr.name,''), tt.subtasks,
		tt.created_by, u.name, tt.created_at
	FROM task_templates tt
	JOIN users u ON u.id = tt.created_by
	LEFT JOIN projects pr ON pr.id = tt.project_id`

// Templates lists all task templates by name. Everyone signed in can list them.
func (s *Store) Templates(ctx context.Context, u *core.User) ([]Template, error) {
	if !signedIn(u) {
		return nil, nil
	}
	return collect(ctx, s.app.RDB, func(r *sql.Rows, t *Template) error {
		return scanTemplate(r, t)
	}, templateSelect+` ORDER BY tt.name COLLATE NOCASE, tt.id LIMIT 200`)
}

// TemplateByID returns one task template, or ErrNotFound.
func (s *Store) TemplateByID(ctx context.Context, u *core.User, id int64) (Template, error) {
	if !signedIn(u) {
		return Template{}, ErrNotFound
	}
	var t Template
	err := scanTemplate(s.app.RDB.QueryRowContext(ctx, templateSelect+` WHERE tt.id = ?`, id), &t)
	if errors.Is(err, sql.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	return t, err
}

func isLeadTx(ctx context.Context, tx *sql.Tx, u *core.User) (bool, error) {
	if !writer(u) || !u.IsLead() {
		return false, nil
	}
	var active, isManager bool
	var role string
	err := tx.QueryRowContext(ctx, `SELECT active, role, is_manager FROM users WHERE id = ?`, u.ID).
		Scan(&active, &role, &isManager)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return active && (role == core.RoleAdmin || isManager), nil
}

// CreateTemplate saves a new task template. Admins and team managers only.
func (s *Store) CreateTemplate(ctx context.Context, u *core.User, n NewTemplate) (int64, error) {
	if !writer(u) || !u.IsLead() {
		return 0, ErrForbidden
	}
	name, err := checkTemplateName(n.Name)
	if err != nil {
		return 0, err
	}
	title, err := checkTitle(n.Title)
	if err != nil {
		return 0, err
	}
	body, err := checkBody(n.Body)
	if err != nil {
		return 0, err
	}
	if err := checkTemplateBody(body); err != nil {
		return 0, err
	}
	if err := checkPriority(n.Priority); err != nil {
		return 0, err
	}
	subs, err := cleanTemplateSubtasks(n.Subtasks)
	if err != nil {
		return 0, err
	}

	var id int64
	err = s.app.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := isLeadTx(ctx, tx, u)
		if err != nil {
			return err
		}
		if !ok {
			return ErrForbidden
		}
		if err := checkProject(ctx, tx, n.ProjectID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO task_templates
				(name, title, body, priority, project_id, subtasks, created_by, created_at)
			VALUES (?,?,?,?,?,?,?,?)`,
			name, title, body, n.Priority, null(n.ProjectID),
			strings.Join(subs, "\n"), u.ID, core.Stamp(s.app.Now()))
		if core.IsUnique(err) {
			return InputError("A template with that name already exists.")
		}
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// SaveAsTemplate saves a visible task's title, body, priority, project and
// non-archived subtask titles as a template. Comments, hours, dates and people
// are never copied. Admins and team managers only.
func (s *Store) SaveAsTemplate(ctx context.Context, u *core.User, taskID int64, name string) (int64, error) {
	if !writer(u) || !u.IsLead() {
		return 0, ErrForbidden
	}
	var id int64
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := isLeadTx(ctx, tx, u)
		if err != nil {
			return err
		}
		if !ok {
			return ErrForbidden
		}
		vis, args := Visible(u, "t")
		var title, body string
		var priority int
		var projectID int64
		var archived bool
		err = tx.QueryRowContext(ctx, `SELECT t.title, t.body, t.priority, COALESCE(t.project_id,0), COALESCE(pr.archived,0)
			FROM tasks t LEFT JOIN projects pr ON pr.id = t.project_id
			WHERE t.id = ? AND `+vis, append([]any{taskID}, args...)...).
			Scan(&title, &body, &priority, &projectID, &archived)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if archived {
			projectID = 0
		}
		cleanName, err := checkTemplateName(name)
		if err != nil {
			return err
		}
		if err := checkTemplateBody(body); err != nil {
			return err
		}
		subs, err := collect(ctx, tx, func(r *sql.Rows, s *string) error { return r.Scan(s) },
			`SELECT title FROM tasks WHERE parent_id = ? AND status <> 'archived' ORDER BY id LIMIT ?`,
			taskID, maxTreeSubtasks)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO task_templates
				(name, title, body, priority, project_id, subtasks, created_by, created_at)
			VALUES (?,?,?,?,?,?,?,?)`,
			cleanName, title, body, priority, null(projectID),
			strings.Join(subs, "\n"), u.ID, core.Stamp(s.app.Now()))
		if core.IsUnique(err) {
			return InputError("A template with that name already exists.")
		}
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id, err
}

// DeleteTemplate removes a task template. Admins and team managers only.
func (s *Store) DeleteTemplate(ctx context.Context, u *core.User, id int64) error {
	if !writer(u) || !u.IsLead() {
		return ErrForbidden
	}
	return s.app.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := isLeadTx(ctx, tx, u)
		if err != nil {
			return err
		}
		if !ok {
			return ErrForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM task_templates WHERE id = ?`, id)
		return changedOne(res, err)
	})
}

// CreateFromTemplate creates a task (and its subtasks, if any) from template id
// in one transaction, returning the new parent task id. Everyone signed in can
// create a task from a template.
func (s *Store) CreateFromTemplate(ctx context.Context, u *core.User, id int64) (int64, error) {
	if !writer(u) {
		return 0, ErrForbidden
	}
	var parentID int64
	var alerts []urgentAlert
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		var title, body, subsRaw string
		var priority int
		var projectID int64
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT tt.title, tt.body, tt.priority,
				COALESCE(tt.project_id,0), COALESCE(pr.archived,0), tt.subtasks
			FROM task_templates tt LEFT JOIN projects pr ON pr.id = tt.project_id
			WHERE tt.id = ?`, id).
			Scan(&title, &body, &priority, &projectID, &archived, &subsRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if archived {
			projectID = 0
		}
		parent, parentPeople, err := prepareTask(u, NewTask{
			Title: title, Body: body, Priority: priority, ProjectID: projectID,
		})
		if err != nil {
			return err
		}
		now := s.app.Now()
		var alert *urgentAlert
		parentID, alert, err = s.insertTaskTx(ctx, tx, u, now, parent, parentPeople)
		if err != nil {
			return err
		}
		if alert != nil {
			alerts = append(alerts, *alert)
		}
		for _, subTitle := range splitSubtasks(subsRaw) {
			sub, subPeople, err := prepareTask(u, NewTask{
				Title: subTitle, ProjectID: projectID, ParentID: parentID,
			})
			if err != nil {
				return err
			}
			_, subAlert, err := s.insertTaskTx(ctx, tx, u, now, sub, subPeople)
			if err != nil {
				return err
			}
			if subAlert != nil {
				alerts = append(alerts, *subAlert)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.sendUrgentAlerts(alerts)
	return parentID, nil
}
