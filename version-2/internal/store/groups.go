package store

import (
	"context"
	"slices"
	"strings"

	"updesk/internal/core"
)

// ProjectProgress summarizes task counts for one project group (ProjectID 0 is
// "No project").
type ProjectProgress struct {
	ProjectID   int64
	ProjectName string
	ProjectSlug string
	Open        int
	Done        int
	Late        int
}

// PctDone returns the whole percentage of non-archived tasks that are done.
func (p ProjectProgress) PctDone() int {
	total := p.Open + p.Done
	if total <= 0 || p.Done <= 0 {
		return 0
	}
	return min(100, p.Done*100/total)
}

func tabConditions(s *Store, u *core.User, f Filter, where []string, args []any) ([]string, []any, string, error) {
	order := focusOrder
	switch f.Tab {
	case TabFocus:
		where = append(where, isOpen)
	case TabMine:
		where = append(where, isOpen, `EXISTS (SELECT 1 FROM task_assignees m WHERE m.task_id = t.id AND m.user_id = ?)`)
		args = append(args, u.ID)
	case TabUpcoming:
		order = dueOrder
		if f.DueFrom == "" && f.DueTo == "" {
			where, args = append(where, isOpen, `t.due_date >= ?`), append(args, s.app.Today())
		} else {
			where = append(where, `t.due_date IS NOT NULL`, `t.status <> 'archived'`)
		}
	case TabSlipping:
		order = dueOrder
		where, args = append(where, isOpen, `t.due_date < ?`), append(args, s.app.Today())
	case TabUnowned:
		where = append(where, isOpen, hasNoOwner)
	case TabShipped:
		order = doneOrder
		where = append(where, `t.completed_at IS NOT NULL`)
	case TabAll, "":
		order = `t.updated_at DESC, t.id DESC`
	default:
		return nil, nil, "", InputError("There is no such tab.")
	}
	return where, args, order, nil
}

// ListGrouped returns one page of visible tasks ordered for grouping by
// "project", "due", or "person" (falling back to List's order for anything else),
// and whether there is a next page.
func (s *Store) ListGrouped(ctx context.Context, u *core.User, f Filter, groupBy string) ([]Task, bool, error) {
	if !signedIn(u) {
		return nil, false, nil
	}
	where, args, err := conditions(u, f)
	if err != nil {
		return nil, false, err
	}
	where, args, order, err := tabConditions(s, u, f, where, args)
	if err != nil {
		return nil, false, err
	}

	var join string
	switch groupBy {
	case "project":
		join = `LEFT JOIN projects pr ON pr.id = t.project_id`
		order = `(t.project_id IS NULL), pr.name COLLATE NOCASE, t.project_id, ` + focusOrder
	case "due":
		order = `(t.due_date IS NULL), t.due_date, t.priority = 0, t.priority, t.id`
	case "person":
		join = `LEFT JOIN (SELECT a.task_id, min(u2.name || char(0) || a.user_id) AS first_owner
			FROM task_assignees a JOIN users u2 ON u2.id = a.user_id GROUP BY a.task_id) fo ON fo.task_id = t.id`
		order = `(fo.first_owner IS NULL), fo.first_owner COLLATE NOCASE, ` + focusOrder
	}

	size := perPage(f.PerPage)
	page := min(max(f.Page, 1), 100000)
	query := `SELECT t.id FROM tasks t ` + join + ` WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY ` + order + ` LIMIT ? OFFSET ?`
	ids, err := collect(ctx, s.app.RDB, scanID, query, append(slices.Clip(args), size+1, (page-1)*size)...)
	if err != nil {
		return nil, false, err
	}
	more := len(ids) > size
	tasks, err := s.load(ctx, u, ids[:min(len(ids), size)], f.WithBody)
	return tasks, more, err
}

// ProjectStats returns open, done and late task counts per project_id (0 for
// "No project") over tasks visible to u matching f (ignoring Tab/Status so
// progress reflects the project's full completion, while AssigneeID/Search/ProjectID
// narrow it when set).
func (s *Store) ProjectStats(ctx context.Context, u *core.User, f Filter) (map[int64]ProjectProgress, error) {
	out := map[int64]ProjectProgress{}
	if !signedIn(u) {
		return out, nil
	}
	where, args, err := conditions(u, Filter{
		Search:     f.Search,
		ProjectID:  f.ProjectID,
		AssigneeID: f.AssigneeID,
	})
	if err != nil {
		return nil, err
	}
	if f.Tab == TabMine && f.AssigneeID == 0 {
		where = append(where, `EXISTS (SELECT 1 FROM task_assignees m WHERE m.task_id = t.id AND m.user_id = ?)`)
		args = append(args, u.ID)
	}
	today := s.app.Today()
	query := `SELECT COALESCE(t.project_id, 0), COALESCE(pr.name, ''), COALESCE(pr.slug, ''),
			count(*) FILTER (WHERE ` + isOpen + `),
			count(*) FILTER (WHERE t.status = 'done'),
			count(*) FILTER (WHERE ` + isOpen + ` AND t.due_date < ?)
		FROM tasks t
		LEFT JOIN projects pr ON pr.id = t.project_id
		WHERE ` + strings.Join(where, " AND ") + ` AND t.status <> 'archived'
		GROUP BY COALESCE(t.project_id, 0)`
	rows, err := s.app.RDB.QueryContext(ctx, query, append([]any{today}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p ProjectProgress
		if err := rows.Scan(&p.ProjectID, &p.ProjectName, &p.ProjectSlug, &p.Open, &p.Done, &p.Late); err != nil {
			return nil, err
		}
		out[p.ProjectID] = p
	}
	return out, rows.Err()
}

// TasksByIDs loads up to 100 unique visible tasks in the order requested. If any
// requested task does not exist or is hidden from u, it returns ErrNotFound.
func (s *Store) TasksByIDs(ctx context.Context, u *core.User, ids []int64) ([]Task, error) {
	if !signedIn(u) {
		return nil, ErrNotFound
	}
	if len(ids) > maxBulkTasks {
		return nil, InputError("You can change at most 100 tasks at once.")
	}
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, ErrNotFound
		}
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return nil, nil
	}
	tasks, err := s.load(ctx, u, unique, false)
	if err != nil {
		return nil, err
	}
	if len(tasks) != len(unique) {
		return nil, ErrNotFound
	}
	return tasks, nil
}
