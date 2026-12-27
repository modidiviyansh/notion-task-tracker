package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"updesk/internal/core"
)

// Now is the one task a person says they are on. This week is what they, or a
// lead, picked (day_plan), with whatever falls due.

// onTheirList is true for a task a person has: theirs, or one they picked. It
// takes the person's id twice.
const onTheirList = `(EXISTS (SELECT 1 FROM task_assignees n WHERE n.task_id = t.id AND n.user_id = ?)
	OR EXISTS (SELECT 1 FROM day_plan n WHERE n.task_id = t.id AND n.user_id = ?))`

// Start makes task id the one u is on, and marks it as being done.
func (s *Store) Start(ctx context.Context, u *core.User, id int64) error {
	task, err := s.Get(ctx, u, id)
	if err != nil {
		return err
	}
	if !task.Open() {
		return InputError("That task is finished.")
	}
	picked, err := s.Picked(ctx, u, id)
	if err != nil {
		return err
	}
	if !picked && !task.AssignedTo(u.ID) {
		return InputError("That task is not yours. Ask for it first.")
	}
	if task.Status != "doing" {
		doing := "doing"
		if err := s.Update(ctx, u, id, Patch{Status: &doing}); err != nil {
			return err
		}
	}
	if err := s.SetToday(ctx, u, id, true); err != nil {
		return err
	}
	_, err = s.app.DB.ExecContext(ctx, `INSERT INTO focus (user_id, task_id, since) VALUES (?,?,?)
		ON CONFLICT (user_id) DO UPDATE SET task_id = excluded.task_id, since = excluded.since, stuck = ''`,
		u.ID, id, core.Stamp(s.app.Now()))
	return err
}

// Stuck says why the task u is on is not moving, as a blocker on the task too.
// An empty reason says it is moving again.
func (s *Store) Stuck(ctx context.Context, u *core.User, id int64, reason string) error {
	if !writer(u) {
		return ErrForbidden
	}
	reason = cleanLine(reason)
	if len([]rune(reason)) > MaxNote {
		return InputError("Keep the reason to 500 characters.")
	}
	now, err := s.NowOn(ctx, u, []int64{u.ID})
	if err != nil {
		return err
	}
	if now[u.ID].TaskID != id {
		return InputError("Start the task first.")
	}
	// A task taken as current from its status alone has no row yet.
	if _, err := s.app.DB.ExecContext(ctx, `INSERT INTO focus (user_id, task_id, since, stuck) VALUES (?,?,?,?)
		ON CONFLICT (user_id) DO UPDATE SET stuck = excluded.stuck,
			since = CASE WHEN task_id = excluded.task_id THEN since ELSE excluded.since END,
			task_id = excluded.task_id`,
		u.ID, id, core.Stamp(s.app.Now()), reason); err != nil {
		return err
	}
	if reason == "" {
		return nil
	}
	_, err = s.AddCommentOfKind(ctx, u, id, "blocker", reason)
	return err
}

// Focus is what one person is on. Since is "" when only the task's status says so.
type Focus struct {
	TaskID       int64
	Since, Stuck string
}

// NowOn says what each of the people is on, among the tasks u can see: the task
// they started, else the last one of theirs marked as being done.
func (s *Store) NowOn(ctx context.Context, u *core.User, people []int64) (map[int64]Focus, error) {
	out := map[int64]Focus{}
	if !signedIn(u) || len(people) == 0 {
		return out, nil
	}
	in, args := marks(people)
	vis, visArgs := Visible(u, "t")
	err := s.each(ctx, `SELECT f.user_id, f.task_id, f.since, f.stuck FROM focus f JOIN tasks t ON t.id = f.task_id
		WHERE f.user_id IN (`+in+`) AND t.status = 'doing' AND `+vis+`
			AND (EXISTS (SELECT 1 FROM task_assignees n WHERE n.task_id = t.id AND n.user_id = f.user_id)
				OR EXISTS (SELECT 1 FROM day_plan n WHERE n.task_id = t.id AND n.user_id = f.user_id))`,
		slices.Concat(args, visArgs), func(r *sql.Rows) error {
			var person int64
			var f Focus
			if err := r.Scan(&person, &f.TaskID, &f.Since, &f.Stuck); err != nil {
				return err
			}
			out[person] = f
			return nil
		})
	if err != nil {
		return nil, err
	}
	err = s.each(ctx, `SELECT a.user_id, t.id FROM task_assignees a JOIN tasks t ON t.id = a.task_id
		WHERE a.user_id IN (`+in+`) AND t.status = 'doing' AND `+vis+`
		ORDER BY t.updated_at DESC, t.id DESC`,
		slices.Concat(args, visArgs), func(r *sql.Rows) error {
			var person, task int64
			if err := r.Scan(&person, &task); err != nil {
				return err
			}
			if _, ok := out[person]; !ok {
				out[person] = Focus{TaskID: task}
			}
			return nil
		})
	return out, err
}

// SetPicks sets person's week: of the shown tasks, those in picked. A person
// sets their own; a lead may set anyone's. Tasks u cannot see, or that are not
// on the person's list, are left alone.
func (s *Store) SetPicks(ctx context.Context, u *core.User, person int64, shown, picked []int64) error {
	if !writer(u) || (u.ID != person && !u.IsLead()) {
		return ErrForbidden
	}
	if len(shown) > 500 {
		return InputError("Too many tasks at once.")
	}
	vis, visArgs := Visible(u, "t")
	return s.app.Tx(ctx, func(tx *sql.Tx) error {
		for _, id := range shown {
			var ok int
			err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks t WHERE t.id = ? AND `+isOpen+` AND `+vis+` AND `+onTheirList,
				slices.Concat([]any{id}, visArgs, []any{person, person})...).Scan(&ok)
			if err != nil {
				return err
			}
			if ok == 0 {
				continue
			}
			if slices.Contains(picked, id) {
				_, err = tx.ExecContext(ctx, `INSERT INTO day_plan (user_id, task_id, day) VALUES (?,?,?)
					ON CONFLICT (user_id, task_id) DO NOTHING`, person, id, s.app.Today())
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM day_plan WHERE user_id = ? AND task_id = ?`, person, id)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// WeekTask is one line of the weekly pick.
type WeekTask struct {
	LaneTask
	ByDate bool // in the week by its due date, picked or not
}

// WeekList is every open task on person's list that u can see, this week's
// first. Where nothing is in the week yet, the suggested ones come ticked.
func (s *Store) WeekList(ctx context.Context, u *core.User, person int64, now time.Time) (out []WeekTask, proposed bool, err error) {
	if !signedIn(u) || (u.ID != person && !u.IsLead()) {
		return nil, false, ErrForbidden
	}
	vis, visArgs := Visible(u, "t")
	from, to := weekSpan(now)
	var ids []int64
	picked, byDate := map[int64]bool{}, map[int64]bool{}
	err = s.each(ctx, `SELECT t.id, d.task_id IS NOT NULL, COALESCE(`+weekDate+` BETWEEN ? AND ?, 0)
		FROM tasks t LEFT JOIN day_plan d ON d.task_id = t.id AND d.user_id = ?
		WHERE `+isOpen+` AND `+vis+` AND `+onTheirList+`
		ORDER BY (d.task_id IS NOT NULL OR COALESCE(`+weekDate+` BETWEEN ? AND ?, 0)) DESC, `+focusOrder+` LIMIT 500`,
		slices.Concat([]any{from, to, person}, visArgs, []any{person, person, from, to}), func(r *sql.Rows) error {
			var id int64
			var p, d bool
			if err := r.Scan(&id, &p, &d); err != nil {
				return err
			}
			ids = append(ids, id)
			picked[id], byDate[id] = p, d
			return nil
		})
	if err != nil {
		return nil, false, err
	}
	nothing := !slices.ContainsFunc(ids, func(id int64) bool { return picked[id] || byDate[id] })
	tasks, err := s.loadLaneTasks(ctx, u, ids, core.Day(now), now)
	if err != nil {
		return nil, false, err
	}
	for i, id := range ids {
		if t, ok := tasks[id]; ok {
			t.Picked = picked[id] || (nothing && i < suggested)
			out = append(out, WeekTask{LaneTask: t, ByDate: byDate[id]})
		}
	}
	return out, nothing && len(out) > 0, nil
}

// suggested is how many tasks stand in for a week nobody has picked.
const suggested = 3

// weekDate is the date that decides whether a task falls in the week: its own,
// or else that of the task it is a step of.
const weekDate = `COALESCE(t.due_date, (SELECT m.due_date FROM tasks m WHERE m.id = t.parent_id))`

// weekSpan is the due dates that put a task in the week: from this Monday to
// six days ahead, so that next week's work shows before it starts.
func weekSpan(now time.Time) (from, to string) {
	return core.Day(now.AddDate(0, 0, -(int(now.Weekday())+6)%7)), core.Day(now.AddDate(0, 0, 6))
}

// Step is one open part of a task with a date.
type Step struct {
	ID      int64
	Title   string
	Minutes int
	Started bool
}

// Dated is a task due soon that still has steps to do.
type Dated struct {
	ID         int64
	Title, Due string
	Done, All  int
	Steps      []Step
}

// Deadlines is the main tasks due from today to a week ahead that u can see and
// that still have open subtasks, soonest first (at most limit).
func (s *Store) Deadlines(ctx context.Context, u *core.User, now time.Time, limit int) ([]Dated, error) {
	if !signedIn(u) {
		return nil, nil
	}
	vis, visArgs := Visible(u, "t")
	var out []Dated
	err := s.each(ctx, `SELECT t.id, t.title, t.due_date,
			(SELECT count(*) FROM tasks c WHERE c.parent_id = t.id AND c.status = 'done'),
			(SELECT count(*) FROM tasks c WHERE c.parent_id = t.id AND c.status <> 'archived')
		FROM tasks t WHERE t.parent_id IS NULL AND `+isOpen+` AND t.due_date BETWEEN ? AND ? AND `+vis+`
			AND EXISTS (SELECT 1 FROM tasks c WHERE c.parent_id = t.id
				AND c.status NOT IN ('done','archived'))
		ORDER BY t.due_date, t.priority = 0, t.priority, t.id LIMIT ?`,
		slices.Concat([]any{core.Day(now), core.Day(now.AddDate(0, 0, 7))}, visArgs, []any{limit}), func(r *sql.Rows) error {
			var d Dated
			if err := r.Scan(&d.ID, &d.Title, &d.Due, &d.Done, &d.All); err != nil {
				return err
			}
			out = append(out, d)
			return nil
		})
	if err != nil {
		return nil, err
	}
	for i := range out {
		err = s.each(ctx, `SELECT t.id, t.title, t.expected_minutes, t.status IN ('doing','review') FROM tasks t
			WHERE t.parent_id = ? AND `+isOpen+` AND `+vis+` ORDER BY t.id LIMIT 100`,
			slices.Concat([]any{out[i].ID}, visArgs), func(r *sql.Rows) error {
				var p Step
				if err := r.Scan(&p.ID, &p.Title, &p.Minutes, &p.Started); err != nil {
					return err
				}
				p.Title = strings.TrimSpace(p.Title)
				out[i].Steps = append(out[i].Steps, p)
				return nil
			})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
