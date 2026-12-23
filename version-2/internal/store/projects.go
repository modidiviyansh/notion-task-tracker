package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"unicode/utf8"

	"updesk/internal/core"
)

const maxProjectDescription = 20_000

// ProjectProgress is a project with task and time totals scoped to one viewer.
type ProjectProgress struct {
	Project
	Total         int
	Open          int
	Done          int
	ArchivedTasks int
	Late          int
	Minutes       int
}

// ActiveTotal is the count of non-archived tasks in the project.
func (p ProjectProgress) ActiveTotal() int { return p.Open + p.Done }

// PercentDone is the completion percentage over non-archived tasks.
func (p ProjectProgress) PercentDone() int {
	total := p.ActiveTotal()
	if total <= 0 || p.Done <= 0 {
		return 0
	}
	return min(100, p.Done*100/total)
}

// ProjectList returns one page of projects with progress scoped to what u may
// see, and whether there is a next page. Members see only projects containing at
// least one visible task; leads see every project.
func (s *Store) ProjectList(ctx context.Context, u *core.User, includeArchived bool, page, pageSize int) ([]ProjectProgress, bool, error) {
	if !signedIn(u) {
		return nil, false, nil
	}
	vis, visArgs := Visible(u, "t")
	today := s.app.Today()
	size := perPage(pageSize)
	pg := min(max(page, 1), 100000)

	having := ""
	if !u.IsLead() {
		having = ` HAVING count(t.id) > 0`
	}
	args := slices.Concat([]any{today}, visArgs, []any{includeArchived, size + 1, (pg - 1) * size})

	rows, err := collect(ctx, s.app.RDB, func(r *sql.Rows, p *ProjectProgress) error {
		return r.Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.TargetDate, &p.Archived,
			&p.Total, &p.Open, &p.Done, &p.ArchivedTasks, &p.Late)
	}, `SELECT p.id, p.name, p.slug, p.description, COALESCE(p.target_date,''), p.archived,
			count(t.id),
			COALESCE(sum(CASE WHEN t.status IN ('backlog','todo','doing','review') THEN 1 ELSE 0 END), 0),
			COALESCE(sum(CASE WHEN t.status = 'done' THEN 1 ELSE 0 END), 0),
			COALESCE(sum(CASE WHEN t.status = 'archived' THEN 1 ELSE 0 END), 0),
			COALESCE(sum(CASE WHEN t.status IN ('backlog','todo','doing','review') AND t.due_date IS NOT NULL AND t.due_date < ? THEN 1 ELSE 0 END), 0)
		FROM projects p
		LEFT JOIN tasks t ON t.project_id = p.id AND `+vis+`
		WHERE p.archived = 0 OR ?
		GROUP BY p.id`+having+`
		ORDER BY p.archived, p.name COLLATE NOCASE, p.id
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > size
	rows = rows[:min(len(rows), size)]
	if len(rows) == 0 {
		return rows, false, nil
	}

	ids := make([]int64, len(rows))
	byID := make(map[int64]*ProjectProgress, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
		byID[rows[i].ID] = &rows[i]
	}
	in, inArgs := marks(ids)
	minQuery := `SELECT t.project_id, COALESCE(sum(e.minutes), 0)
		FROM time_entries e
		JOIN tasks t ON t.id = e.task_id
		WHERE t.project_id IN (` + in + `) AND ` + vis
	minArgs := slices.Concat(inArgs, visArgs)
	if !u.IsLead() {
		minQuery += ` AND e.user_id = ?`
		minArgs = append(minArgs, u.ID)
	}
	minQuery += ` GROUP BY t.project_id`
	err = s.each(ctx, minQuery, minArgs, func(r *sql.Rows) error {
		var pid int64
		var mins int
		if err := r.Scan(&pid, &mins); err != nil {
			return err
		}
		if p := byID[pid]; p != nil {
			p.Minutes = mins
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return rows, more, nil
}

// HasArchivedProjects reports whether any archived project is visible to u.
func (s *Store) HasArchivedProjects(ctx context.Context, u *core.User) (bool, error) {
	if !signedIn(u) {
		return false, nil
	}
	if u.IsLead() {
		var exists bool
		err := s.app.RDB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE archived = 1)`).Scan(&exists)
		return exists, err
	}
	vis, visArgs := Visible(u, "t")
	var exists bool
	err := s.app.RDB.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM projects p JOIN tasks t ON t.project_id = p.id
		WHERE p.archived = 1 AND `+vis+`)`, visArgs...).Scan(&exists)
	return exists, err
}

// ProjectPreviewTasks returns up to perProject open visible tasks for each
// project in projectIDs, ordered by priority then due date.
func (s *Store) ProjectPreviewTasks(ctx context.Context, u *core.User, projectIDs []int64, perProject int) (map[int64][]Task, error) {
	if !signedIn(u) || len(projectIDs) == 0 || perProject <= 0 {
		return nil, nil
	}
	projectIDs = projectIDs[:min(len(projectIDs), 200)]
	perProject = min(perProject, 20)
	in, inArgs := marks(projectIDs)
	vis, visArgs := Visible(u, "t")
	args := slices.Concat(inArgs, visArgs, []any{perProject})

	orderedIDs, err := collect(ctx, s.app.RDB, scanID, `SELECT id FROM (
			SELECT t.id, t.project_id, row_number() OVER (
				PARTITION BY t.project_id
				ORDER BY t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id
			) AS n
			FROM tasks t
			WHERE t.project_id IN (`+in+`) AND `+isOpen+` AND `+vis+`
		) WHERE n <= ? ORDER BY project_id, n`, args...)
	if err != nil {
		return nil, err
	}
	tasks, err := s.load(ctx, u, orderedIDs, false)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]Task, len(projectIDs))
	for _, t := range tasks {
		out[t.ProjectID] = append(out[t.ProjectID], t)
	}
	return out, nil
}

// UpdateProject updates a project's description and target date. Admins and
// team managers only.
func (s *Store) UpdateProject(ctx context.Context, u *core.User, id int64, description, targetDate string) error {
	if !writer(u) || !u.IsLead() {
		return ErrForbidden
	}
	description = strings.TrimSpace(cleanText(description))
	if utf8.RuneCountInString(description) > maxProjectDescription {
		return InputError("That description is too long.")
	}
	targetDate = strings.TrimSpace(targetDate)
	if err := checkDue(targetDate); err != nil {
		return err
	}
	return s.app.Tx(ctx, func(tx *sql.Tx) error {
		ok, err := isLeadTx(ctx, tx, u)
		if err != nil {
			return err
		}
		if !ok {
			return ErrForbidden
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE projects SET description = ?, target_date = ? WHERE id = ?`,
			description, null(targetDate), id)
		return changedOne(res, err)
	})
}
