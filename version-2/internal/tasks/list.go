package tasks

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

type tabInfo struct {
	Tab                 store.Tab
	Label, Lead, Accent string
	Empty               string
	Key                 string // keyboard shortcut
	leadOnly            bool
}

var tabs = []tabInfo{
	{Tab: store.TabFocus, Label: "Focus", Lead: "Focus", Accent: "now.", Empty: "All caught up. Nothing is open.", Key: "1"},
	{Tab: store.TabMine, Label: "My work", Lead: "My", Accent: "work.", Empty: "All caught up. Nothing is waiting on you.", Key: "2"},
	{Tab: store.TabUpcoming, Label: "Upcoming", Lead: "Coming", Accent: "up.", Empty: "Nothing is due this day."},
	{Tab: store.TabSlipping, Label: "Slipping", Lead: "Catch these", Accent: "up.", Empty: "Nothing is slipping. Keep it up."},
	{Tab: store.TabUnowned, Label: "Needs an owner", Lead: "Needs an", Accent: "owner.", Empty: "Every open task has an owner.", leadOnly: true},
	{Tab: store.TabShipped, Label: "Shipped", Lead: "Shipped", Accent: "work.", Empty: "Nothing shipped yet. The first one is coming up."},
	{Tab: store.TabAll, Label: "All", Lead: "All", Accent: "tasks.", Empty: "No tasks yet. Press N to add the first one up."},
}

type tabLink struct {
	Label, URL, Key string
	Current         bool
}

type listData struct {
	Info     tabInfo
	Tabs     []tabLink
	Projects []store.Project
	People   []core.User // the person filter, for leads

	Search, Status, Month, Day string
	ProjectID, PersonID        int64
	PersonName                 string

	Tasks    []editable
	Pager    core.Pager
	Calendar *calendar

	ClearStatus, ClearPerson, MonthURL string
}

// keep builds a /tasks link that holds on to the project, person and search
// filters.
func keep(q url.Values, tab store.Tab) string {
	out := url.Values{"tab": {string(tab)}}
	for _, k := range []string{"q", "project", "person"} {
		// A task that needs an owner has nobody to filter by.
		if v := q.Get(k); v != "" && !(k == "person" && tab == store.TabUnowned) {
			out.Set(k, v)
		}
	}
	return "/tasks?" + out.Encode()
}

func without(q url.Values, key string) string {
	out := url.Values{}
	for k, v := range q {
		if k != key && k != "page" {
			out[k] = v
		}
	}
	return "/tasks?" + out.Encode()
}

func (f *feature) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	q := r.URL.Query()
	tab := store.Tab(q.Get("tab"))
	if tab == "" {
		tab = store.TabFocus
		if q.Get("q") != "" {
			tab = store.TabAll
		}
	}
	d := listData{
		Search: q.Get("q"), Status: q.Get("status"),
		ProjectID: number(q.Get("project")), PersonID: number(q.Get("person")),
	}
	for _, t := range tabs {
		if t.Tab == tab {
			d.Info = t
		}
		if !t.leadOnly || u.IsLead() {
			d.Tabs = append(d.Tabs, tabLink{Label: t.Label, URL: keep(q, t.Tab), Key: t.Key, Current: t.Tab == tab})
		}
	}
	switch {
	case d.Info.Tab == "":
		f.app.BadRequest(w, r, u, "There is no such tab.")
		return
	case d.Info.leadOnly && !u.IsLead():
		f.app.Forbidden(w, r, u)
		return
	}

	var err error
	if d.Projects, err = f.store.Projects(ctx, false); err != nil {
		f.fail(w, r, u, err)
		return
	}
	if d.PersonID != 0 {
		// Members are not told the names of people who have left.
		if p, err := f.store.UserByID(ctx, d.PersonID); err == nil && (p.Active || u.IsLead()) {
			d.PersonName = p.Name
		}
		d.ClearPerson = without(q, "person")
	}
	team, err := f.store.ActiveUsers(ctx)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	if u.IsLead() && tab != store.TabUnowned {
		d.People = team
		// Someone who has left stays chosen.
		if d.PersonName != "" && !slices.ContainsFunc(team, func(p core.User) bool { return p.ID == d.PersonID }) {
			d.People = append(slices.Clip(team), core.User{ID: d.PersonID, Name: d.PersonName})
		}
	}
	if d.Status != "" {
		d.ClearStatus = without(q, "status")
	}
	filter := store.Filter{
		Tab: tab, Search: d.Search, ProjectID: d.ProjectID, AssigneeID: d.PersonID, Status: d.Status,
		Page: core.PageNumber(r),
	}
	title := "UpTasks · " + d.Info.Label

	if tab == store.TabUpcoming {
		if d.Day = q.Get("day"); d.Day == "" {
			if d.Calendar, err = f.month(ctx, u, filter, q); err != nil {
				f.fail(w, r, u, err)
				return
			}
			d.Month = d.Calendar.Month
			f.views.Render(w, r, u, "list.html", core.Page{Title: title, Nav: "tasks", Data: d})
			return
		}
		day, err := core.ParseDay(d.Day)
		if err != nil {
			f.app.BadRequest(w, r, u, "Dates look like 2026-01-31.")
			return
		}
		filter.DueFrom, filter.DueTo = d.Day, d.Day
		d.MonthURL = keep(q, tab) + "&month=" + day.Format("2006-01")
	}

	tasks, more, err := f.store.List(ctx, u, filter)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	d.Tasks, d.Pager = editables(tasks, team, r.URL.RequestURI()), core.NewPager(r, more)
	f.views.Render(w, r, u, "list.html", core.Page{Title: title, Nav: "tasks", Data: d})
}

// Calendar.

const perCell = 4 // tasks shown in one day; the rest are a click away

type calItem struct {
	ID         int64
	Title      string
	Done, Late bool
	Urgent     bool
}

type calDay struct {
	Date, URL, Weekday, Short string
	Num, Total, More          int
	Outside, Today            bool
	Items                     []calItem
}

type calendar struct {
	Month, Label          string
	Prev, Next, ThisMonth string
	Days                  []calDay
	Total                 int // tasks due in the month itself
}

// month lays out the visible tasks by due date. One query, at most perCell rows
// a day, however many tasks there are.
func (f *feature) month(ctx context.Context, u *core.User, filter store.Filter, q url.Values) (*calendar, error) {
	today := f.app.Today()
	name := q.Get("month")
	if name == "" {
		name = today[:7]
	}
	first, err := time.Parse("2006-01", name)
	if err != nil || first.Year() < 2000 || first.Year() > 2100 {
		return nil, store.InputError("Months look like 2026-01.")
	}
	last := first.AddDate(0, 1, -1)
	from := first.AddDate(0, 0, -((int(first.Weekday()) + 6) % 7))
	to := last.AddDate(0, 0, (7-int(last.Weekday()))%7)

	vis, args := store.Visible(u, "t")
	where := []string{vis, `t.due_date >= ?`, `t.due_date <= ?`, `t.status <> 'archived'`}
	args = append(args, from.Format(time.DateOnly), to.Format(time.DateOnly))
	if filter.ProjectID != 0 {
		where, args = append(where, `t.project_id = ?`), append(args, filter.ProjectID)
	}
	if filter.AssigneeID != 0 {
		where = append(where, `EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id AND a.user_id = ?)`)
		args = append(args, filter.AssigneeID)
	}
	if filter.Status != "" {
		where, args = append(where, `t.status = ?`), append(args, filter.Status)
	}
	if search := strings.TrimSpace(filter.Search); search != "" {
		var key int64
		if ids := core.TaskRefs(strings.ToUpper(search)); len(ids) == 1 && strings.EqualFold(core.Key(ids[0]), search) {
			key = ids[0]
		}
		if match := core.FTSQuery(search); match != "" {
			where = append(where, `(t.id = ? OR t.id IN (SELECT rowid FROM tasks_fts WHERE tasks_fts MATCH ?))`)
			args = append(args, key, match)
		} else {
			where = append(where, `0`)
		}
	}
	rows, err := f.app.RDB.QueryContext(ctx, `SELECT id, title, status, priority, due_date, total FROM (
			SELECT t.id, t.title, t.status, t.priority, t.due_date,
				row_number() OVER (PARTITION BY t.due_date
					ORDER BY t.status = 'done', t.priority = 0, t.priority, t.id) AS n,
				count(*) OVER (PARTITION BY t.due_date) AS total
			FROM tasks t WHERE `+strings.Join(where, " AND ")+`
		) WHERE n <= `+strconv.Itoa(perCell)+` ORDER BY due_date, n`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := map[string][]calItem{}
	totals := map[string]int{}
	for rows.Next() {
		var it calItem
		var status, due string
		var priority, total int
		if err := rows.Scan(&it.ID, &it.Title, &status, &priority, &due, &total); err != nil {
			return nil, err
		}
		it.Done = status == "done"
		it.Late = !it.Done && due < today
		it.Urgent = priority == 1 && !it.Done
		items[due] = append(items[due], it)
		totals[due] = total
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	monthURL := func(m time.Time) string {
		return keep(q, store.TabUpcoming) + "&month=" + m.Format("2006-01")
	}
	c := &calendar{
		Month: name, Label: first.Format("January 2006"),
		Prev: monthURL(first.AddDate(0, -1, 0)), Next: monthURL(first.AddDate(0, 1, 0)),
		ThisMonth: keep(q, store.TabUpcoming),
	}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		date := day.Format(time.DateOnly)
		cell := calDay{
			Date: date, URL: keep(q, store.TabUpcoming) + "&day=" + date,
			Weekday: day.Format("Mon"), Short: day.Format("Jan"), Num: day.Day(),
			Outside: day.Month() != first.Month(), Today: date == today,
			Items: items[date], Total: totals[date],
		}
		cell.More = cell.Total - len(cell.Items)
		if !cell.Outside {
			c.Total += cell.Total
		}
		c.Days = append(c.Days, cell)
	}
	return c, nil
}
