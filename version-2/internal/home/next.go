package home

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	nextTasks   = 8 // rows of "urgent and due" on UpNext
	nextNotices = 3
	awayDays    = 7      // how far ahead "who is away" looks
	fullDay     = 8 * 60 // the height of the week's bars, unless a day is longer
)

type dueTask struct {
	ID       int64
	Title    string
	Project  string
	Priority int
	When     string // "3 days overdue", "Due today", "Due 5 Jan" or ""
	Overdue  bool
}

type weekDay struct {
	Label   string
	Minutes int
	Height  int // percent of the tallest bar
	Today   bool
}

type away struct {
	Name, Start, End string
	Half, Today      bool
}

type nextData struct {
	Date, Greeting, FirstName string

	Tasks     []dueTask
	TaskCount int // all urgent and due tasks, shown or not

	Notices     []notice
	MoreNotices bool

	Week       []weekDay
	Minutes    int
	Submission string // this week's timesheet: "", submitted, approved or rejected

	Away  []away
	Links []link
}

// greeting goes by the clock in India.
func greeting(hour int) string {
	switch {
	case hour < 5:
		return "Up late"
	case hour < 12:
		return "Good morning"
	case hour < 17:
		return "Good afternoon"
	}
	return "Good evening"
}

// monday is the first day of t's week.
func monday(t time.Time) time.Time {
	return t.AddDate(0, 0, -(int(t.Weekday())+6)%7)
}

func (h *handler) next(w http.ResponseWriter, r *http.Request, u *core.User) {
	d, err := h.nextData(r.Context(), u)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "next.html", core.Page{Title: "UpNext", Nav: "next", Data: d})
}

func (h *handler) nextData(ctx context.Context, u *core.User) (nextData, error) {
	now := h.app.Now().In(h.app.IST)
	d := nextData{
		Date:     now.Format("Monday, 2 January"),
		Greeting: greeting(now.Hour()),
	}
	if words := strings.Fields(u.Name); len(words) > 0 {
		d.FirstName = words[0]
	}
	var err error
	if d.Tasks, d.TaskCount, err = h.dueTasks(ctx, u); err != nil {
		return d, err
	}
	if d.Notices, err = h.noticeList(ctx, false, nextNotices+1, 0); err != nil {
		return d, err
	}
	if len(d.Notices) > nextNotices {
		d.Notices, d.MoreNotices = d.Notices[:nextNotices], true
	}
	if err = h.week(ctx, u, now, &d); err != nil {
		return d, err
	}
	if d.Away, err = h.away(ctx, now); err != nil {
		return d, err
	}
	d.Links, err = h.linkList(ctx)
	return d, err
}

// dueTasks are the open tasks assigned to u that are urgent, due today or
// overdue. "Mine" means assigned, for admins too.
func (h *handler) dueTasks(ctx context.Context, u *core.User) ([]dueTask, int, error) {
	today := h.app.Today()
	vis, visArgs := store.Visible(u, "t")
	args := append([]any{u.ID}, visArgs...)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT t.id, t.title, t.priority, COALESCE(t.due_date,''), t.status,
			COALESCE(p.name,''), count(*) OVER ()
		FROM task_assignees m
		JOIN tasks t ON t.id = m.task_id
		LEFT JOIN projects p ON p.id = t.project_id
		WHERE m.user_id = ? AND `+vis+` AND t.status IN ('backlog','todo','doing','review')
			AND (t.priority = 1 OR t.due_date <= ?)
		ORDER BY t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id
		LIMIT ?`, append(args, today, nextTasks)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []dueTask
	total := 0
	now := h.app.Now()
	for rows.Next() {
		var t dueTask
		var due, status string
		if err := rows.Scan(&t.ID, &t.Title, &t.Priority, &due, &status, &t.Project, &total); err != nil {
			return nil, 0, err
		}
		label, overdue, _ := store.DeliveryOf(status, due, "", today)
		switch {
		case overdue:
			t.When, t.Overdue = label, true
		case due == today:
			t.When = "Due today"
		case due != "":
			t.When = "Due " + core.FormatDate(due, now)
		}
		out = append(out, t)
	}
	return out, total, rows.Err()
}

// week fills in u's own hours for the current week, Monday to Sunday.
func (h *handler) week(ctx context.Context, u *core.User, now time.Time, d *nextData) error {
	start := monday(now)
	minutes := map[string]int{}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM time_entries
		WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`,
		u.ID, core.Day(start), core.Day(start.AddDate(0, 0, 6)))
	if err != nil {
		return err
	}
	defer rows.Close()
	tallest := fullDay
	for rows.Next() {
		var day string
		var m int
		if err := rows.Scan(&day, &m); err != nil {
			return err
		}
		minutes[day] = m
		d.Minutes += m
		tallest = max(tallest, m)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	today := core.Day(now)
	for i := range 7 {
		day := start.AddDate(0, 0, i)
		key := core.Day(day)
		d.Week = append(d.Week, weekDay{
			Label: day.Format("Mon"), Minutes: minutes[key],
			Height: minutes[key] * 100 / tallest, Today: key == today,
		})
	}
	err = h.app.RDB.QueryRowContext(ctx, `SELECT status FROM timesheets WHERE user_id = ? AND week_start = ?`,
		u.ID, core.Day(start)).Scan(&d.Submission)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return err
}

// away lists approved leave from today to a week ahead. Everyone sees it, so it
// reads names and dates only: never the kind or the reason.
func (h *handler) away(ctx context.Context, now time.Time) ([]away, error) {
	today := core.Day(now)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT p.name, l.start_date, l.end_date, l.half_day
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'approved' AND p.active = 1 AND l.end_date >= ? AND l.start_date <= ?
		ORDER BY l.start_date, p.name COLLATE NOCASE, l.id LIMIT 50`,
		today, core.Day(now.AddDate(0, 0, awayDays)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []away
	for rows.Next() {
		var a away
		if err := rows.Scan(&a.Name, &a.Start, &a.End, &a.Half); err != nil {
			return nil, err
		}
		a.Today = a.Start <= today
		out = append(out, a)
	}
	return out, rows.Err()
}

// done is the one-click Done on UpNext. The store decides whether u may.
func (h *handler) done(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	err := h.store.SetStatus(r.Context(), u, id, "done")
	var bad store.InputError
	switch {
	case errors.Is(err, store.ErrNotFound):
		h.app.NotFound(w, r, u)
	case errors.As(err, &bad):
		h.redirect(w, r, "/", "error", string(bad))
	case err != nil:
		h.app.ServerError(w, r, err)
	default:
		h.redirect(w, r, "/", "ok", "UP-"+strconv.FormatInt(id, 10)+" is done. Nice one.")
	}
}
