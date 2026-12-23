package store

import (
	"context"
	"database/sql"

	"updesk/internal/core"
)

// Picking a task for the day. A pick is the person's own and counts while the
// task is open: finishing the task puts it aside, reopening brings it back.

// SetToday picks a task u can see for u's day, or removes the pick.
func (s *Store) SetToday(ctx context.Context, u *core.User, id int64, on bool) error {
	if !writer(u) {
		return ErrForbidden
	}
	return s.app.Tx(ctx, func(tx *sql.Tx) error {
		if ok, err := CanSee(ctx, tx, u, id); err != nil {
			return err
		} else if !ok {
			return ErrNotFound
		}
		if !on {
			_, err := tx.ExecContext(ctx, `DELETE FROM day_plan WHERE user_id = ? AND task_id = ?`, u.ID, id)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO day_plan (user_id, task_id, day) VALUES (?,?,?)
			ON CONFLICT (user_id, task_id) DO NOTHING`, u.ID, id, s.app.Today())
		return err
	})
}

// Picked reports whether u has picked task id, open or not.
func (s *Store) Picked(ctx context.Context, u *core.User, id int64) (bool, error) {
	if !signedIn(u) {
		return false, nil
	}
	var n int
	err := s.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM day_plan WHERE user_id = ? AND task_id = ?`,
		u.ID, id).Scan(&n)
	return n > 0, err
}

// PickedTasks lists the open tasks u picked and can still see, whoever they are
// assigned to, by priority then due date (at most 500).
func (s *Store) PickedTasks(ctx context.Context, u *core.User) ([]Task, error) {
	if !signedIn(u) {
		return nil, nil
	}
	vis, args := Visible(u, "t")
	ids, err := collect(ctx, s.app.RDB, scanID, `SELECT t.id FROM day_plan d JOIN tasks t ON t.id = d.task_id
		WHERE d.user_id = ? AND `+isOpen+` AND `+vis+` ORDER BY `+focusOrder+` LIMIT 500`,
		append([]any{u.ID}, args...)...)
	if err != nil {
		return nil, err
	}
	return s.load(ctx, u, ids, false)
}
