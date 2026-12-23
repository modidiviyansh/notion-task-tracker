package home

import (
	"context"
	"database/sql"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	deskRequests = 10 // leave and weeks shown in "Needs you"; the rest are in their queues
	deskUnowned  = 5
	deskLate     = 10

	hasNoOwner = `NOT EXISTS (SELECT 1 FROM task_assignees n WHERE n.task_id = t.id)`
)

var kindLabels = map[string]string{"casual": "Casual", "sick": "Sick", "other": "Other"}

type askedLeave struct {
	ID           int64
	Name, Kind   string
	Start, End   string
	Half         bool
	Reason       string
	AlsoAwayThen string // names, or ""
}

type sentWeek struct {
	UserID      int64
	Name, Week  string
	SubmittedAt string
	Minutes     int
}

type teamTask struct {
	ID          int64
	Title       string
	Priority    int
	Due, When   string
	ParentID    int64
	ParentTitle string
	Owners      string // names, or ""
}

// workload is one row of "People", and the last row for tasks nobody has.
type workload struct {
	ID                      int64
	Name                    string
	Open, Late, Soon, Doing int
	Now                     []nowTask // the first of the tasks in progress
	Minutes                 int       // hours this week
	Away                    *away     // today or soon
}

// Others is how many tasks in progress are not named.
func (w workload) Others() int { return w.Doing - len(w.Now) }

type nowTask struct {
	ID    int64
	Title string
}

type teamData struct {
	Leave      []askedLeave
	LeaveCount int
	Weeks      []sentWeek
	WeekCount  int
	Unowned    []teamTask
	Owners     []core.User // for the owner pickers
	People     []workload
	Nobody     workload // unassigned tasks
	Late       []teamTask
	LateCount  int
}

// NeedsYou is how many things wait for this lead.
func (d teamData) NeedsYou() int { return d.LeaveCount + d.WeekCount + d.Nobody.Open }

// teamToday is for leads only; next decides that.
func (h *handler) teamToday(ctx context.Context, u *core.User, now time.Time, page int) (d teamData, more bool, err error) {
	if d.Leave, d.LeaveCount, err = h.askedLeave(ctx, u); err != nil {
		return d, false, err
	}
	if d.Weeks, d.WeekCount, err = h.sentWeeks(ctx, u); err != nil {
		return d, false, err
	}
	if d.People, d.Nobody, more, err = h.people(ctx, u, now, page); err != nil {
		return d, false, err
	}
	if d.Nobody.Open > 0 {
		if d.Unowned, _, err = h.teamTasks(ctx, u, now, hasNoOwner,
			`t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id`, deskUnowned); err != nil {
			return d, false, err
		}
		if d.Owners, err = h.store.ActiveUsers(ctx); err != nil {
			return d, false, err
		}
	}
	d.Late, d.LateCount, err = h.teamTasks(ctx, u, now, `t.due_date < ?`,
		`t.due_date, t.priority = 0, t.priority, t.id`, deskLate, core.Day(now))
	return d, more, err
}

// askedLeave is the pending leave u may decide, with who else is off then.
func (h *handler) askedLeave(ctx context.Context, u *core.User) (out []askedLeave, total int, err error) {
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT l.id, p.name, l.kind, l.start_date, l.end_date, l.half_day, l.reason,
			COALESCE((SELECT group_concat(o.name, ', ' ORDER BY o.name COLLATE NOCASE) FROM users o
				WHERE o.active = 1 AND o.id <> l.user_id AND EXISTS (SELECT 1 FROM leave_requests x
					WHERE x.user_id = o.id AND x.status = 'approved'
						AND x.start_date <= l.end_date AND x.end_date >= l.start_date)), ''),
			count(*) OVER ()
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'pending' AND `+may+`
		ORDER BY l.start_date, l.id LIMIT ?`, append(args, deskRequests)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var l askedLeave
		if err := rows.Scan(&l.ID, &l.Name, &l.Kind, &l.Start, &l.End, &l.Half, &l.Reason,
			&l.AlsoAwayThen, &total); err != nil {
			return nil, 0, err
		}
		l.Kind = kindLabels[l.Kind]
		out = append(out, l)
	}
	return out, total, rows.Err()
}

// sentWeeks is the submitted weeks u may decide.
func (h *handler) sentWeeks(ctx context.Context, u *core.User) (out []sentWeek, total int, err error) {
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT s.user_id, p.name, s.week_start, s.submitted_at,
			(SELECT COALESCE(sum(e.minutes),0) FROM time_entries e
				WHERE e.user_id = s.user_id AND e.day BETWEEN s.week_start AND date(s.week_start, '+6 days')),
			count(*) OVER ()
		FROM timesheets s JOIN users p ON p.id = s.user_id
		WHERE s.status = 'submitted' AND `+may+`
		ORDER BY s.week_start, p.name COLLATE NOCASE, s.user_id LIMIT ?`, append(args, deskRequests)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var s sentWeek
		if err := rows.Scan(&s.UserID, &s.Name, &s.Week, &s.SubmittedAt, &s.Minutes, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, s)
	}
	return out, total, rows.Err()
}

// teamTasks is the first open tasks that match cond, and how many match.
// cond and order are SQL written here, never input.
func (h *handler) teamTasks(ctx context.Context, u *core.User, now time.Time, cond, order string, limit int,
	condArgs ...any) (out []teamTask, total int, err error) {
	vis, args := store.Visible(u, "t")
	args = append(append(args, condArgs...), limit)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT t.id, t.title, t.priority, COALESCE(t.due_date,''), t.status,
			COALESCE(t.parent_id,0), COALESCE(up.title,''),
			COALESCE((SELECT group_concat(p.name, ', ' ORDER BY p.name COLLATE NOCASE)
				FROM task_assignees a JOIN users p ON p.id = a.user_id WHERE a.task_id = t.id), ''),
			count(*) OVER ()
		FROM tasks t LEFT JOIN tasks up ON up.id = t.parent_id
		WHERE `+vis+` AND `+isOpen+` AND `+cond+`
		ORDER BY `+order+` LIMIT ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	today := core.Day(now)
	for rows.Next() {
		var t teamTask
		var status string
		if err := rows.Scan(&t.ID, &t.Title, &t.Priority, &t.Due, &status, &t.ParentID, &t.ParentTitle,
			&t.Owners, &total); err != nil {
			return nil, 0, err
		}
		if label, overdue, _ := store.DeliveryOf(status, t.Due, "", today); overdue {
			t.When = label
		} else if t.Due != "" {
			t.When = "Due " + core.FormatDate(t.Due, now)
		}
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// people is a page of the active people with their load, and the load that is
// nobody's.
func (h *handler) people(ctx context.Context, u *core.User, now time.Time, page int) (out []workload, nobody workload, more bool, err error) {
	today, soon := core.Day(now), core.Day(now.AddDate(0, 0, awayDays))
	start := monday(now)
	vis, visArgs := store.Visible(u, "t")
	const counts = `count(t.id), count(t.id) FILTER (WHERE t.due_date < ?),
		count(t.id) FILTER (WHERE t.due_date BETWEEN ? AND ?), count(t.id) FILTER (WHERE t.status = 'doing')`

	args := []any{today, today, soon, core.Day(start), core.Day(start.AddDate(0, 0, 6))}
	args = append(append(args, visArgs...), core.PageSize+1, (page-1)*core.PageSize)
	err = h.each(ctx, `SELECT p.id, p.name, `+counts+`,
			(SELECT COALESCE(sum(e.minutes),0) FROM time_entries e WHERE e.user_id = p.id AND e.day BETWEEN ? AND ?)
		FROM users p
		LEFT JOIN task_assignees a ON a.user_id = p.id
		LEFT JOIN tasks t ON t.id = a.task_id AND `+isOpen+` AND `+vis+`
		WHERE p.active = 1
		GROUP BY p.id ORDER BY p.name COLLATE NOCASE, p.id LIMIT ? OFFSET ?`, args, func(rows *sql.Rows) error {
		var w workload
		err := rows.Scan(&w.ID, &w.Name, &w.Open, &w.Late, &w.Soon, &w.Doing, &w.Minutes)
		out = append(out, w)
		return err
	})
	if err != nil {
		return nil, nobody, false, err
	}
	if len(out) > core.PageSize {
		out, more = out[:core.PageSize], true
	}

	args = append([]any{today, today, soon}, visArgs...)
	if err := h.app.RDB.QueryRowContext(ctx, `SELECT `+counts+` FROM tasks t
		WHERE `+vis+` AND `+isOpen+` AND `+hasNoOwner, args...).
		Scan(&nobody.Open, &nobody.Late, &nobody.Soon, &nobody.Doing); err != nil {
		return nil, nobody, false, err
	}

	doing := map[int64][]nowTask{}
	err = h.each(ctx, `SELECT user_id, id, title FROM (
			SELECT a.user_id, t.id, t.title, row_number() OVER (PARTITION BY a.user_id
				ORDER BY t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id) AS n
			FROM tasks t JOIN task_assignees a ON a.task_id = t.id
			WHERE t.status = 'doing' AND `+vis+`)
		WHERE n <= 2 ORDER BY user_id, n`, visArgs, func(rows *sql.Rows) error {
		var person int64
		var t nowTask
		err := rows.Scan(&person, &t.ID, &t.Title)
		doing[person] = append(doing[person], t)
		return err
	})
	if err != nil {
		return nil, nobody, false, err
	}

	leave, err := h.away(ctx, now)
	if err != nil {
		return nil, nobody, false, err
	}
	first := map[int64]*away{} // the list starts with the earliest
	for i := range leave {
		if first[leave[i].UserID] == nil {
			first[leave[i].UserID] = &leave[i]
		}
	}
	for i := range out {
		out[i].Now, out[i].Away = doing[out[i].ID], first[out[i].ID]
	}
	return out, nobody, more, nil
}

// each runs a query and hands over every row.
func (h *handler) each(ctx context.Context, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := h.app.RDB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
