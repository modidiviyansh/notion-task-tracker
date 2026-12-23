package home

import (
	"context"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

// The groups of My day, in order. A task is in the first one that fits it.
var groupNames = [...]string{"Late", "Today", "This week", "No date", "Later"}

type myTask struct {
	ID           int64
	Title        string
	Project      string
	Status       string
	Priority     int
	Due          string // "YYYY-MM-DD" or ""
	When         string // "3 days overdue", "Due today", "Due 5 Jan" or ""
	Overdue      bool
	Picked       bool
	ParentID     int64 // 0 for a top-level task
	ParentTitle  string
	CanBeStarted bool // not started yet
}

type group struct {
	Name  string
	Count int // on every page, not just this one
	Tasks []myTask
}

type weekDay struct {
	Label   string
	Minutes int
	Height  int // percent of the tallest bar
	Today   bool
}

type dayData struct {
	Groups            []group
	Open, Late, Today int // over every page

	Week       []weekDay
	Minutes    int
	Submission string // this week's timesheet: "", submitted, approved or rejected
	Away       []away
}

func (h *handler) myDay(ctx context.Context, u *core.User, now time.Time, page int) (d dayData, more bool, err error) {
	if more, err = h.myTasks(ctx, u, now, page, &d); err != nil {
		return d, false, err
	}
	if err = h.week(ctx, u, now, &d); err != nil {
		return d, false, err
	}
	d.Away, err = h.away(ctx, now)
	return d, more, err
}

// myTasks reads a page of the open tasks that are assigned to u or that u picked
// for the day. "Mine" means that, for leads too.
func (h *handler) myTasks(ctx context.Context, u *core.User, now time.Time, page int, d *dayData) (more bool, err error) {
	today := core.Day(now)
	vis, visArgs := store.Visible(u, "t")
	args := []any{today, today, core.Day(now.AddDate(0, 0, awayDays)), u.ID, u.ID, u.ID}
	args = append(append(args, visArgs...), core.PageSize+1, (page-1)*core.PageSize)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT m.grp, m.id, m.title, m.priority, COALESCE(m.due_date,''), m.status,
			m.picked, COALESCE(p.name,''), COALESCE(m.parent_id,0), COALESCE(up.title,''),
			count(*) OVER (PARTITION BY m.grp), count(*) OVER (),
			count(*) FILTER (WHERE m.grp = 0) OVER (), count(*) FILTER (WHERE m.grp = 1) OVER ()
		FROM (SELECT t.id, t.title, t.priority, t.due_date, t.status, t.project_id, t.parent_id,
				d.task_id IS NOT NULL AS picked,
				CASE WHEN t.due_date < ? THEN 0 WHEN t.due_date = ? OR d.task_id IS NOT NULL THEN 1
					WHEN t.due_date <= ? THEN 2 WHEN t.due_date IS NULL THEN 3 ELSE 4 END AS grp
			FROM tasks t LEFT JOIN day_plan d ON d.task_id = t.id AND d.user_id = ?
			WHERE t.id IN (SELECT task_id FROM task_assignees WHERE user_id = ?
					UNION SELECT task_id FROM day_plan WHERE user_id = ?)
				AND `+isOpen+` AND `+vis+`) m
		LEFT JOIN projects p ON p.id = m.project_id
		LEFT JOIN tasks up ON up.id = m.parent_id
		ORDER BY m.grp, m.due_date IS NULL, m.due_date, m.priority = 0, m.priority, m.id
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	shown := 0
	for rows.Next() {
		if shown++; shown > core.PageSize {
			more = true
			break
		}
		var t myTask
		var g, inGroup int
		if err := rows.Scan(&g, &t.ID, &t.Title, &t.Priority, &t.Due, &t.Status, &t.Picked, &t.Project,
			&t.ParentID, &t.ParentTitle, &inGroup, &d.Open, &d.Late, &d.Today); err != nil {
			return false, err
		}
		label, overdue, _ := store.DeliveryOf(t.Status, t.Due, "", today)
		switch {
		case overdue:
			t.When, t.Overdue = label, true
		case t.Due == today:
			t.When = "Due today"
		case t.Due != "":
			t.When = "Due " + core.FormatDate(t.Due, now)
		}
		t.CanBeStarted = t.Status == "backlog" || t.Status == "todo"
		if n := len(d.Groups); n == 0 || d.Groups[n-1].Name != groupNames[g] {
			d.Groups = append(d.Groups, group{Name: groupNames[g], Count: inGroup})
		}
		last := &d.Groups[len(d.Groups)-1]
		last.Tasks = append(last.Tasks, t)
	}
	return more, rows.Err()
}
