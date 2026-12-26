package analytics

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	weeks       = 8  // the window for every hours figure
	topTasks    = 10 // tasks named under "hours by task"; the rest are one row
	topProjects = 50
)

// bar is one row of a bar chart.
type bar struct {
	Label string
	Value int
	Task  int64  // links the label to the task, when the viewer may see it
	Tone  string // "", "ok", "bad" or "muted"
	Note  string // added to the tooltip
}

// chart is a set of bars drawn to one scale.
type chart struct {
	Rows    []bar
	Max     int
	Total   int
	Hours   bool // values are minutes
	Percent bool // values are shares of 100
}

func newChart(hours bool, rows []bar) chart {
	c := chart{Rows: rows, Hours: hours}
	for _, r := range rows {
		c.Max = max(c.Max, r.Value)
		c.Total += r.Value
	}
	return c
}

// record is how finished work met its dates.
type record struct {
	Shipped, Rate int
	HasRate       bool // false until something with a due date is finished
}

func recordOf(c store.Counts) record {
	return record{Shipped: c.OnTime + c.Late + c.NoDueDate, Rate: c.OnTimeRate(), HasRate: c.OnTime+c.Late > 0}
}

type personal struct {
	Counts store.Counts // of the tasks assigned to the viewer
	Record record
	Weeks  chart // hours per week, oldest first
	Tasks  chart // hours per task, most first
}

type person struct {
	Name                      string
	Active                    bool
	Open, Slipping            int
	OnTime, Late, ShippedWeek int
	Week, Window              int // minutes this week and over the window
}

type team struct {
	Counts     store.Counts
	Record     record
	Priorities chart
	Delivery   chart
	People     []person
	Workload   chart // open tasks per person
	Hours      chart // minutes per person
	Projects   chart // minutes per project
	Meetings   chart // share of each week's time in standups and meetings; Total is all minutes
	Pager      core.Pager
}

type data struct {
	Weeks int
	Own   personal
	Team  *team // admins only
}

// window is the first and last day of the last eight weeks, ending with this
// one, and the Monday that starts this week.
func (h *handler) window() (from, to, thisWeek time.Time) {
	now := h.app.Now().In(h.app.IST)
	thisWeek = time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, h.app.IST)
	return thisWeek.AddDate(0, 0, -7*(weeks-1)), thisWeek.AddDate(0, 0, 6), thisWeek
}

func (h *handler) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	d := data{Weeks: weeks}
	var err error
	if d.Own, err = h.personal(ctx, u); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	if u.IsLead() {
		t, err := h.team(ctx, u, core.PageNumber(r))
		if err != nil {
			h.app.ServerError(w, r, err)
			return
		}
		t.Pager = core.NewPager(r, len(t.People) > core.PageSize)
		t.People = t.People[:min(len(t.People), core.PageSize)]
		var open, hours []bar
		for _, p := range t.People {
			open = append(open, bar{Label: p.Name, Value: p.Open})
			hours = append(hours, bar{Label: p.Name, Value: p.Window})
		}
		t.Workload, t.Hours = newChart(false, open), newChart(true, hours)
		d.Team = &t
	}
	h.views.Render(w, r, u, "analytics.html", core.Page{Title: "Uplytics", Nav: "analytics", Data: d})
}

// each runs a query on the readers and scans every row.
func (h *handler) each(ctx context.Context, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := h.app.RDB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// weekRows is one empty bar per week of the window, oldest first, and which bar
// each day belongs to.
func (h *handler) weekRows() ([]bar, map[string]int) {
	from, _, thisWeek := h.window()
	rows := make([]bar, weeks)
	index := map[string]int{} // day -> week
	for i := range rows {
		start := from.AddDate(0, 0, 7*i)
		rows[i].Label = start.Format("2 Jan")
		if start.Equal(thisWeek) {
			rows[i].Label = "This week"
		}
		for d := range 7 {
			index[core.Day(start.AddDate(0, 0, d))] = i
		}
	}
	return rows, index
}

// personal is the viewer's own numbers and nobody else's.
func (h *handler) personal(ctx context.Context, u *core.User) (personal, error) {
	var p personal
	var err error
	if p.Counts, err = h.store.Counts(ctx, u, store.Filter{AssigneeID: u.ID}); err != nil {
		return p, err
	}
	p.Record = recordOf(p.Counts)

	from, to, _ := h.window()
	rows, index := h.weekRows()
	err = h.each(ctx, func(r *sql.Rows) error {
		var day string
		var minutes int
		if err := r.Scan(&day, &minutes); err != nil {
			return err
		}
		if i, ok := index[day]; ok {
			rows[i].Value += minutes
		}
		return nil
	}, `SELECT day, sum(minutes) FROM all_time WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`,
		u.ID, core.Day(from), core.Day(to))
	if err != nil {
		return p, err
	}
	p.Weeks = newChart(true, rows)

	// Hours stay with the person, but a task they can no longer see gives up
	// neither its title nor its key: it counts under "Other tasks".
	vis, visArgs := store.Visible(u, "t")
	var tasks []bar
	other := 0
	err = h.each(ctx, func(r *sql.Rows) error {
		var b bar
		if err := r.Scan(&b.Task, &b.Label, &b.Value); err != nil {
			return err
		}
		if b.Task == 0 || len(tasks) == topTasks {
			other += b.Value
		} else {
			tasks = append(tasks, b)
		}
		return nil
	}, `SELECT x.id, COALESCE(t.title,''), sum(x.minutes) FROM (
			SELECT CASE WHEN `+vis+` THEN t.id ELSE 0 END AS id, e.minutes
			FROM time_entries e JOIN tasks t ON t.id = e.task_id
			WHERE e.user_id = ? AND e.day BETWEEN ? AND ?
		) x LEFT JOIN tasks t ON t.id = x.id
		GROUP BY x.id ORDER BY sum(x.minutes) DESC, x.id`,
		append(visArgs, u.ID, core.Day(from), core.Day(to))...)
	if err != nil {
		return p, err
	}
	if other > 0 {
		tasks = append(tasks, bar{Label: "Other tasks", Value: other, Tone: "muted"})
	}
	p.Tasks = newChart(true, tasks)
	return p, nil
}

// team is everyone's numbers. Call it for leads only.
func (h *handler) team(ctx context.Context, u *core.User, page int) (team, error) {
	var t team
	var err error
	if !u.IsLead() {
		return t, store.ErrForbidden
	}
	if t.Counts, err = h.store.Counts(ctx, u, store.Filter{}); err != nil {
		return t, err
	}
	t.Record = recordOf(t.Counts)

	var priorities []bar
	for _, p := range []int{1, 2, 3, 4, 0} {
		label := core.PriorityLabel(p)
		if p == 0 {
			label = "No priority"
		}
		priorities = append(priorities, bar{Label: label, Value: t.Counts.ByPriority[p]})
	}
	t.Priorities = newChart(false, priorities)
	t.Delivery = newChart(false, []bar{
		{Label: "On time", Value: t.Counts.OnTime, Tone: "ok"},
		{Label: "Late", Value: t.Counts.Late, Tone: "bad"},
		{Label: "No due date", Value: t.Counts.NoDueDate, Tone: "muted"},
	})

	from, to, thisWeek := h.window()
	today := h.app.Today()
	vis, visArgs := store.Visible(u, "t")
	// The same meanings as store.Counts: open, and the India date of finishing.
	const open = `t.status IN ('backlog','todo','doing','review')`
	const doneDay = `date(t.completed_at, '+330 minutes')`
	args := []any{today, core.Stamp(thisWeek)}
	args = append(args, visArgs...)
	args = append(args, core.Day(thisWeek), core.Day(from), core.Day(to), core.PageSize+1, (page-1)*core.PageSize)
	// Deactivated people stay listed while they still hold open work or recent
	// hours.
	err = h.each(ctx, func(r *sql.Rows) error {
		var p person
		if err := r.Scan(&p.Name, &p.Active, &p.Open, &p.Slipping, &p.OnTime, &p.Late, &p.ShippedWeek,
			&p.Week, &p.Window); err != nil {
			return err
		}
		t.People = append(t.People, p)
		return nil
	}, `WITH work AS (
			SELECT a.user_id,
				count(*) FILTER (WHERE `+open+`) AS open,
				count(*) FILTER (WHERE `+open+` AND t.due_date < ?) AS slipping,
				count(*) FILTER (WHERE t.completed_at IS NOT NULL AND `+doneDay+` <= t.due_date) AS on_time,
				count(*) FILTER (WHERE t.completed_at IS NOT NULL AND `+doneDay+` > t.due_date) AS late,
				count(*) FILTER (WHERE t.completed_at >= ?) AS shipped_week
			FROM task_assignees a JOIN tasks t ON t.id = a.task_id
			WHERE `+vis+`
			GROUP BY a.user_id
		), logged AS (
			SELECT user_id, sum(CASE WHEN day >= ? THEN minutes ELSE 0 END) AS week, sum(minutes) AS total
			FROM all_time WHERE day BETWEEN ? AND ? GROUP BY user_id
		)
		SELECT p.name, p.active, COALESCE(w.open,0), COALESCE(w.slipping,0), COALESCE(w.on_time,0), COALESCE(w.late,0),
			COALESCE(w.shipped_week,0), COALESCE(l.week,0), COALESCE(l.total,0)
		FROM users p
		LEFT JOIN work w ON w.user_id = p.id
		LEFT JOIN logged l ON l.user_id = p.id
		WHERE p.active = 1 OR w.open > 0 OR l.total > 0
		ORDER BY p.active DESC, p.name COLLATE NOCASE, p.id
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return t, err
	}

	// Task time counts under the task's project; other time only when it names one.
	var projects []bar
	err = h.each(ctx, func(r *sql.Rows) error {
		var b bar
		if err := r.Scan(&b.Label, &b.Value); err != nil {
			return err
		}
		projects = append(projects, b)
		return nil
	}, `SELECT COALESCE(pr.name, 'No project'), sum(a.minutes)
		FROM all_time a
		LEFT JOIN tasks t ON t.id = a.task_id
		LEFT JOIN projects pr ON pr.id = a.project_id
		WHERE a.day BETWEEN ? AND ?
			AND (a.task_id IS NULL AND a.project_id IS NOT NULL OR a.task_id IS NOT NULL AND `+vis+`)
		GROUP BY pr.id ORDER BY sum(a.minutes) DESC, pr.name LIMIT ?`,
		append(append([]any{core.Day(from), core.Day(to)}, visArgs...), topProjects)...)
	if err != nil {
		return t, err
	}
	t.Projects = newChart(true, projects)
	t.Meetings, err = h.meetings(ctx)
	return t, err
}

// meetings is, week by week, how much of everyone's time went into standups and
// meetings. Call it for leads only.
func (h *handler) meetings(ctx context.Context) (chart, error) {
	from, to, _ := h.window()
	rows, index := h.weekRows()
	c := chart{Rows: rows, Max: 100, Percent: true}
	all, met := make([]int, weeks), make([]int, weeks)
	err := h.each(ctx, func(r *sql.Rows) error {
		var day string
		var minutes, meeting int
		if err := r.Scan(&day, &minutes, &meeting); err != nil {
			return err
		}
		if i, ok := index[day]; ok {
			all[i] += minutes
			met[i] += meeting
			c.Total += minutes
		}
		return nil
	}, `SELECT day, sum(minutes), sum(CASE WHEN kind IN ('standup','meeting') THEN minutes ELSE 0 END)
		FROM all_time WHERE day BETWEEN ? AND ? GROUP BY day`, core.Day(from), core.Day(to))
	for i := range c.Rows {
		if all[i] > 0 {
			c.Rows[i].Value = (met[i]*100 + all[i]/2) / all[i]
			c.Rows[i].Note = core.FormatMinutes(met[i]) + " of " + core.FormatMinutes(all[i])
		} else {
			c.Rows[i].Note = "nothing logged"
		}
	}
	return c, err
}
