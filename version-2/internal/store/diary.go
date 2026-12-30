package store

// The daily diary's rules that more than one part of the app needs: which days
// are locked, how time is put on a task, and that a main task is not finished
// without hours.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"updesk/internal/core"
)

const (
	// MaxDayMinutes is all a day holds, across tasks and other time.
	MaxDayMinutes = 24 * 60
	// MaxNote is the longest "what did you do", in characters.
	MaxNote = 500
)

// The states of a diary day. A day with no row is a draft.
const (
	DayDraft     = "draft"
	DaySubmitted = "submitted"
	DayApproved  = "approved"
	DaySentBack  = "sent_back"
)

// DayLocked reports whether a day in this state takes no changes.
func DayLocked(status string) bool { return status == DaySubmitted || status == DayApproved }

// DayStatus is the state of one person's day. Give it the transaction that is
// about to write.
func DayStatus(ctx context.Context, q Querier, user int64, day string) (string, error) {
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM diary_days WHERE user_id = ? AND day = ?`, user, day).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return DayDraft, nil
	}
	return status, err
}

// OpenDay refuses a change to a locked day with an InputError.
func OpenDay(ctx context.Context, q Querier, user int64, day string) error {
	status, err := DayStatus(ctx, q, user, day)
	switch {
	case err != nil:
		return err
	case status == DaySubmitted:
		return InputError("That day is submitted, so it is locked. Reopen it to change it.")
	case status == DayApproved:
		return InputError("That day is approved, so it is locked. Ask a lead to send it back.")
	}
	return nil
}

// CheckNote tidies "what did you do" into one line. It is required.
func CheckNote(s string) (string, error) {
	s = cleanLine(s)
	switch {
	case s == "":
		return "", InputError("Say what you did.")
	case len([]rune(s)) > MaxNote:
		return "", InputError("Keep the note to 500 characters.")
	}
	return s, nil
}

// TimeLog is time to put on a task, for the person doing the writing.
type TimeLog struct {
	Day     string // YYYY-MM-DD, "" for today
	Minutes int
	Note    string
}

// logTimeTx adds l to task for u. The caller has checked that u can see it.
func (s *Store) logTimeTx(ctx context.Context, tx *sql.Tx, u *core.User, now time.Time, task int64, l TimeLog) error {
	day := strings.TrimSpace(l.Day)
	if day == "" {
		day = s.app.Today()
	}
	t, err := core.ParseDay(day)
	if err != nil || t.Year() < 2000 {
		return InputError("Choose a day.")
	}
	if day = core.Day(t); day > s.app.Today() {
		return InputError("That day has not happened yet.")
	}
	note, err := CheckNote(l.Note)
	if err != nil {
		return err
	}
	if l.Minutes < 1 || l.Minutes > MaxDayMinutes {
		return InputError("Write hours like 1.5 or 1:30, up to 24.")
	}
	if err := OpenDay(ctx, tx, u.ID, day); err != nil {
		return err
	}
	var logged int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(minutes),0) FROM all_time WHERE user_id = ? AND day = ?`,
		u.ID, day).Scan(&logged); err != nil {
		return err
	}
	if logged+l.Minutes > MaxDayMinutes {
		return InputError("A day holds 24 hours. You already have " + core.FormatMinutes(logged) + " on that one.")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
		VALUES (?,?,?,?,?,?)`, u.ID, task, day, l.Minutes, note, core.Stamp(now))
	return err
}

// NoHours refuses to finish main tasks that have no time on them or on their
// subtasks. errors.As also reads it as an InputError.
type NoHours []int64

func (e NoHours) Error() string {
	keys := make([]string, len(e))
	for i, id := range e {
		keys[i] = core.Key(id)
	}
	if len(e) == 1 {
		return keys[0] + " has no hours yet. Log them to finish it."
	}
	return "These have no hours yet, so nothing was changed: " + strings.Join(keys, ", ") + "."
}

// As lets every place that shows an InputError show this one.
func (e NoHours) As(target any) bool {
	p, ok := target.(*InputError)
	if ok {
		*p = InputError(e.Error())
	}
	return ok
}

func hasHours(ctx context.Context, q Querier, task int64) (bool, error) {
	var has bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM time_entries
		WHERE task_id IN (SELECT id FROM tasks WHERE id = ?1 OR parent_id = ?1))`, task).Scan(&has)
	return has, err
}

// NeedsHours reports whether finishing this task would be refused for having no
// hours, so that a screen can ask for them first. It is false for a subtask, a
// task already finished, and one u cannot see.
func (s *Store) NeedsHours(ctx context.Context, u *core.User, id int64) (bool, error) {
	vis, args := Visible(u, "t")
	var needs bool
	err := s.app.RDB.QueryRowContext(ctx, `SELECT t.parent_id IS NULL AND t.completed_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM time_entries e
				WHERE e.task_id IN (SELECT c.id FROM tasks c WHERE c.id = t.id OR c.parent_id = t.id))
		FROM tasks t WHERE t.id = ? AND `+vis, append([]any{id}, args...)...).Scan(&needs)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return needs, err
}

// StillProven is called inside a transaction after time was taken off task: a
// finished main task must keep at least one entry.
func StillProven(ctx context.Context, tx *sql.Tx, task int64) error {
	var main int64
	var status string
	err := tx.QueryRowContext(ctx, `SELECT m.id, m.status FROM tasks t JOIN tasks m ON m.id = COALESCE(t.parent_id, t.id)
		WHERE t.id = ?`, task).Scan(&main, &status)
	if err != nil || status != "done" {
		return err
	}
	has, err := hasHours(ctx, tx, main)
	if err == nil && !has {
		return InputError(core.Key(main) + " is finished and this is its only time. Reopen it first, or edit the entry.")
	}
	return err
}

// HoursFAQ is the title of the UpDocs page that the hours screens link to.
const HoursFAQ = "FAQ: Logging hours"

// HoursHelp is the page that explains logging hours, or 0 if nobody has written
// it. The first one wins, so a later page of the same name cannot take over.
func HoursHelp(ctx context.Context, q Querier) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT id FROM docs WHERE title = ? AND archived = 0 ORDER BY id LIMIT 1`,
		HoursFAQ).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}
