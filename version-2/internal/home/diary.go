package home

// What My day says about the diary: which days still need writing, and where
// this week stands.

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	dueHour     = 17 // from this hour in India, today is asked for too
	dueLookback = 60 // how far back to look past weekends and leave
)

// diaryDue is one reminder line.
type diaryDue struct {
	Day, Label string // the day, and how the line names it
	Today      bool
	SentBack   bool
	Note       string // why it was sent back
	More       int    // other days sent back too
}

// diaryDue lists what u still has to submit: days sent back, the last working
// day, and from 5 pm today.
func (h *handler) diaryDue(ctx context.Context, u *core.User, now time.Time) ([]diaryDue, error) {
	name := func(day string) string {
		t, err := core.ParseDay(day)
		if err != nil {
			return day
		}
		return t.Format("Monday ") + core.FormatDate(day, now)
	}
	var out []diaryDue

	back := diaryDue{SentBack: true}
	err := h.app.RDB.QueryRowContext(ctx, `SELECT day, note, count(*) OVER () - 1 FROM diary_days
		WHERE user_id = ? AND status = ? ORDER BY day LIMIT 1`, u.ID, store.DaySentBack).
		Scan(&back.Day, &back.Note, &back.More)
	switch {
	case err == nil:
		back.Label = name(back.Day)
		out = append(out, back)
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}

	working, err := h.workingDays(ctx, u, now)
	if err != nil {
		return nil, err
	}
	// due adds a line for a day still in draft; a sent back one is named above.
	due := func(day string, today bool) error {
		status, err := store.DayStatus(ctx, h.app.RDB, u.ID, day)
		if err == nil && status == store.DayDraft {
			out = append(out, diaryDue{Day: day, Label: name(day), Today: today})
		}
		return err
	}
	for i := 1; i <= dueLookback; i++ {
		if t := now.AddDate(0, 0, -i); working(t) {
			if err := due(core.Day(t), false); err != nil {
				return nil, err
			}
			break
		}
	}
	if now.Hour() >= dueHour && working(now) {
		if err := due(core.Day(now), true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// workingDays reports whether a diary is expected of u on a day: Monday to
// Friday, not before they joined, and not on approved leave. A half day of
// leave still expects one.
func (h *handler) workingDays(ctx context.Context, u *core.User, now time.Time) (func(time.Time) bool, error) {
	var created string
	if err := h.app.RDB.QueryRowContext(ctx, `SELECT created_at FROM users WHERE id = ?`, u.ID).Scan(&created); err != nil {
		return nil, err
	}
	joined := ""
	if t, err := time.Parse(time.RFC3339, created); err == nil {
		joined = core.Day(t)
	}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT start_date, end_date FROM leave_requests
		WHERE user_id = ? AND status = 'approved' AND half_day = 0 AND end_date >= ? AND start_date <= ?`,
		u.ID, core.Day(now.AddDate(0, 0, -dueLookback)), core.Day(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var leave [][2]string
	for rows.Next() {
		var l [2]string
		if err := rows.Scan(&l[0], &l[1]); err != nil {
			return nil, err
		}
		leave = append(leave, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return func(t time.Time) bool {
		day := core.Day(t)
		if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday || day < joined {
			return false
		}
		for _, l := range leave {
			if day >= l[0] && day <= l[1] {
				return false
			}
		}
		return true
	}, nil
}
