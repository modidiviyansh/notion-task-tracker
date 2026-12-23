package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"updesk/internal/core"
)

// BodyTemplate is the description a new task starts with when none is given.
const BodyTemplate = "## Done looks like\n\n\n## Next step\n\n\n## Links\n\n"

const (
	maxTitle     = 1000 // characters, as the schema has it
	maxBody      = 200_000
	maxAssignees = 20
)

// NewTask describes a task to create. Only Title is required.
type NewTask struct {
	Title     string
	Body      string // "" starts with BodyTemplate
	Status    string // "" is "todo"
	Priority  int    // 0 to 4
	DueDate   string // "YYYY-MM-DD" or ""
	ProjectID int64  // 0 for none (a subtask then takes its parent's)
	ParentID  int64  // makes a subtask; the creator must be able to see the parent
	// Assignees nil means the creator; empty but not nil means nobody.
	Assignees []int64
	Source    string // "" is "web"; or "claude"
	// DedupeWithin, if set, returns the id of a task with the same title and
	// parent that the same person created this recently, instead of a new one.
	DedupeWithin time.Duration
}

// Patch changes parts of a task; a nil field is left alone. Set one with
// new(value), for example Patch{Status: new("done")}. Send ParentID only when
// the person changed it: a member who cannot see the parent may not move it.
type Patch struct {
	Title     *string
	Body      *string
	Status    *string
	Priority  *int
	DueDate   *string  // "" clears
	ProjectID *int64   // 0 clears
	ParentID  *int64   // 0 makes it a top-level task
	Assignees *[]int64 // the whole new set
	// Owner replaces the one assignee (0 for nobody) and takes the place of
	// Assignees. A task with several is refused, so that none are lost.
	Owner *int64
	// IfStill is for Undo: nothing changes unless its Status, Priority, DueDate
	// and Owner, where set, are still what the task has. An Undo of a reopen
	// also gets the old completion time back.
	IfStill *Patch
}

func checkTitle(s string) (string, error) {
	s = cleanLine(s)
	if s == "" {
		return "", InputError("Give the task a title.")
	}
	if len([]rune(s)) > maxTitle {
		return "", InputError("That title is too long.")
	}
	return s, nil
}

func checkBody(s string) (string, error) {
	s = cleanText(s)
	if len(s) > maxBody {
		return "", InputError("That description is too long.")
	}
	return s, nil
}

func checkStatus(s string) error {
	if !slices.Contains(core.Statuses, s) {
		return InputError("There is no such status.")
	}
	return nil
}

func checkPriority(p int) error {
	if p < 0 || p > 4 {
		return InputError("Priority is 1 to 4, or none.")
	}
	return nil
}

func checkDue(s string) error {
	if s == "" {
		return nil
	}
	t, err := core.ParseDay(s)
	if err != nil || t.Year() < 2000 || t.Year() > 2100 {
		return InputError("That is not a date. Dates look like 2026-01-31.")
	}
	return nil
}

func null[T comparable](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}

// checkProject accepts an existing project that is not archived.
func checkProject(ctx context.Context, tx *sql.Tx, id int64) error {
	if id == 0 {
		return nil
	}
	var archived bool
	err := tx.QueryRowContext(ctx, `SELECT archived FROM projects WHERE id = ?`, id).Scan(&archived)
	if errors.Is(err, sql.ErrNoRows) {
		return InputError("There is no such project.")
	}
	if err == nil && archived {
		return InputError("That project is archived.")
	}
	return err
}

// checkParent makes sure u can see the would-be parent and that it is not itself
// a subtask. It returns the parent's project.
func checkParent(ctx context.Context, tx *sql.Tx, u *core.User, id int64) (project int64, err error) {
	vis, args := Visible(u, "t")
	var grandparent int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(t.parent_id,0), COALESCE(t.project_id,0) FROM tasks t
		WHERE t.id = ? AND `+vis, append([]any{id}, args...)...).Scan(&grandparent, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err == nil && grandparent != 0 {
		return 0, InputError("Subtasks go one level deep only.")
	}
	return project, err
}

// tidy removes repeats and nonsense from a list of user ids.
func tidy(ids []int64) []int64 {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

// addAssignees gives the task these people. Those not in keep (the current
// assignees) must be active.
func addAssignees(ctx context.Context, tx *sql.Tx, task int64, people, keep []int64) error {
	if len(people) > maxAssignees {
		return InputError("That is too many people for one task.")
	}
	for _, id := range people {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT active FROM users WHERE id = ?`, id).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !active && !slices.Contains(keep, id) {
			return InputError("That person is not on the team.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_assignees (task_id, user_id) VALUES (?,?)`, task, id); err != nil {
			return err
		}
	}
	return nil
}

// prepareTask validates and normalizes a NewTask before opening a transaction.
func prepareTask(u *core.User, n NewTask) (NewTask, []int64, error) {
	var err error
	if n.Title, err = checkTitle(n.Title); err != nil {
		return n, nil, err
	}
	if strings.TrimSpace(n.Body) == "" {
		n.Body = BodyTemplate
	}
	if n.Body, err = checkBody(n.Body); err != nil {
		return n, nil, err
	}
	if n.Status == "" {
		n.Status = "todo"
	}
	if n.Source == "" {
		n.Source = "web"
	}
	if n.Source != "web" && n.Source != "claude" {
		return n, nil, InputError("Unknown source.")
	}
	if err := checkStatus(n.Status); err != nil {
		return n, nil, err
	}
	if err := checkPriority(n.Priority); err != nil {
		return n, nil, err
	}
	if err := checkDue(n.DueDate); err != nil {
		return n, nil, err
	}
	people := []int64{u.ID}
	if n.Assignees != nil {
		people = tidy(n.Assignees)
	}
	return n, people, nil
}

type urgentAlert struct {
	TaskID int64
	Title  string
	Owners []string
}

func userNames(ctx context.Context, q Querier, ids []int64) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	in, args := marks(ids)
	return collect(ctx, q, func(r *sql.Rows, s *string) error { return r.Scan(s) },
		`SELECT name FROM users WHERE id IN (`+in+`) ORDER BY name COLLATE NOCASE, id`, args...)
}

func formatUrgentLine(a urgentAlert) string {
	owner := "no owner"
	if len(a.Owners) > 0 {
		owner = strings.Join(a.Owners[:min(len(a.Owners), 3)], ", ")
		if len(a.Owners) > 3 {
			owner += fmt.Sprintf(" +%d", len(a.Owners)-3)
		}
	}
	title := []rune(a.Title)
	if len(title) > 80 {
		title = append(title[:79], '…')
	}
	return core.ChatEscape(string(title)) + " (" + core.ChatEscape(owner) + ")"
}

func (s *Store) sendUrgentAlerts(alerts []urgentAlert) {
	if len(alerts) == 0 {
		return
	}
	if len(alerts) == 1 {
		a := alerts[0]
		msg := fmt.Sprintf("*Urgent task assigned:* <%s/tasks/%d|%s> %s",
			s.app.Config.BaseURL, a.TaskID, core.Key(a.TaskID), formatUrgentLine(a))
		s.app.ChatAsync(msg)
		return
	}
	const maxBatchLines = 15
	var b strings.Builder
	fmt.Fprintf(&b, "*%d urgent tasks assigned:*\n", len(alerts))
	for _, a := range alerts[:min(len(alerts), maxBatchLines)] {
		fmt.Fprintf(&b, "• <%s/tasks/%d|%s> %s\n",
			s.app.Config.BaseURL, a.TaskID, core.Key(a.TaskID), formatUrgentLine(a))
	}
	if more := len(alerts) - maxBatchLines; more > 0 {
		fmt.Fprintf(&b, "and %d more\n", more)
	}
	s.app.ChatAsync(strings.TrimSpace(b.String()))
}

func (s *Store) insertTaskTx(ctx context.Context, tx *sql.Tx, u *core.User, now time.Time, n NewTask, people []int64) (int64, *urgentAlert, error) {
	var parentProject int64
	if n.ParentID != 0 {
		var err error
		if parentProject, err = checkParent(ctx, tx, u, n.ParentID); err != nil {
			return 0, nil, err
		}
	}
	if n.DedupeWithin > 0 {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM tasks WHERE created_by = ? AND created_at >= ?
			AND title = ? AND COALESCE(parent_id,0) = ? ORDER BY id DESC LIMIT 1`,
			u.ID, core.Stamp(now.Add(-n.DedupeWithin)), n.Title, n.ParentID).Scan(&id)
		if !errors.Is(err, sql.ErrNoRows) {
			return id, nil, err // found (nil) or failed
		}
	}
	project := n.ProjectID
	if project == 0 {
		project = parentProject
	} else if err := checkProject(ctx, tx, project); err != nil {
		return 0, nil, err
	}
	completed := ""
	if n.Status == "done" {
		completed = core.Stamp(now)
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks (project_id, parent_id, title, body, status, priority,
			due_date, completed_at, created_by, updated_by, created_at, updated_at, source)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		null(project), null(n.ParentID), n.Title, n.Body, n.Status, n.Priority, null(n.DueDate),
		null(completed), u.ID, u.ID, core.Stamp(now), core.Stamp(now), n.Source)
	if err != nil {
		return 0, nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, nil, err
	}
	if err := addAssignees(ctx, tx, id, people, nil); err != nil {
		return 0, nil, err
	}
	for _, pid := range people {
		if err := s.app.Notify(ctx, tx, core.InboxItem{
			UserID: pid, ActorID: u.ID, Kind: "task_assigned", TaskID: id,
		}); err != nil {
			return 0, nil, err
		}
	}
	var alert *urgentAlert
	if n.Priority == 1 && len(people) > 0 {
		owners, err := userNames(ctx, tx, people)
		if err != nil {
			return 0, nil, err
		}
		alert = &urgentAlert{TaskID: id, Title: n.Title, Owners: owners}
	}
	return id, alert, nil
}

// Create adds a task and returns its id.
func (s *Store) Create(ctx context.Context, u *core.User, n NewTask) (int64, error) {
	ids, err := s.CreateMany(ctx, u, []NewTask{n})
	if err != nil {
		return 0, err
	}
	return ids[0], nil
}

// CreateMany adds several tasks atomically in one transaction and returns their ids.
func (s *Store) CreateMany(ctx context.Context, u *core.User, items []NewTask) ([]int64, error) {
	if !writer(u) {
		return nil, ErrForbidden
	}
	if len(items) == 0 {
		return nil, nil
	}
	prepared := make([]NewTask, len(items))
	people := make([][]int64, len(items))
	for i, n := range items {
		var err error
		if prepared[i], people[i], err = prepareTask(u, n); err != nil {
			return nil, err
		}
	}
	ids := make([]int64, len(items))
	var alerts []urgentAlert
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		now := s.app.Now()
		for i := range prepared {
			id, alert, err := s.insertTaskTx(ctx, tx, u, now, prepared[i], people[i])
			if err != nil {
				return err
			}
			ids[i] = id
			if alert != nil {
				alerts = append(alerts, *alert)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.sendUrgentAlerts(alerts)
	return ids, nil
}

// SetStatus moves a task, as on the board.
func (s *Store) SetStatus(ctx context.Context, u *core.User, id int64, status string) error {
	return s.Update(ctx, u, id, Patch{Status: &status})
}

// ErrChanged refuses an Undo of something that has been changed since.
const ErrChanged = InputError("Someone changed this since, so it was not undone.")

// Update applies a patch to a task u can see. Finishing it records when;
// reopening it forgets that, except for Undo; archiving keeps it.
func (s *Store) Update(ctx context.Context, u *core.User, id int64, p Patch) error {
	if !writer(u) {
		return ErrForbidden
	}
	var alert *urgentAlert
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		vis, args := Visible(u, "t")
		var title, body, status, due, completed, reopened string
		var priority int
		var project, parent int64
		err := tx.QueryRowContext(ctx, `SELECT t.title, t.body, t.status, t.priority, COALESCE(t.due_date,''),
				COALESCE(t.completed_at,''), COALESCE(t.project_id,0), COALESCE(t.parent_id,0), COALESCE(t.reopened_from,'')
			FROM tasks t WHERE t.id = ? AND `+vis, append([]any{id}, args...)...).
			Scan(&title, &body, &status, &priority, &due, &completed, &project, &parent, &reopened)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if was := p.IfStill; was != nil {
			if was.Title != nil && *was.Title != title || was.Body != nil && *was.Body != body ||
				was.Status != nil && *was.Status != status || was.Priority != nil && *was.Priority != priority ||
				was.DueDate != nil && *was.DueDate != due || was.ProjectID != nil && *was.ProjectID != project {
				return ErrChanged
			}
			if was.Owner != nil {
				var still bool
				if err := tx.QueryRowContext(ctx, `SELECT count(*) = ? AND COALESCE(max(user_id),0) = ?
					FROM task_assignees WHERE task_id = ?`, min(*was.Owner, 1), *was.Owner, id).Scan(&still); err != nil {
					return err
				}
				if !still {
					return ErrChanged
				}
			}
			if was.Assignees != nil {
				current, err := collect(ctx, tx, scanID,
					`SELECT user_id FROM task_assignees WHERE task_id = ? ORDER BY user_id`, id)
				if err != nil {
					return err
				}
				if !slices.Equal(tidy(*was.Assignees), current) {
					return ErrChanged
				}
			}
		}

		var sets []string
		var values []any
		set := func(column string, value any) {
			sets, values = append(sets, column+" = ?"), append(values, value)
		}
		finalTitle, finalPriority := title, priority
		if p.Title != nil {
			v, err := checkTitle(*p.Title)
			if err != nil {
				return err
			}
			if v != title {
				set("title", v)
				finalTitle = v
			}
		}
		if p.Body != nil {
			v, err := checkBody(*p.Body)
			if err != nil {
				return err
			}
			if v != body {
				set("body", v)
			}
		}
		if p.Status != nil && *p.Status != status {
			if err := checkStatus(*p.Status); err != nil {
				return err
			}
			set("status", *p.Status)
			cleared := ""
			switch {
			case *p.Status != "done" && *p.Status != "archived":
				set("completed_at", nil)
				cleared = completed
			case p.IfStill != nil && reopened != "":
				set("completed_at", reopened)
			case *p.Status == "done" && completed == "":
				set("completed_at", core.Stamp(s.app.Now()))
			}
			set("reopened_from", null(cleared))
		}
		if p.Priority != nil && *p.Priority != priority {
			if err := checkPriority(*p.Priority); err != nil {
				return err
			}
			set("priority", *p.Priority)
			finalPriority = *p.Priority
		}
		if p.DueDate != nil && *p.DueDate != due {
			if err := checkDue(*p.DueDate); err != nil {
				return err
			}
			set("due_date", null(*p.DueDate))
		}
		if p.ProjectID != nil && *p.ProjectID != project {
			if err := checkProject(ctx, tx, *p.ProjectID); err != nil {
				return err
			}
			set("project_id", null(*p.ProjectID))
		}
		if p.ParentID != nil && *p.ParentID != parent {
			if err := checkMove(ctx, tx, u, id, parent, *p.ParentID); err != nil {
				return err
			}
			set("parent_id", null(*p.ParentID))
		}

		reassigned := false
		var added []int64
		var finalPeople []int64
		if p.Assignees != nil || p.Owner != nil {
			current, err := collect(ctx, tx, scanID,
				`SELECT user_id FROM task_assignees WHERE task_id = ? ORDER BY user_id`, id)
			if err != nil {
				return err
			}
			var people []int64
			switch {
			case p.Owner == nil:
				people = tidy(*p.Assignees)
			case len(current) > 1:
				return InputError("This task has several owners. Change them on its own page.")
			case *p.Owner != 0:
				people = []int64{*p.Owner}
			}
			if !slices.Equal(people, current) {
				if _, err := tx.ExecContext(ctx, `DELETE FROM task_assignees WHERE task_id = ?`, id); err != nil {
					return err
				}
				if err := addAssignees(ctx, tx, id, people, current); err != nil {
					return err
				}
				reassigned = true
				finalPeople = people
				for _, pid := range people {
					if !slices.Contains(current, pid) {
						if err := s.app.Notify(ctx, tx, core.InboxItem{
							UserID: pid, ActorID: u.ID, Kind: "task_assigned", TaskID: id,
						}); err != nil {
							return err
						}
						added = append(added, pid)
					}
				}
			}
		}

		if len(sets) == 0 && !reassigned {
			return nil
		}
		set("updated_by", u.ID)
		set("updated_at", core.Stamp(s.app.Now()))
		if _, err = tx.ExecContext(ctx, `UPDATE tasks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, append(values, id)...); err != nil {
			return err
		}
		if len(added) > 0 && finalPriority == 1 {
			owners, err := userNames(ctx, tx, finalPeople)
			if err != nil {
				return err
			}
			alert = &urgentAlert{TaskID: id, Title: finalTitle, Owners: owners}
		}
		return nil
	})
	if err == nil && alert != nil {
		s.sendUrgentAlerts([]urgentAlert{*alert})
	}
	return err
}

// checkMove guards a change of task id's parent (either end may be 0).
func checkMove(ctx context.Context, tx *sql.Tx, u *core.User, id, from, to int64) error {
	if from != 0 {
		ok, err := CanSee(ctx, tx, u, from)
		if err != nil {
			return err
		}
		if !ok {
			return InputError("Only someone who can see the parent task can move this subtask.")
		}
	}
	if to == 0 {
		return nil
	}
	if to == id {
		return InputError("A task cannot be its own subtask.")
	}
	if _, err := checkParent(ctx, tx, u, to); err != nil {
		return err
	}
	var children int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE parent_id = ?`, id).Scan(&children); err != nil {
		return err
	}
	if children > 0 {
		return InputError("This task has subtasks, so it cannot become one.")
	}
	return nil
}

// Delete removes a task with its subtasks, comments and links. Admins only; a
// task with logged hours stays (ErrHasHours).
func (s *Store) Delete(ctx context.Context, u *core.User, id int64) error {
	if !writer(u) || !u.IsAdmin() {
		return ErrForbidden
	}
	res, err := s.app.DB.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id)
	if core.IsForeignKey(err) {
		return ErrHasHours
	}
	return changedOne(res, err)
}
