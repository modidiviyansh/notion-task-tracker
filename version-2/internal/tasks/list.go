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
	{Tab: store.TabFocus, Label: "Open", Lead: "Up", Accent: "Projects", Empty: "All caught up. Nothing is open.", Key: "1"},
	{Tab: store.TabMine, Label: "Mine", Lead: "My", Accent: "work.", Empty: "All caught up. Nothing is waiting on you.", Key: "2"},
	{Tab: store.TabUpcoming, Label: "Upcoming", Lead: "Coming", Accent: "up.", Empty: "Nothing is due this day."},
	{Tab: store.TabSlipping, Label: "Slipping", Lead: "Catch these", Accent: "up.", Empty: "Nothing is slipping. Keep it up."},
	{Tab: store.TabUnowned, Label: "Needs an owner", Lead: "Needs an", Accent: "owner.", Empty: "Every open task has an owner.", leadOnly: true},
	{Tab: store.TabShipped, Label: "Completed", Lead: "Completed", Accent: "work.", Empty: "Nothing completed yet. The first one is coming up."},
	{Tab: store.TabAll, Label: "All", Lead: "All", Accent: "tasks.", Empty: "No tasks yet. Press N to add the first one up."},
}

type navLink struct {
	Label, URL string
	Current    bool
}

type taskGroup struct {
	Name      string
	ProjectID int64
	PctDone   int
	Open      int
	Late      int
	IsLate    bool
	Count     int // tasks in the group, not counting ones shown only for their subtasks
	HasStats  bool
	Done      int
	ShowDone  bool // a person's group also says how many are completed
	Tasks     []editable
}

type listData struct {
	Info       tabInfo
	Tabs       []navLink
	Views      []navLink
	States     []navLink // Open, Completed, All
	GroupLinks []navLink
	Projects   []store.Project
	People     []core.User    // the person filter, for leads
	Owners     []store.Person // active team, for bulk bar

	View, Group, Here          string
	Search, Status, Month, Day string
	ProjectID, PersonID        int64
	PersonName                 string
	RunningProjects, TotalOpen int
	TotalDone                  int
	FilterCount                int

	Groups   []taskGroup
	HasTasks bool
	HasTree  bool // some row has subtasks to open
	Pager    core.Pager
	Calendar *calendar

	ClearStatus, ClearPerson, ClearAll, MonthURL string
}

// keep builds a /tasks link that holds on to the project, person and search
// filters.
func keep(q url.Values, tab store.Tab) string {
	out := url.Values{"tab": {string(tab)}}
	for _, k := range []string{"q", "project", "person", "view"} {
		if v := q.Get(k); v != "" && !(k == "person" && tab == store.TabUnowned) {
			out.Set(k, v)
		}
	}
	return "/tasks?" + out.Encode()
}

func withQuery(q url.Values, overrides map[string]string, drop ...string) string {
	out := url.Values{}
	for k, v := range q {
		if k == "page" || slices.Contains(drop, k) {
			continue
		}
		out[k] = slices.Clone(v)
	}
	for k, v := range overrides {
		if v == "" {
			out.Del(k)
		} else {
			out.Set(k, v)
		}
	}
	if len(out) == 0 {
		return "/tasks"
	}
	return "/tasks?" + out.Encode()
}

func without(q url.Values, key string) string {
	return withQuery(q, nil, key)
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

	view := q.Get("view")
	if !u.IsLead() || tab == store.TabMine {
		view = "mine"
	} else if view != "mine" {
		view = "team"
	}
	if tab == store.TabUnowned {
		view = "team"
	}

	group := q.Get("group")
	switch group {
	case "", "project", "due", "person":
	default:
		f.app.BadRequest(w, r, u, "There is no such group.")
		return
	}
	if group == "" {
		switch tab {
		case store.TabFocus, store.TabMine, store.TabSlipping, store.TabUnowned:
			group = "project"
		case store.TabShipped, store.TabAll:
			// A lead reviews the team person by person.
			if view == "team" && q.Get("q") == "" {
				group = "person"
			}
		}
	}

	d := listData{
		View: view, Group: group, Here: r.URL.RequestURI(),
		Search: q.Get("q"), Status: q.Get("status"),
		ProjectID: number(q.Get("project")), PersonID: number(q.Get("person")),
	}

	for _, t := range tabs {
		if t.Tab == tab {
			d.Info = t
		}
		if !t.leadOnly || u.IsLead() {
			switch t.Tab {
			case store.TabMine, store.TabFocus, store.TabShipped, store.TabAll:
				continue // Mine is in the view switch, the rest in the status switch
			}
			d.Tabs = append(d.Tabs, navLink{Label: t.Label, URL: keep(q, t.Tab), Current: t.Tab == tab})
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

	stateQ := url.Values{}
	for k, v := range q {
		stateQ[k] = v
	}
	if view == "mine" && u.IsLead() {
		stateQ.Set("view", "mine")
	}
	for _, t := range []store.Tab{store.TabFocus, store.TabShipped, store.TabAll} {
		label := map[store.Tab]string{store.TabFocus: "Open", store.TabShipped: "Completed", store.TabAll: "All"}[t]
		d.States = append(d.States, navLink{Label: label, URL: keep(stateQ, t),
			Current: tab == t || t == store.TabFocus && tab == store.TabMine})
	}

	// View switch: Mine | Team | Board (members: Mine | Board).
	boardQ := url.Values{}
	if d.ProjectID != 0 {
		boardQ.Set("project", strconv.FormatInt(d.ProjectID, 10))
	}
	if d.PersonID != 0 {
		boardQ.Set("person", strconv.FormatInt(d.PersonID, 10))
	}
	if view == "mine" && u.IsLead() {
		boardQ.Set("view", "mine")
	}
	boardURL := "/board"
	if len(boardQ) > 0 {
		boardURL += "?" + boardQ.Encode()
	}
	if u.IsLead() {
		mineTab := string(tab)
		if tab == store.TabMine || tab == store.TabUpcoming {
			mineTab = ""
		}
		teamTab := string(tab)
		if tab == store.TabMine || tab == store.TabUpcoming {
			teamTab = ""
		}
		d.Views = []navLink{
			{Label: "Mine", URL: withQuery(q, map[string]string{"view": "mine", "tab": mineTab}, "person", "month", "day"), Current: view == "mine"},
			{Label: "Team", URL: withQuery(q, map[string]string{"view": "", "tab": teamTab}, "month", "day"), Current: view == "team"},
			{Label: "Board", URL: boardURL, Current: false},
		}
	} else {
		d.Views = []navLink{
			{Label: "Mine", URL: withQuery(q, map[string]string{"view": ""}, "month", "day"), Current: true},
			{Label: "Board", URL: boardURL, Current: false},
		}
	}

	for _, g := range []struct{ key, label string }{
		{"project", "Project"},
		{"due", "Due date"},
		{"person", "Person"},
	} {
		d.GroupLinks = append(d.GroupLinks, navLink{
			Label:   g.label,
			URL:     withQuery(q, map[string]string{"group": g.key}),
			Current: group == g.key,
		})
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
	d.Owners = make([]store.Person, len(team))
	for i, p := range team {
		d.Owners[i] = store.Person{ID: p.ID, Name: p.Name}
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

	if d.Search != "" {
		d.FilterCount++
	}
	if d.ProjectID != 0 {
		d.FilterCount++
	}
	if d.PersonID != 0 {
		d.FilterCount++
	}
	if d.Status != "" {
		d.FilterCount++
	}
	switch tab {
	case store.TabUpcoming, store.TabSlipping, store.TabUnowned:
		d.FilterCount++
	}
	if d.FilterCount > 0 {
		d.ClearAll = withQuery(url.Values{}, map[string]string{"view": q.Get("view"), "group": q.Get("group")})
	}

	filter := store.Filter{
		Tab: tab, Search: d.Search, ProjectID: d.ProjectID, AssigneeID: d.PersonID, Status: d.Status,
		Page: core.PageNumber(r),
	}
	// A member's list starts with what is on them. History, search and filters
	// cover all they may see, including work they gave to someone else.
	wide := !u.IsLead() && tab != store.TabMine &&
		(tab == store.TabAll || tab == store.TabShipped || d.Search != "" || d.Status != "" || d.ProjectID != 0)
	if view == "mine" && filter.AssigneeID == 0 && !wide {
		if filter.Tab == store.TabFocus {
			filter.Tab = store.TabMine
		} else if filter.Tab != store.TabMine {
			filter.AssigneeID = u.ID
		}
	}

	title := "UpProjects"
	if tab != store.TabFocus && tab != store.TabMine {
		title = "UpProjects · " + d.Info.Label
	}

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

	stats, err := f.store.ProjectStats(ctx, u, filter)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	for pid, st := range stats {
		d.TotalOpen += st.Open
		d.TotalDone += st.Done
		if pid != 0 && st.Open > 0 {
			d.RunningProjects++
		}
	}

	branches, more, err := f.store.ListTree(ctx, u, filter, group)
	if err != nil {
		f.fail(w, r, u, err)
		return
	}
	d.HasTasks = len(branches) > 0
	d.Pager = core.NewPager(r, more)

	var people map[int64]store.ProjectCounts
	if group == "person" {
		if people, err = f.store.PersonStats(ctx, u, filter); err != nil {
			f.fail(w, r, u, err)
			return
		}
	}

	rows := rowMaker{
		team: team, here: d.Here,
		showProject: group != "project",
		showShipped: tab == store.TabShipped || tab == store.TabAll, // finished rows say when
		openTab:     tab == store.TabFocus || tab == store.TabMine,
		unfold:      d.Search != "",
	}
	buckets := map[int]string{}
	if group == "due" {
		buckets = dueBuckets(branches, f.app.Today())
	}
	for i, b := range branches {
		name, projectID := "", int64(0)
		// The group is named by a task that is really in it.
		member := b.Task
		if b.Context && len(b.Subtasks) > 0 {
			member = b.Subtasks[0]
		}
		switch group {
		case "project":
			name, projectID = member.ProjectName, member.ProjectID
			if projectID == 0 {
				name = "No project"
			}
		case "person":
			name = "No owner"
			if len(member.Assignees) > 0 {
				name = member.Assignees[0].Name
			}
		case "due":
			name = buckets[i]
		}
		if n := len(d.Groups); n == 0 || d.Groups[n-1].Name != name || d.Groups[n-1].ProjectID != projectID {
			g := taskGroup{Name: name, ProjectID: projectID, IsLate: name == "Late" && group == "due"}
			switch group {
			case "project":
				st := stats[projectID]
				g.HasStats, g.PctDone, g.Open, g.Late = true, st.PctDone(), st.Open, st.Late
			case "person":
				st := people[b.Group]
				g.HasStats, g.ShowDone, g.Open, g.Done, g.Late = true, true, st.Open, st.Done, st.Late
			}
			d.Groups = append(d.Groups, g)
		}
		g := &d.Groups[len(d.Groups)-1]
		family := rows.family(b)
		g.Tasks = append(g.Tasks, family...)
		g.Count += len(family)
		if b.Context {
			g.Count--
		}
		d.HasTree = d.HasTree || family[0].Kids > 0 || family[0].MoreDone > 0
	}

	f.views.Render(w, r, u, "list.html", core.Page{Title: title, Nav: "tasks", Data: d})
}

// rowMaker turns families into the rows of the list.
type rowMaker struct {
	team                     []core.User
	here                     string
	showProject, showShipped bool
	openTab                  bool // Open and Mine leave completed subtasks out
	unfold                   bool // a search shows what it found
}

// family is a main task's row followed by its subtasks' rows.
func (m rowMaker) family(b store.Branch) []editable {
	out := editablesWith(append([]store.Task{b.Task}, b.Subtasks...), m.team, m.here, m.showProject, m.showShipped)
	head := &out[0]
	head.Context, head.Kids = b.Context, len(b.Subtasks)
	// Subtasks start folded away, unless they are why the family is listed.
	head.Unfolded = m.unfold || b.Context
	if m.openTab {
		head.MoreDone = b.Task.SubtasksDone
		for _, t := range b.Subtasks {
			if t.Status == "done" {
				head.MoreDone--
			}
		}
		head.MoreDone = max(head.MoreDone, 0)
	}
	for i := 1; i < len(out); i++ {
		out[i].Under, out[i].Unfolded = b.Task.ID, head.Unfolded
	}
	if last := &out[len(out)-1]; head.MoreDone > 0 {
		last.Footer, last.FooterOf = head.MoreDone, b.Task.ID
	}
	return out
}

// dueBuckets names the due group of each family, by its earliest due date, so
// a family stays together.
func dueBuckets(branches []store.Branch, today string) map[int]string {
	earliest := make([]store.Task, len(branches))
	for i, b := range branches {
		due := ""
		if !b.Context {
			due = b.Task.DueDate
		}
		for _, t := range b.Subtasks {
			if t.DueDate != "" && (due == "" || t.DueDate < due) {
				due = t.DueDate
			}
		}
		earliest[i] = store.Task{ID: int64(i), DueDate: due}
	}
	out := map[int]string{}
	for _, g := range store.GroupTasks(earliest, today) {
		for _, t := range g.Tasks {
			out[int(t.ID)] = g.Name
		}
	}
	return out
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
