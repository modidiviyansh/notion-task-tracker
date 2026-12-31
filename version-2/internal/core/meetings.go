package core

import (
	"context"
	"database/sql"
)

// inviteDays is how long a meeting keeps asking to be added to someone's hours.
const inviteDays = 60

// pendingMeetings is the FROM and WHERE of the meetings a person was tagged in
// and has neither added to their hours nor passed over. It takes the person and
// the oldest day that still counts.
const pendingMeetings = `FROM meeting_people mp
	JOIN meetings m ON m.id = mp.meeting_id
	JOIN users c ON c.id = m.created_by
	WHERE mp.user_id = ? AND mp.skipped = 0 AND m.day >= ?
		AND NOT EXISTS (SELECT 1 FROM other_time o WHERE o.meeting_id = m.id AND o.user_id = mp.user_id)`

// MeetingInvite is a meeting waiting for someone to add it to their hours.
type MeetingInvite struct {
	ID               int64
	Kind, Day, Title string
	Minutes          int
	By               string // who logged it
	// The minutes of the meeting so far.
	Actionables, Learnings string
}

func (a *App) inviteFrom() string { return Day(a.Now().In(a.IST).AddDate(0, 0, -inviteDays)) }

// MeetingInvites are user's pending meetings, the latest day first.
func (a *App) MeetingInvites(ctx context.Context, user int64) ([]MeetingInvite, error) {
	rows, err := a.RDB.QueryContext(ctx, `SELECT m.id, m.kind, m.day, m.title, m.minutes, c.name, m.actionables, m.learnings `+
		pendingMeetings+` ORDER BY m.day DESC, m.id DESC LIMIT 50`, user, a.inviteFrom())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MeetingInvite
	for rows.Next() {
		var i MeetingInvite
		if err := rows.Scan(&i.ID, &i.Kind, &i.Day, &i.Title, &i.Minutes, &i.By, &i.Actionables, &i.Learnings); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// MeetingWaiting reports, inside tx, whether a meeting on day still waits for user.
func (a *App) MeetingWaiting(ctx context.Context, tx *sql.Tx, user int64, day string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) `+pendingMeetings+` AND m.day = ?`, user, a.inviteFrom(), day).Scan(&n)
	return n > 0, err
}
