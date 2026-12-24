package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"updesk/internal/core"
)

// ImportTask is one row from an export, keyed on ExternalID.
type ImportTask struct {
	ExternalID       string // required: the Notion ID
	ParentExternalID string // "" for a top-level task
	Title, Body      string // the body is kept as given, even when empty
	Status           string // "" is "todo"
	Priority         int
	DueDate          string // "YYYY-MM-DD" or ""
	CompletedAt      string // "YYYY-MM-DD", RFC 3339 or ""; used for done and archived
	ProjectID        int64
	Assignees        []int64 // nil or empty means nobody
}

// ImportResult says what an import did, or would do.
type ImportResult struct {
	Created, Updated int
	// Unlinked holds the ExternalID of rows kept as top-level tasks because
	// their parent is missing or subtasks would go two levels deep.
	Unlinked []string
}

var errDryRun = errors.New("dry run")

// Import creates or updates tasks by ExternalID in one transaction, so running
// it again duplicates nothing. With apply false nothing is saved and the result
// is a preview. Admins only.
func (s *Store) Import(ctx context.Context, u *core.User, rows []ImportTask, apply bool) (ImportResult, error) {
	var res ImportResult
	if !writer(u) || !u.IsAdmin() {
		return res, ErrForbidden
	}
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		ids := map[string]int64{}
		for i, row := range rows {
			id, created, err := s.importOne(ctx, tx, u, row)
			var bad InputError
			if errors.As(err, &bad) {
				return InputError(fmt.Sprintf("Row %d: %s", i+1, bad))
			}
			if err != nil {
				return err
			}
			if _, again := ids[row.ExternalID]; again {
				return InputError(fmt.Sprintf("Row %d: the same ID appears twice.", i+1))
			}
			ids[row.ExternalID] = id
			if created {
				res.Created++
			} else {
				res.Updated++
			}
		}
		for _, row := range rows {
			if row.ParentExternalID == "" {
				continue
			}
			// Link only a top-level parent to a child without children.
			done, err := tx.ExecContext(ctx, `UPDATE tasks SET parent_id = p.id FROM (
					SELECT id FROM tasks WHERE external_id = ? AND parent_id IS NULL) AS p
				WHERE tasks.id = ? AND p.id <> tasks.id
					AND NOT EXISTS (SELECT 1 FROM tasks c WHERE c.parent_id = tasks.id)`,
				row.ParentExternalID, ids[row.ExternalID])
			if err != nil {
				return err
			}
			if n, err := done.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				res.Unlinked = append(res.Unlinked, row.ExternalID)
			} else if _, err := tx.ExecContext(ctx, `UPDATE tasks SET project_id =
					(SELECT p.project_id FROM tasks p WHERE p.id = tasks.parent_id)
				WHERE id = ? AND project_id IS NULL`, ids[row.ExternalID]); err != nil {
				return err
			}
		}
		if !apply {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	if err != nil {
		return ImportResult{}, err
	}
	return res, nil
}

func (s *Store) importOne(ctx context.Context, tx *sql.Tx, u *core.User, row ImportTask) (id int64, created bool, err error) {
	if row.ExternalID == "" {
		return 0, false, InputError("It has no ID.")
	}
	title, err := checkTitle(row.Title)
	if err != nil {
		return 0, false, err
	}
	body, err := checkBody(row.Body)
	if err != nil {
		return 0, false, err
	}
	status := row.Status
	if status == "" {
		status = "todo"
	}
	if err := checkStatus(status); err != nil {
		return 0, false, err
	}
	if err := checkPriority(row.Priority); err != nil {
		return 0, false, err
	}
	if err := checkDue(row.DueDate); err != nil {
		return 0, false, err
	}
	completed := ""
	if row.CompletedAt != "" && (status == "done" || status == "archived") {
		at, err := time.Parse(time.RFC3339, row.CompletedAt)
		if err != nil {
			day, err := core.ParseDay(row.CompletedAt)
			if err != nil {
				return 0, false, InputError("The completed date is not a date.")
			}
			at = day.Add(12 * time.Hour)
		}
		completed = core.Stamp(at)
	}

	var old string
	err = tx.QueryRowContext(ctx, `SELECT id, COALESCE(completed_at,'') FROM tasks WHERE external_id = ?`,
		row.ExternalID).Scan(&id, &old)
	created = errors.Is(err, sql.ErrNoRows)
	if err != nil && !created {
		return 0, false, err
	}
	now := core.Stamp(s.app.Now())
	if completed == "" && status == "done" {
		if completed = old; completed == "" {
			completed = now
		}
	}
	if created {
		res, err := tx.ExecContext(ctx, `INSERT INTO tasks (project_id, title, body, status, priority, due_date,
				completed_at, created_by, updated_by, created_at, updated_at, source, external_id)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,'import',?)`,
			null(row.ProjectID), title, body, status, row.Priority, null(row.DueDate), null(completed),
			u.ID, u.ID, now, now, row.ExternalID)
		if core.IsForeignKey(err) {
			return 0, false, InputError("There is no such project.")
		}
		if err != nil {
			return 0, false, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, false, err
		}
	} else {
		// The export is the source: parents are linked again after all rows.
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET project_id = COALESCE(?, project_id), parent_id = NULL,
				title = ?, body = ?, status = ?, priority = ?, due_date = ?, completed_at = ?, updated_by = ?, updated_at = ?
			WHERE id = ?`,
			null(row.ProjectID), title, body, status, row.Priority, null(row.DueDate), null(completed), u.ID, now, id)
		if err != nil {
			return 0, false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_assignees WHERE task_id = ?`, id); err != nil {
			return 0, false, err
		}
	}
	// Past work may belong to people who have since left.
	people := tidy(row.Assignees)
	return id, created, addAssignees(ctx, tx, id, people, people)
}
