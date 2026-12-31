package core

import (
	"context"
	"database/sql"
)

// InboxItem describes one notification written inside the caller's transaction.
type InboxItem struct {
	UserID    int64
	ActorID   int64
	Kind      string
	TaskID    int64
	LeaveID   int64
	NoticeID  int64
	WeekStart string
	WeekUser  int64
}

// Notify writes one inbox item inside tx. Nobody is ever told about their own
// action.
func (a *App) Notify(ctx context.Context, tx *sql.Tx, item InboxItem) error {
	if item.UserID == 0 || item.UserID == item.ActorID {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO inbox
		(user_id, actor_id, kind, task_id, leave_id, notice_id, week_start, week_user, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		item.UserID, nullID(item.ActorID), item.Kind,
		nullID(item.TaskID), nullID(item.LeaveID), nullID(item.NoticeID),
		nullText(item.WeekStart), nullID(item.WeekUser), Stamp(a.Now()))
	return err
}

// NotifyDeciders writes an inbox item for every active user who may approve or
// reject actorID's hours and leave (matching Decides), never actorID.
func (a *App) NotifyDeciders(ctx context.Context, tx *sql.Tx, actorID int64, item InboxItem) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO inbox
		(user_id, actor_id, kind, task_id, leave_id, notice_id, week_start, week_user, created_at)
		SELECT d.id, ?, ?, ?, ?, ?, ?, ?, ?
		FROM users d, users req
		WHERE req.id = ? AND d.active = 1 AND d.id <> req.id
			AND (d.role = 'admin' OR d.is_manager = 1 AND req.role = 'member' AND req.is_manager = 0)`,
		nullID(actorID), item.Kind, nullID(item.TaskID), nullID(item.LeaveID), nullID(item.NoticeID),
		nullText(item.WeekStart), nullID(item.WeekUser), Stamp(a.Now()), actorID)
	return err
}

// NotifyActive writes an inbox item for every active user except actorID.
func (a *App) NotifyActive(ctx context.Context, tx *sql.Tx, actorID int64, item InboxItem) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO inbox
		(user_id, actor_id, kind, task_id, leave_id, notice_id, week_start, week_user, created_at)
		SELECT id, ?, ?, ?, ?, ?, ?, ?, ? FROM users WHERE active = 1 AND id <> ?`,
		nullID(actorID), item.Kind, nullID(item.TaskID), nullID(item.LeaveID), nullID(item.NoticeID),
		nullText(item.WeekStart), nullID(item.WeekUser), Stamp(a.Now()), actorID)
	return err
}

func (a *App) unreadInbox(ctx context.Context, userID int64) int {
	if a.RDB == nil {
		return 0
	}
	var n int
	if err := a.RDB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM inbox WHERE user_id = ? AND read_at IS NULL)
		+ (SELECT count(*) `+pendingMeetings+`)`, userID, userID, a.inviteFrom()).Scan(&n); err != nil {
		return 0
	}
	return n
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}
