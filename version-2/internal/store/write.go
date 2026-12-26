package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/dates"
)

// BodyTemplate is the description a new task starts with when none is given.
const BodyTemplate = "## Done looks like\n\n\n## Next step\n\n\n## Links\n\n"

const (
	maxTitle        = 1000 // characters, as the schema has it
	maxBody         = 200_000
	maxAssignees    = 20
	maxTreeSubtasks = 100
	maxBulkTasks    = 100
)

// NewTask describes a task to create. Only Title is required.
type NewTask struct {
	Title     string
	Body      string // "" starts with BodyTemplate
	Status    string // "" is "todo"
	Priority  int    // 0 to 4
	DueDate   string // "YYYY-MM-DD" or ""
	Repeat    string // "", "daily", "weekdays", "weekly", "monthly"; top-level tasks only
	ProjectID int64  // 0 for none (a subtask then takes its parent's)
	Expected  int    // expected effort in minutes, 0 for none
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
	Repeat    *string  // "", "daily", "weekdays", "weekly", "monthly"; top-level tasks only
	ProjectID *int64   // 0 clears
	ParentID  *int64   // 0 makes it a top-level task
	Expected  *int     // expected effort in minutes, 0 clears
	Assignees *[]int64 // the whole new set
	// Owner replaces the one assignee (0 for nobody) and takes the place of
	// Assignees. A task with several is refused, so that none are lost.
	Owner *int64
	// IfStill is for Undo: nothing changes unless its Status, Priority, DueDate
	// and Owner, where set, are still what the task has. An Undo of a reopen
	// also gets the old completion time back.
	IfStill *Patch
	// Log records the writer's own time on the task in the same transaction,
	// before the change, so that finishing and logging are one step.
	Log *TimeLog
}

// BulkPatch changes up to five fields across many tasks at once. A nil field
// is left alone.
type BulkPatch struct {
	Owner     *int64  // 0 clears
	DueDate   *string // "" clears
	Status    *string
	Priority  *int
	ProjectID *int64 // 0 clears
}

// UndoItem records how to revert one task touched by BulkUpdate.
type UndoItem struct {
	TaskID int64
	Patch  Patch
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

func checkExpected(m int) error {
	if m < 0 || m > dates.MaxSpan {
		return InputError("Write expected hours like 4, 2.5 or 1:30.")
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

func checkRepeat(s string) error {
	if s != "" && !slices.Contains(core.Repeats, s) {
		return InputError("Repeat is daily, weekdays, weekly, monthly, or none.")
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

// projectOf is a task's project, 0 for none.
func projectOf(ctx context.Context, tx *sql.Tx, id int64) (project int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(project_id,0) FROM tasks WHERE id = ?`, id).Scan(&project)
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
	if err := checkExpected(n.Expected); err != nil {
		return n, nil, err
	}
	if err := checkRepeat(n.Repeat); err != nil {
		return n, nil, err
	}
	if n.Repeat != "" && n.ParentID != 0 {
		return n, nil, InputError("Only top-level tasks can repeat.")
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
	if n.Status == "done" && n.ParentID == 0 {
		return 0, nil, InputError("Add it first, then finish it with the hours you spent.")
	}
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
			due_date, completed_at, created_by, updated_by, created_at, updated_at, source, repeat, repeat_anchor, expected_minutes)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		null(project), null(n.ParentID), n.Title, n.Body, n.Status, n.Priority, null(n.DueDate),
		null(completed), u.ID, u.ID, core.Stamp(now), core.Stamp(now), n.Source, n.Repeat, dayOfMonth(n.DueDate), n.Expected)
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

// CreateTree adds a top-level task and its subtasks atomically in one
// transaction, with the same checks, inbox items and urgent alerts as Create.
// It returns the parent task id and the subtask ids in order.
func (s *Store) CreateTree(ctx context.Context, u *core.User, parent NewTask, subtasks []NewTask) (int64, []int64, error) {
	if !writer(u) {
		return 0, nil, ErrForbidden
	}
	if parent.ParentID != 0 && len(subtasks) > 0 {
		return 0, nil, InputError("Subtasks go one level deep only.")
	}
	if len(subtasks) > maxTreeSubtasks {
		return 0, nil, InputError("A task can have at most 100 subtasks at once.")
	}
	prepParent, parentPeople, err := prepareTask(u, parent)
	if err != nil {
		return 0, nil, err
	}
	prepSubs := make([]NewTask, len(subtasks))
	subPeople := make([][]int64, len(subtasks))
	for i, sub := range subtasks {
		if sub.ParentID != 0 {
			return 0, nil, InputError("Subtasks inside a tree cannot name another parent.")
		}
		if prepSubs[i], subPeople[i], err = prepareTask(u, sub); err != nil {
			return 0, nil, err
		}
	}

	var parentID int64
	subIDs := make([]int64, len(subtasks))
	var alerts []urgentAlert
	err = s.app.Tx(ctx, func(tx *sql.Tx) error {
		now := s.app.Now()
		var alert *urgentAlert
		parentID, alert, err = s.insertTaskTx(ctx, tx, u, now, prepParent, parentPeople)
		if err != nil {
			return err
		}
		if alert != nil {
			alerts = append(alerts, *alert)
		}
		for i := range prepSubs {
			prepSubs[i].ParentID = parentID
			subIDs[i], alert, err = s.insertTaskTx(ctx, tx, u, now, prepSubs[i], subPeople[i])
			if err != nil {
				return err
			}
			if alert != nil {
				alerts = append(alerts, *alert)
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	s.sendUrgentAlerts(alerts)
	return parentID, subIDs, nil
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
		var err error
		_, alert, err = s.updateTaskTx(ctx, tx, u, s.app.Now(), id, p)
		return err
	})
	if err == nil && alert != nil {
		s.sendUrgentAlerts([]urgentAlert{*alert})
	}
	return err
}

// BulkUpdate applies p (owner, due date, status, priority or project) to up to
// 100 visible tasks in one transaction. If any task fails validation or
// visibility, none change. It returns the undo patches for tasks that changed.
func (s *Store) BulkUpdate(ctx context.Context, u *core.User, ids []int64, p BulkPatch) ([]UndoItem, error) {
	if !writer(u) {
		return nil, ErrForbidden
	}
	if len(ids) > maxBulkTasks {
		return nil, InputError("You can change at most 100 tasks at once.")
	}
	unique := make([]int64, 0, len(ids))
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return nil, nil
	}
	// Newest first: reopening a repeating task deletes its copy, so a copy that
	// is also in the batch has to be changed before that.
	slices.SortFunc(unique, func(a, b int64) int { return cmp.Compare(b, a) })
	patch := Patch{
		Owner:     p.Owner,
		DueDate:   p.DueDate,
		Status:    p.Status,
		Priority:  p.Priority,
		ProjectID: p.ProjectID,
	}
	var undos []UndoItem
	var alerts []urgentAlert
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		now := s.app.Now()
		var without NoHours // every one of them, to list at once
		for _, id := range unique {
			undo, alert, err := s.updateTaskTx(ctx, tx, u, now, id, patch)
			var none NoHours
			if errors.As(err, &none) {
				without = append(without, none...)
				continue
			}
			if err != nil {
				return err
			}
			if undo != nil {
				undos = append(undos, *undo)
			}
			if alert != nil {
				alerts = append(alerts, *alert)
			}
		}
		if len(without) > 0 {
			slices.Sort(without)
			return without
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.sendUrgentAlerts(alerts)
	return undos, nil
}

// BulkUndo reverts items returned by BulkUpdate in one transaction, skipping
// tasks that changed since or are no longer visible. It returns how many tasks
// were undone, or ErrChanged if none could be undone.
func (s *Store) BulkUndo(ctx context.Context, u *core.User, items []UndoItem) (int, error) {
	if !writer(u) {
		return 0, ErrForbidden
	}
	if len(items) == 0 {
		return 0, nil
	}
	if len(items) > maxBulkTasks {
		return 0, InputError("You can change at most 100 tasks at once.")
	}
	var undone int
	var alerts []urgentAlert
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		now := s.app.Now()
		for _, item := range items {
			// A savepoint each, so a skipped item leaves nothing half changed.
			if _, err := tx.ExecContext(ctx, `SAVEPOINT undo_item`); err != nil {
				return err
			}
			undo, alert, err := s.updateTaskTx(ctx, tx, u, now, item.TaskID, item.Patch)
			var bad InputError
			skip := errors.Is(err, ErrChanged) || errors.Is(err, ErrNotFound) || errors.As(err, &bad)
			if err != nil && !skip {
				return err
			}
			if skip {
				if _, err := tx.ExecContext(ctx, `ROLLBACK TO undo_item`); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `RELEASE undo_item`); err != nil {
				return err
			}
			if skip {
				continue
			}
			if undo != nil {
				undone++
			}
			if alert != nil {
				alerts = append(alerts, *alert)
			}
		}
		if undone == 0 {
			return ErrChanged
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	s.sendUrgentAlerts(alerts)
	return undone, nil
}

func (s *Store) updateTaskTx(ctx context.Context, tx *sql.Tx, u *core.User, now time.Time, id int64, p Patch) (*UndoItem, *urgentAlert, error) {
	vis, args := Visible(u, "t")
	var title, body, status, due, completed, reopened, repeat string
	var priority, anchor, expected int
	var project, parent, repeatNext, createdBy int64
	err := tx.QueryRowContext(ctx, `SELECT t.title, t.body, t.status, t.priority, COALESCE(t.due_date,''),
			COALESCE(t.completed_at,''), COALESCE(t.project_id,0), COALESCE(t.parent_id,0),
			COALESCE(t.reopened_from,''), t.repeat, COALESCE(t.repeat_next,0), t.created_by, t.repeat_anchor, t.expected_minutes
		FROM tasks t WHERE t.id = ? AND `+vis, append([]any{id}, args...)...).
		Scan(&title, &body, &status, &priority, &due, &completed, &project, &parent, &reopened, &repeat, &repeatNext, &createdBy, &anchor, &expected)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	if was := p.IfStill; was != nil {
		if was.Title != nil && *was.Title != title || was.Body != nil && *was.Body != body ||
			was.Status != nil && *was.Status != status || was.Priority != nil && *was.Priority != priority ||
			was.DueDate != nil && *was.DueDate != due || was.ProjectID != nil && *was.ProjectID != project ||
			was.Repeat != nil && *was.Repeat != repeat || was.Expected != nil && *was.Expected != expected {
			return nil, nil, ErrChanged
		}
		if was.Owner != nil {
			var still bool
			if err := tx.QueryRowContext(ctx, `SELECT count(*) = ? AND COALESCE(max(user_id),0) = ?
				FROM task_assignees WHERE task_id = ?`, min(*was.Owner, 1), *was.Owner, id).Scan(&still); err != nil {
				return nil, nil, err
			}
			if !still {
				return nil, nil, ErrChanged
			}
		}
		if was.Assignees != nil {
			current, err := collect(ctx, tx, scanID,
				`SELECT user_id FROM task_assignees WHERE task_id = ? ORDER BY user_id`, id)
			if err != nil {
				return nil, nil, err
			}
			if !slices.Equal(tidy(*was.Assignees), current) {
				return nil, nil, ErrChanged
			}
		}
	}

	if p.Log != nil {
		if err := s.logTimeTx(ctx, tx, u, now, id, *p.Log); err != nil {
			return nil, nil, err
		}
	}

	var sets []string
	var values []any
	set := func(column string, value any) {
		sets, values = append(sets, column+" = ?"), append(values, value)
	}
	finalTitle, finalBody, finalPriority, finalDue, finalProject, finalParent, finalRepeat :=
		title, body, priority, due, project, parent, repeat

	if p.Title != nil {
		v, err := checkTitle(*p.Title)
		if err != nil {
			return nil, nil, err
		}
		if v != title {
			set("title", v)
			finalTitle = v
		}
	}
	if p.Body != nil {
		v, err := checkBody(*p.Body)
		if err != nil {
			return nil, nil, err
		}
		if v != body {
			set("body", v)
			finalBody = v
		}
	}
	becomingDone := p.Status != nil && *p.Status == "done" && status != "done"
	reopening := p.Status != nil && *p.Status != status && (status == "done" || status == "archived") &&
		((*p.Status != "done" && *p.Status != "archived") || (p.IfStill != nil && status == "done"))
	// A main task is not finished without hours. Undoing a reopen puts an
	// earlier finish back, and one archived after finishing was finished once.
	finalMain := parent == 0
	if p.ParentID != nil {
		finalMain = *p.ParentID == 0
	}
	if becomingDone && finalMain && completed == "" && !(p.IfStill != nil && reopened != "") {
		has, err := hasHours(ctx, tx, id)
		if err != nil {
			return nil, nil, err
		}
		if !has {
			return nil, nil, NoHours{id}
		}
	}
	if p.Status != nil && *p.Status != status {
		if err := checkStatus(*p.Status); err != nil {
			return nil, nil, err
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
			set("completed_at", core.Stamp(now))
		}
		set("reopened_from", null(cleared))
	}
	if p.Priority != nil && *p.Priority != priority {
		if err := checkPriority(*p.Priority); err != nil {
			return nil, nil, err
		}
		set("priority", *p.Priority)
		finalPriority = *p.Priority
	}
	if p.DueDate != nil && *p.DueDate != due {
		if err := checkDue(*p.DueDate); err != nil {
			return nil, nil, err
		}
		set("due_date", null(*p.DueDate))
		finalDue = *p.DueDate
	}
	finalExpected := expected
	if p.Expected != nil && *p.Expected != expected {
		if err := checkExpected(*p.Expected); err != nil {
			return nil, nil, err
		}
		set("expected_minutes", *p.Expected)
		finalExpected = *p.Expected
	}
	if p.ParentID != nil && *p.ParentID != parent {
		if err := checkMove(ctx, tx, u, id, parent, *p.ParentID); err != nil {
			return nil, nil, err
		}
		set("parent_id", null(*p.ParentID))
		finalParent = *p.ParentID
	}
	if p.ProjectID != nil {
		finalProject = *p.ProjectID
	}
	// A subtask without a project of its own is in its parent's: when "Same as
	// the parent" (0) is chosen, and when a task moves under a new parent.
	moved := finalParent != parent && p.ProjectID == nil
	if finalParent != 0 && (moved || p.ProjectID != nil && finalProject == 0) {
		theirs, err := projectOf(ctx, tx, finalParent)
		if err != nil {
			return nil, nil, err
		}
		follows := !moved || project == 0
		if !follows && parent != 0 {
			before, err := projectOf(ctx, tx, parent)
			if err != nil {
				return nil, nil, err
			}
			follows = project == before
		}
		if follows {
			finalProject = theirs
		}
	}
	if finalProject != project {
		// An inherited project may be archived; a chosen one may not.
		if p.ProjectID != nil && *p.ProjectID != 0 {
			if err := checkProject(ctx, tx, finalProject); err != nil {
				return nil, nil, err
			}
		}
		set("project_id", null(finalProject))
	}
	if p.Repeat != nil {
		if err := checkRepeat(*p.Repeat); err != nil {
			return nil, nil, err
		}
		finalRepeat = *p.Repeat
	}
	if finalRepeat != "" && finalParent != 0 {
		return nil, nil, InputError("Only top-level tasks can repeat.")
	}

	reassigned := false
	var added []int64
	var oldOwner int64
	var currentAssignees, finalPeople []int64
	if p.Assignees != nil || p.Owner != nil || (becomingDone && finalRepeat != "") || (reopening && repeatNext != 0) {
		var err error
		currentAssignees, err = collect(ctx, tx, scanID,
			`SELECT user_id FROM task_assignees WHERE task_id = ? ORDER BY user_id`, id)
		if err != nil {
			return nil, nil, err
		}
		finalPeople = currentAssignees
	}
	if p.Assignees != nil || p.Owner != nil {
		var people []int64
		switch {
		case p.Owner == nil:
			people = tidy(*p.Assignees)
		case len(currentAssignees) > 1:
			return nil, nil, InputError("This task has several owners. Change them on its own page.")
		case *p.Owner != 0:
			people = []int64{*p.Owner}
		}
		if len(currentAssignees) == 1 {
			oldOwner = currentAssignees[0]
		}
		if !slices.Equal(people, currentAssignees) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM task_assignees WHERE task_id = ?`, id); err != nil {
				return nil, nil, err
			}
			if err := addAssignees(ctx, tx, id, people, currentAssignees); err != nil {
				return nil, nil, err
			}
			reassigned = true
			finalPeople = people
			for _, pid := range people {
				if !slices.Contains(currentAssignees, pid) {
					if err := s.app.Notify(ctx, tx, core.InboxItem{
						UserID: pid, ActorID: u.ID, Kind: "task_assigned", TaskID: id,
					}); err != nil {
						return nil, nil, err
					}
					added = append(added, pid)
				}
			}
		}
	}

	if becomingDone && finalRepeat != "" && finalParent == 0 {
		copyID, err := s.spawnRepeatTx(ctx, tx, u, now, id, repeatSpec{
			title:      finalTitle,
			body:       finalBody,
			priority:   finalPriority,
			due:        finalDue,
			project:    finalProject,
			oldProject: project,
			repeat:     finalRepeat,
			anchor:     anchor,
			expected:   finalExpected,
			createdBy:  createdBy,
			assignees:  finalPeople,
		})
		if err != nil {
			return nil, nil, err
		}
		finalRepeat = ""
		set("repeat_next", copyID)
	} else if reopening && repeatNext != 0 {
		// A task that has since become a subtask cannot repeat: leave the copy
		// to carry the series.
		if finalParent == 0 {
			restored, err := s.reopenRepeatTx(ctx, tx, repeatNext)
			if err != nil {
				return nil, nil, err
			}
			if restored != "" && p.Repeat == nil {
				finalRepeat = restored
			}
		}
		set("repeat_next", nil)
	}
	if finalRepeat != repeat {
		set("repeat", finalRepeat)
	}
	// Choosing a date (or the repeat itself) chooses the day it aims for.
	if finalRepeat != "" && ((p.DueDate != nil && *p.DueDate != due) || (p.Repeat != nil && repeat == "")) {
		set("repeat_anchor", dayOfMonth(finalDue))
	}

	if len(sets) == 0 && !reassigned {
		return nil, nil, nil
	}
	set("updated_by", u.ID)
	set("updated_at", core.Stamp(now))
	set("fresh", 0)
	if _, err = tx.ExecContext(ctx, `UPDATE tasks SET `+strings.Join(sets, ", ")+` WHERE id = ?`, append(values, id)...); err != nil {
		return nil, nil, err
	}
	// Subtasks move with their parent, except those filed somewhere else.
	if finalProject != project && finalParent == 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE tasks SET project_id = ?, updated_by = ?, updated_at = ?
			WHERE parent_id = ? AND COALESCE(project_id,0) IN (0, ?)`,
			null(finalProject), u.ID, core.Stamp(now), id, project); err != nil {
			return nil, nil, err
		}
	}
	var alert *urgentAlert
	if len(added) > 0 && finalPriority == 1 {
		owners, err := userNames(ctx, tx, finalPeople)
		if err != nil {
			return nil, nil, err
		}
		alert = &urgentAlert{TaskID: id, Title: finalTitle, Owners: owners}
	}
	undo := &UndoItem{TaskID: id, Patch: Patch{IfStill: &Patch{}}}
	if p.Status != nil && *p.Status != status {
		undo.Patch.Status = new(status)
		undo.Patch.IfStill.Status = new(*p.Status)
	}
	if p.Priority != nil && *p.Priority != priority {
		undo.Patch.Priority = new(priority)
		undo.Patch.IfStill.Priority = new(*p.Priority)
	}
	if p.DueDate != nil && *p.DueDate != due {
		undo.Patch.DueDate = new(due)
		undo.Patch.IfStill.DueDate = new(*p.DueDate)
	}
	if p.Expected != nil && *p.Expected != expected {
		undo.Patch.Expected = new(expected)
		undo.Patch.IfStill.Expected = new(*p.Expected)
	}
	if p.ProjectID != nil && finalProject != project {
		undo.Patch.ProjectID = new(project)
		undo.Patch.IfStill.ProjectID = new(finalProject)
	}
	if p.Owner != nil && reassigned {
		undo.Patch.Owner = new(oldOwner)
		undo.Patch.IfStill.Owner = new(*p.Owner)
	}
	return undo, alert, nil
}

type repeatSpec struct {
	title, body, due, repeat string
	priority, anchor         int
	expected                 int
	project, oldProject      int64
	createdBy                int64
	assignees                []int64
}

// dayOfMonth is the day of a YYYY-MM-DD date, or 0.
func dayOfMonth(date string) int {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return 0
	}
	return t.Day()
}

func nextDueDate(repeat, oldDue, today string, anchor int) string {
	todayT, err := time.Parse(time.DateOnly, today)
	if err != nil {
		return ""
	}
	base := todayT
	if oldDue != "" {
		if parsed, err := time.Parse(time.DateOnly, oldDue); err == nil {
			base = parsed
		}
	}
	switch repeat {
	case "daily":
		d := base.AddDate(0, 0, 1)
		if !d.After(todayT) {
			d = todayT.AddDate(0, 0, 1)
		}
		return d.Format(time.DateOnly)
	case "weekdays":
		d := base
		if d.Before(todayT) {
			d = todayT
		}
		for {
			d = d.AddDate(0, 0, 1)
			if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday && d.After(todayT) {
				return d.Format(time.DateOnly)
			}
		}
	case "weekly":
		d := base.AddDate(0, 0, 7)
		for !d.After(todayT) {
			d = d.AddDate(0, 0, 7)
		}
		return d.Format(time.DateOnly)
	case "monthly":
		if anchor == 0 {
			anchor = base.Day()
		}
		for m := 1; ; m++ {
			last := time.Date(base.Year(), base.Month()+time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
			d := time.Date(base.Year(), base.Month()+time.Month(m), min(anchor, last), 0, 0, 0, 0, time.UTC)
			if d.After(todayT) {
				return d.Format(time.DateOnly)
			}
		}
	}
	return ""
}

func (s *Store) spawnRepeatTx(ctx context.Context, tx *sql.Tx, u *core.User, now time.Time, origID int64, sp repeatSpec) (int64, error) {
	anchor := sp.anchor
	if anchor == 0 {
		anchor = dayOfMonth(cmp.Or(sp.due, core.Day(now)))
	}
	due := nextDueDate(sp.repeat, sp.due, core.Day(now), anchor)
	stamp := core.Stamp(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO tasks (project_id, parent_id, title, body, status, priority,
			due_date, completed_at, created_by, updated_by, created_at, updated_at, source, repeat, repeat_anchor, fresh, expected_minutes)
		VALUES (?,NULL,?,?,'todo',?,?,NULL,?,?,?,?,'web',?,?,1,?)`,
		null(sp.project), sp.title, sp.body, sp.priority, null(due),
		sp.createdBy, u.ID, stamp, stamp, sp.repeat, anchor, sp.expected)
	if err != nil {
		return 0, err
	}
	copyID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := addAssignees(ctx, tx, copyID, sp.assignees, sp.assignees); err != nil {
		return 0, err
	}

	type subSpec struct {
		id, project, createdBy int64
		title, body            string
		priority, expected     int
	}
	subs, err := collect(ctx, tx, func(r *sql.Rows, s *subSpec) error {
		return r.Scan(&s.id, &s.title, &s.body, &s.priority, &s.project, &s.createdBy, &s.expected)
	}, `SELECT id, title, body, priority, COALESCE(project_id,0), created_by, expected_minutes FROM tasks
		WHERE parent_id = ? AND status <> 'archived' ORDER BY id`, origID)
	if err != nil {
		return 0, err
	}
	for _, sub := range subs {
		subProj := sub.project
		if subProj == sp.oldProject {
			subProj = sp.project
		}
		sres, err := tx.ExecContext(ctx, `INSERT INTO tasks (project_id, parent_id, title, body, status, priority,
				due_date, completed_at, created_by, updated_by, created_at, updated_at, source, fresh, expected_minutes)
			VALUES (?,?,?,?,'todo',?,NULL,NULL,?,?,?,?,'web',1,?)`,
			null(subProj), copyID, sub.title, sub.body, sub.priority,
			sub.createdBy, u.ID, stamp, stamp, sub.expected)
		if err != nil {
			return 0, err
		}
		newSubID, err := sres.LastInsertId()
		if err != nil {
			return 0, err
		}
		subAssignees, err := collect(ctx, tx, scanID,
			`SELECT user_id FROM task_assignees WHERE task_id = ? ORDER BY user_id`, sub.id)
		if err != nil {
			return 0, err
		}
		if err := addAssignees(ctx, tx, newSubID, subAssignees, subAssignees); err != nil {
			return 0, err
		}
	}
	return copyID, nil
}

// reopenRepeatTx deletes copyID and returns its repeat rule if nobody has
// touched the copy: not edited or finished, no comments, hours or links, and no
// subtask added or changed.
func (s *Store) reopenRepeatTx(ctx context.Context, tx *sql.Tx, copyID int64) (string, error) {
	var repeat string
	err := tx.QueryRowContext(ctx, `SELECT repeat FROM tasks
		WHERE id = ?1 AND fresh = 1 AND status = 'todo' AND parent_id IS NULL
		AND NOT EXISTS (SELECT 1 FROM tasks WHERE parent_id = ?1 AND (fresh = 0 OR status <> 'todo'))
		AND NOT EXISTS (SELECT 1 FROM comments WHERE task_id IN (SELECT id FROM tasks WHERE id = ?1 OR parent_id = ?1))
		AND NOT EXISTS (SELECT 1 FROM time_entries WHERE task_id IN (SELECT id FROM tasks WHERE id = ?1 OR parent_id = ?1))
		AND NOT EXISTS (SELECT 1 FROM task_links WHERE task_id IN (SELECT id FROM tasks WHERE id = ?1 OR parent_id = ?1))`,
		copyID).Scan(&repeat)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && repeat == "") {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, copyID); err != nil {
		return "", err
	}
	return repeat, nil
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
