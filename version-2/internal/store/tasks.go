package store

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
)

// Person is someone shown on a task.
type Person struct {
	ID   int64
	Name string
}

// Task is a task as one viewer sees it.
type Task struct {
	ID          int64
	Title       string
	Body        string // only from Get, or List with Filter.WithBody
	Status      string
	Priority    int    // 1 (urgent) to 4, 0 for none
	DueDate     string // "YYYY-MM-DD" or ""
	CompletedAt string // RFC 3339 or ""
	Repeat      string // "", "daily", "weekdays", "weekly", "monthly"
	RepeatNext  int64  // id of the copy created when done, or 0

	ProjectID   int64 // 0 for none
	ProjectName string
	ProjectSlug string

	// A member assigned only to a subtask gets the parent's id and title, to show
	// as plain text: link to it only when ParentVisible.
	ParentID      int64 // 0 for a top-level task
	ParentTitle   string
	ParentVisible bool

	CreatedBy   int64
	CreatorName string
	UpdatedBy   int64
	UpdaterName string
	CreatedAt   string
	UpdatedAt   string
	Source      string
	ExternalID  string

	Assignees []Person

	// Progress over subtasks that are not archived.
	Subtasks, SubtasksDone int
	// Minutes logged on the task and its subtasks: by everyone for a lead, by
	// the viewer alone for a member (hours are private).
	Minutes int
	// Expected effort in minutes, 0 for none. OwnExpected is what was typed on
	// this task; without it, Expected is what its subtasks add up to.
	Expected, OwnExpected, SubtasksExpected int

	// Worked out when read, never stored.
	Delivery string // "No due date", "On track", "3 days overdue", "On time", "1 day late" or ""
	Overdue  bool   // open and past due
	DaysLate int    // days overdue, or days late when finished
}

// Key is "UP-12".
func (t Task) Key() string { return core.Key(t.ID) }

// Open reports whether work remains.
func (t Task) Open() bool { return t.Status != "done" && t.Status != "archived" }

// Over reports more time logged than was expected. A member compares only the
// hours they logged themselves.
func (t Task) Over() bool { return t.Expected > 0 && t.Minutes > t.Expected }

// AssignedTo reports whether the person is an assignee.
func (t Task) AssignedTo(userID int64) bool {
	return slices.ContainsFunc(t.Assignees, func(p Person) bool { return p.ID == userID })
}

// DeliveryOf says how a task is doing against its due date. today is
// "YYYY-MM-DD" in India; completedAt is the stored timestamp. days is how far
// past due it is or was.
func DeliveryOf(status, due, completedAt, today string) (label string, overdue bool, days int) {
	finished := status == "done" || status == "archived" && completedAt != ""
	switch {
	case due == "":
		return "No due date", false, 0
	case finished:
		done, err := time.Parse(time.RFC3339, completedAt)
		if err != nil {
			return "", false, 0
		}
		if days = daysBetween(due, core.Day(done)); days <= 0 {
			return "On time", false, 0
		}
		return plural(days) + " late", false, days
	case status == "archived":
		return "", false, 0
	}
	if days = daysBetween(due, today); days <= 0 {
		return "On track", false, 0
	}
	return plural(days) + " overdue", true, days
}

func plural(days int) string {
	if days == 1 {
		return "1 day"
	}
	return strconv.Itoa(days) + " days"
}

func daysBetween(from, to string) int {
	a, err1 := time.Parse(time.DateOnly, from)
	b, err2 := time.Parse(time.DateOnly, to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(b.Sub(a) / (24 * time.Hour))
}

// load reads the visible tasks among ids, in the order given, with four queries
// however many there are.
func (s *Store) load(ctx context.Context, u *core.User, ids []int64, withBody bool) ([]Task, error) {
	if len(ids) == 0 || !signedIn(u) {
		return nil, nil
	}
	in, idArgs := marks(ids)
	body := `''`
	if withBody {
		body = `t.body`
	}
	parentVis, parentArgs := Visible(u, "pt")
	vis, visArgs := Visible(u, "t")
	today := s.app.Today()
	found, err := collect(ctx, s.app.RDB, func(r *sql.Rows, t *Task) error {
		err := r.Scan(&t.ID, &t.Title, &t.Body, &t.Status, &t.Priority, &t.DueDate, &t.CompletedAt,
			&t.Repeat, &t.RepeatNext,
			&t.ProjectID, &t.ProjectName, &t.ProjectSlug, &t.ParentID, &t.ParentTitle, &t.ParentVisible,
			&t.CreatedBy, &t.CreatorName, &t.UpdatedBy, &t.UpdaterName, &t.CreatedAt, &t.UpdatedAt,
			&t.Source, &t.ExternalID, &t.OwnExpected)
		t.Expected = t.OwnExpected
		t.Delivery, t.Overdue, t.DaysLate = DeliveryOf(t.Status, t.DueDate, t.CompletedAt, today)
		return err
	}, `SELECT t.id, t.title, `+body+`, t.status, t.priority, COALESCE(t.due_date,''), COALESCE(t.completed_at,''),
			t.repeat, COALESCE(t.repeat_next,0),
			COALESCE(t.project_id,0), COALESCE(pr.name,''), COALESCE(pr.slug,''),
			COALESCE(t.parent_id,0), COALESCE(pt.title,''), CASE WHEN pt.id IS NULL THEN 0 ELSE `+parentVis+` END,
			t.created_by, cu.name, t.updated_by, uu.name, t.created_at, t.updated_at, t.source, COALESCE(t.external_id,''), t.expected_minutes
		FROM tasks t
		JOIN users cu ON cu.id = t.created_by
		JOIN users uu ON uu.id = t.updated_by
		LEFT JOIN projects pr ON pr.id = t.project_id
		LEFT JOIN tasks pt ON pt.id = t.parent_id
		WHERE t.id IN (`+in+`) AND `+vis, slices.Concat(parentArgs, idArgs, visArgs)...)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*Task, len(found))
	for i := range found {
		byID[found[i].ID] = &found[i]
	}

	rows, err := s.app.RDB.QueryContext(ctx, `SELECT a.task_id, p.id, p.name FROM task_assignees a
		JOIN users p ON p.id = a.user_id WHERE a.task_id IN (`+in+`) ORDER BY p.name COLLATE NOCASE, p.id`, idArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var p Person
		if err := rows.Scan(&id, &p.ID, &p.Name); err != nil {
			return nil, err
		}
		if t := byID[id]; t != nil {
			t.Assignees = append(t.Assignees, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Whoever sees a task sees all its subtasks, so these totals leak nothing.
	err = s.each(ctx, `SELECT parent_id, count(*), sum(status = 'done'), sum(expected_minutes) FROM tasks
		WHERE parent_id IN (`+in+`) AND status <> 'archived' GROUP BY parent_id`, idArgs,
		func(r *sql.Rows) error {
			var id int64
			var all, done, expected int
			if err := r.Scan(&id, &all, &done, &expected); err != nil {
				return err
			}
			if t := byID[id]; t != nil {
				t.Subtasks, t.SubtasksDone, t.SubtasksExpected = all, done, expected
				if t.OwnExpected == 0 {
					t.Expected = expected
				}
			}
			return nil
		})
	if err != nil {
		return nil, err
	}

	own, args := "", slices.Concat(idArgs, idArgs)
	if !u.IsLead() {
		own, args = `WHERE e.user_id = ?`, append(args, u.ID)
	}
	err = s.each(ctx, `SELECT x.root, sum(e.minutes) FROM (
			SELECT id AS root, id FROM tasks WHERE id IN (`+in+`)
			UNION ALL SELECT parent_id, id FROM tasks WHERE parent_id IN (`+in+`)
		) x JOIN time_entries e ON e.task_id = x.id `+own+` GROUP BY x.root`, args,
		func(r *sql.Rows) error {
			var id int64
			var minutes int
			if err := r.Scan(&id, &minutes); err != nil {
				return err
			}
			if t := byID[id]; t != nil {
				t.Minutes = minutes
			}
			return nil
		})
	if err != nil {
		return nil, err
	}

	out := make([]Task, 0, len(found))
	for _, id := range ids {
		if t := byID[id]; t != nil {
			out = append(out, *t)
		}
	}
	return out, nil
}

func (s *Store) each(ctx context.Context, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := s.app.RDB.QueryContext(ctx, query, args...)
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

// Get returns one task with its description, or ErrNotFound.
func (s *Store) Get(ctx context.Context, u *core.User, id int64) (Task, error) {
	tasks, err := s.load(ctx, u, []int64{id}, true)
	if err != nil {
		return Task{}, err
	}
	if len(tasks) == 0 {
		return Task{}, ErrNotFound
	}
	return tasks[0], nil
}

// Subtasks lists a task's subtasks, oldest first. The parent itself must be
// visible: someone who sees only one subtask cannot list its siblings.
func (s *Store) Subtasks(ctx context.Context, u *core.User, parentID int64) ([]Task, error) {
	if ok, err := CanSee(ctx, s.app.RDB, u, parentID); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrNotFound
	}
	ids, err := collect(ctx, s.app.RDB, scanID, `SELECT id FROM tasks WHERE parent_id = ? ORDER BY id LIMIT 200`, parentID)
	if err != nil {
		return nil, err
	}
	return s.load(ctx, u, ids, false)
}

// Ref is a task named in passing, for documents and pickers.
type Ref struct {
	ID            int64
	Title, Status string
}

// Key is "UP-12".
func (r Ref) Key() string { return core.Key(r.ID) }

// Refs returns those of the given tasks (at most 200) that u may see, by id. The
// rest are left out without a word.
func (s *Store) Refs(ctx context.Context, u *core.User, ids []int64) ([]Ref, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	in, args := marks(ids[:min(len(ids), 200)])
	vis, visArgs := Visible(u, "t")
	return collect(ctx, s.app.RDB, func(r *sql.Rows, t *Ref) error { return r.Scan(&t.ID, &t.Title, &t.Status) },
		`SELECT t.id, t.title, t.status FROM tasks t WHERE t.id IN (`+in+`) AND `+vis+` ORDER BY t.id`,
		append(args, visArgs...)...)
}

// Tab is a tab of UpTasks.
type Tab string

// The tabs. The zero value behaves as TabAll.
const (
	TabFocus    Tab = "focus"    // open, by priority then due date
	TabMine     Tab = "mine"     // open and assigned to the viewer, same order
	TabUpcoming Tab = "upcoming" // by due date: open from today on, or everything not archived in DueFrom..DueTo
	TabSlipping Tab = "slipping" // open and past due, most overdue first
	TabUnowned  Tab = "unowned"  // open with no assignee ("Needs an owner", a lead's tab)
	TabShipped  Tab = "shipped"  // finished, newest first
	TabAll      Tab = "all"      // everything, last changed first
)

// Filter narrows a list. Zero values filter nothing. None of it can widen what
// the viewer may see.
type Filter struct {
	Tab        Tab
	Search     string // free text, or a key such as "UP-12"
	ProjectID  int64
	AssigneeID int64
	Status     string
	DueFrom    string // "YYYY-MM-DD", inclusive
	DueTo      string // "YYYY-MM-DD", inclusive
	Page       int    // from 1
	PerPage    int    // 0 means core.PageSize; at most 500 (calendar, export)
	WithBody   bool   // also read descriptions (export)
}

const (
	isOpen     = `t.status IN ('backlog','todo','doing','review')`
	hasNoOwner = `NOT EXISTS (SELECT 1 FROM task_assignees n WHERE n.task_id = t.id)`
	focusOrder = `t.priority = 0, t.priority, t.due_date IS NULL, t.due_date, t.id`
	dueOrder   = `t.due_date, t.priority = 0, t.priority, t.id`
	doneOrder  = `t.completed_at DESC, t.id DESC`
)

var keyInput = regexp.MustCompile(`(?i)^\s*UP-([1-9][0-9]{0,17})\s*$`)

// conditions is the WHERE shared by lists, the board and the counts: what the
// viewer may see, narrowed by search, project, person, status and due range.
func conditions(u *core.User, f Filter) ([]string, []any, error) {
	vis, args := Visible(u, "t")
	where := []string{vis}
	add := func(cond string, a ...any) {
		where = append(where, cond)
		args = append(args, a...)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		if r := []rune(search); len(r) > 200 {
			search = string(r[:200])
		}
		var key int64
		if m := keyInput.FindStringSubmatch(search); m != nil {
			key, _ = strconv.ParseInt(m[1], 10, 64)
		}
		// FTSQuery quotes every word, so no input can break the query syntax.
		if match := core.FTSQuery(search); match != "" {
			add(`(t.id = ? OR t.id IN (SELECT rowid FROM tasks_fts WHERE tasks_fts MATCH ?))`, key, match)
		} else {
			add(`0`)
		}
	}
	if f.ProjectID != 0 {
		add(`t.project_id = ?`, f.ProjectID)
	}
	if f.AssigneeID != 0 {
		add(`EXISTS (SELECT 1 FROM task_assignees f WHERE f.task_id = t.id AND f.user_id = ?)`, f.AssigneeID)
	}
	if f.Status != "" {
		if !slices.Contains(core.Statuses, f.Status) {
			return nil, nil, InputError("There is no such status.")
		}
		add(`t.status = ?`, f.Status)
	}
	for _, bound := range []struct{ day, cond string }{{f.DueFrom, `t.due_date >= ?`}, {f.DueTo, `t.due_date <= ?`}} {
		if bound.day == "" {
			continue
		}
		if _, err := core.ParseDay(bound.day); err != nil {
			return nil, nil, InputError("Dates look like 2026-01-31.")
		}
		add(bound.cond, bound.day)
	}
	return where, args, nil
}

func (s *Store) ids(ctx context.Context, where []string, args []any, order string, limit, offset int) ([]int64, error) {
	return collect(ctx, s.app.RDB, scanID, `SELECT t.id FROM tasks t WHERE `+strings.Join(where, " AND ")+
		` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(slices.Clip(args), limit, offset)...)
}

func perPage(n int) int {
	if n <= 0 {
		return core.PageSize
	}
	return min(n, 500)
}

// List returns one page of the visible tasks that match, and whether there is a
// next page (for core.NewPager).
func (s *Store) List(ctx context.Context, u *core.User, f Filter) ([]Task, bool, error) {
	if !signedIn(u) {
		return nil, false, nil
	}
	where, args, err := conditions(u, f)
	if err != nil {
		return nil, false, err
	}
	order := focusOrder
	switch f.Tab {
	case TabFocus:
		where = append(where, isOpen)
	case TabMine:
		where = append(where, isOpen, `EXISTS (SELECT 1 FROM task_assignees m WHERE m.task_id = t.id AND m.user_id = ?)`)
		args = append(args, u.ID)
	case TabUpcoming:
		order = dueOrder
		if f.DueFrom == "" && f.DueTo == "" {
			where, args = append(where, isOpen, `t.due_date >= ?`), append(args, s.app.Today())
		} else {
			where = append(where, `t.due_date IS NOT NULL`, `t.status <> 'archived'`)
		}
	case TabSlipping:
		order = dueOrder
		where, args = append(where, isOpen, `t.due_date < ?`), append(args, s.app.Today())
	case TabUnowned:
		where = append(where, isOpen, hasNoOwner)
	case TabShipped:
		order = doneOrder
		where = append(where, `t.completed_at IS NOT NULL`)
	case TabAll, "":
		order = `t.updated_at DESC, t.id DESC`
	default:
		return nil, false, InputError("There is no such tab.")
	}
	size := perPage(f.PerPage)
	page := min(max(f.Page, 1), 100000)
	ids, err := s.ids(ctx, where, args, order, size+1, (page-1)*size)
	if err != nil {
		return nil, false, err
	}
	more := len(ids) > size
	tasks, err := s.load(ctx, u, ids[:min(len(ids), size)], f.WithBody)
	return tasks, more, err
}

// Column is one column of UpBoard.
type Column struct {
	Status string
	Tasks  []Task
	More   bool // there are more than are shown
}

// Board returns the Backlog, To Do, In Progress, In Review and Done columns; Done
// holds the last 14 days. Of the filter, Search, ProjectID, AssigneeID and
// PerPage (per column) apply.
func (s *Store) Board(ctx context.Context, u *core.User, f Filter) ([]Column, error) {
	where, args, err := conditions(u, Filter{Search: f.Search, ProjectID: f.ProjectID, AssigneeID: f.AssigneeID})
	if err != nil {
		return nil, err
	}
	since := core.Stamp(s.app.Now().AddDate(0, 0, -14))
	size := perPage(f.PerPage)
	var columns []Column
	var all []int64
	var perColumn [][]int64
	for _, status := range []string{"backlog", "todo", "doing", "review", "done"} {
		cond, condArgs, order := append(slices.Clip(where), `t.status = ?`), append(slices.Clip(args), status), focusOrder
		if status == "done" {
			cond, condArgs, order = append(cond, `t.completed_at >= ?`), append(condArgs, since), doneOrder
		}
		ids, err := s.ids(ctx, cond, condArgs, order, size+1, 0)
		if err != nil {
			return nil, err
		}
		columns = append(columns, Column{Status: status, More: len(ids) > size})
		ids = ids[:min(len(ids), size)]
		perColumn, all = append(perColumn, ids), append(all, ids...)
	}
	tasks, err := s.load(ctx, u, all, false)
	if err != nil {
		return nil, err
	}
	byID := map[int64]Task{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	for i := range columns {
		for _, id := range perColumn[i] {
			if t, ok := byID[id]; ok {
				columns[i].Tasks = append(columns[i].Tasks, t)
			}
		}
	}
	return columns, nil
}

// Counts are the dashboard numbers over the tasks the viewer may see.
type Counts struct {
	Open, Slipping, Unowned, Urgent, DueToday int
	ShippedThisWeek                           int    // since Monday, India time
	ByPriority                                [5]int // open tasks; index 0 is "no priority"
	// Every finished task, by how it met its date.
	OnTime, Late, NoDueDate int
}

// OnTimeRate is the percentage of dated, finished tasks that were on time.
func (c Counts) OnTimeRate() int {
	if c.OnTime+c.Late == 0 {
		return 0
	}
	return c.OnTime * 100 / (c.OnTime + c.Late)
}

// Counts counts visible tasks, subtasks included. Of the filter, Search,
// ProjectID and AssigneeID apply.
func (s *Store) Counts(ctx context.Context, u *core.User, f Filter) (Counts, error) {
	var c Counts
	where, args, err := conditions(u, Filter{Search: f.Search, ProjectID: f.ProjectID, AssigneeID: f.AssigneeID})
	if err != nil {
		return c, err
	}
	now := s.app.Now().In(s.app.IST)
	monday := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, s.app.IST)
	today := s.app.Today()
	n := func(cond string) string { return `count(*) FILTER (WHERE ` + cond + `)` }
	open := isOpen
	// The India date a task was finished on.
	const doneDay = `date(t.completed_at, '+330 minutes')`
	query := `SELECT ` + strings.Join([]string{
		n(open),
		n(open + ` AND t.due_date < ?`),
		n(open + ` AND ` + hasNoOwner),
		n(open + ` AND t.priority = 1`),
		n(open + ` AND t.due_date = ?`),
		n(`t.completed_at >= ?`),
		n(open + ` AND t.priority = 0`), n(open + ` AND t.priority = 1`), n(open + ` AND t.priority = 2`),
		n(open + ` AND t.priority = 3`), n(open + ` AND t.priority = 4`),
		n(`t.completed_at IS NOT NULL AND ` + doneDay + ` <= t.due_date`),
		n(`t.completed_at IS NOT NULL AND ` + doneDay + ` > t.due_date`),
		n(`t.completed_at IS NOT NULL AND t.due_date IS NULL`),
	}, ", ") + ` FROM tasks t WHERE ` + strings.Join(where, " AND ")
	err = s.app.RDB.QueryRowContext(ctx, query,
		append([]any{today, today, core.Stamp(monday)}, args...)...).Scan(
		&c.Open, &c.Slipping, &c.Unowned, &c.Urgent, &c.DueToday, &c.ShippedThisWeek,
		&c.ByPriority[0], &c.ByPriority[1], &c.ByPriority[2], &c.ByPriority[3], &c.ByPriority[4],
		&c.OnTime, &c.Late, &c.NoDueDate)
	return c, err
}

// TaskGroup is a named group of tasks in display order.
type TaskGroup struct {
	Name  string
	Tasks []Task
}

var dueGroupNames = [...]string{"Late", "Today", "Next 7 days", "Later", "No date"}

// GroupTasks groups tasks into Late, Today, Next 7 days, Later and No date,
// keeping the order within each group and omitting empty groups. today is
// "YYYY-MM-DD" in India.
func GroupTasks(tasks []Task, today string) []TaskGroup {
	if len(tasks) == 0 {
		return nil
	}
	var next7 string
	if d, err := core.ParseDay(today); err == nil {
		next7 = core.Day(d.AddDate(0, 0, 7))
	}
	var buckets [5][]Task
	for _, t := range tasks {
		idx := 4
		switch {
		case t.DueDate == "":
			idx = 4
		case next7 == "":
			idx = 3
		case t.DueDate < today:
			idx = 0
		case t.DueDate == today:
			idx = 1
		case t.DueDate <= next7:
			idx = 2
		default:
			idx = 3
		}
		buckets[idx] = append(buckets[idx], t)
	}
	var groups []TaskGroup
	for i, name := range dueGroupNames {
		if len(buckets[i]) > 0 {
			groups = append(groups, TaskGroup{Name: name, Tasks: buckets[i]})
		}
	}
	return groups
}
