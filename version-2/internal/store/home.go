package store

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
)

// LaneTask is one task card on UpNext, in a person's lane, an unowned tray,
// or a time lane.
type LaneTask struct {
	ID            int64
	Title         string
	Status        string
	Priority      int
	DueDate       string // "YYYY-MM-DD" or ""
	Repeat        string // "", "daily", "weekdays", "weekly", "monthly"
	ProjectID     int64
	ProjectName   string
	ParentID      int64
	ParentTitle   string
	ParentVisible bool
	Assignees     []Person
	Subtasks      int
	SubtasksDone  int
	Picked        bool
	// Expected effort and time logged, in minutes, as on Task.
	Expected, Minutes int

	Overdue     bool
	DaysLate    int
	DueLabel    string // "2 days late", "Today", "Mon", "5 Jan", or ""
	RepeatLabel string // "↻ daily", "↻ weekdays", "↻ weekly", "↻ monthly", or ""
}

// Over reports more time logged than was expected.
func (t LaneTask) Over() bool { return t.Expected > 0 && t.Minutes > t.Expected }

// Key is "UP-12".
func (t LaneTask) Key() string { return core.Key(t.ID) }

// Urgent reports whether the task is P1 urgent.
func (t LaneTask) Urgent() bool { return t.Priority == 1 }

// AssigneesCSV lists the task's current assignee IDs separated by commas.
func (t LaneTask) AssigneesCSV() string {
	if len(t.Assignees) == 0 {
		return ""
	}
	parts := make([]string, len(t.Assignees))
	for i, p := range t.Assignees {
		parts[i] = strconv.FormatInt(p.ID, 10)
	}
	return strings.Join(parts, ",")
}

// PersonLane is one active person's column on the team view.
type PersonLane struct {
	UserID int64
	Name   string
	Open   int

	Now          *LaneTask  // what they are on, or nil
	Since, Stuck string     // as on Focus
	Tasks        []LaneTask // the rest of their week
	Suggested    bool       // Tasks stand in for a week nobody has picked
}

// Later is how many open tasks are neither the current one nor in Tasks.
func (p PersonLane) Later() int {
	n := p.Open - len(p.Tasks)
	if p.Now != nil {
		n--
	}
	return max(0, n)
}

// TeamHomeData holds the visible tasks for UpNext's team lanes.
type TeamHomeData struct {
	Lanes        []PersonLane
	MorePeople   bool
	UnownedCount int
	UnownedLate  int
	Unowned      []LaneTask
}

// TimeLane is one bucket on My day: This week, or Later.
type TimeLane struct {
	Name  string
	Count int // across every page, not just this one
	Tasks []LaneTask
}

// MyHomeData holds the visible open tasks for My day.
type MyHomeData struct {
	Now          *LaneTask // the task they are on, listed in no lane
	Since, Stuck string    // as on Focus
	Suggested    bool      // This week stands in for one nobody has picked
	Lanes        []TimeLane
	Open         int // over every page
	More         bool
}

var myLaneNames = [...]string{"This week", "Later"}

func formatHomeDue(due, today string, now time.Time) (label string, overdue bool, daysLate int) {
	if due == "" {
		return "", false, 0
	}
	if due < today {
		days := daysBetween(due, today)
		return plural(days) + " late", true, days
	}
	if due == today {
		return "Today", false, 0
	}
	days := daysBetween(today, due)
	if days >= 1 && days <= 6 {
		if t, err := core.ParseDay(due); err == nil {
			return t.Format("Mon"), false, 0
		}
	}
	return core.FormatDate(due, now), false, 0
}

func formatRepeat(repeat string) string {
	if repeat == "" {
		return ""
	}
	return "↻ " + repeat
}

// TeamHome loads the team lanes (viewer first, capped per lane) and the unowned
// tray for a lead. Only leads may read it.
func (s *Store) TeamHome(ctx context.Context, u *core.User, now time.Time, page, laneCap, unownedCap int) (TeamHomeData, error) {
	var out TeamHomeData
	if !signedIn(u) || !u.IsLead() {
		return out, ErrForbidden
	}
	if laneCap <= 0 {
		laneCap = 5
	}
	if unownedCap <= 0 {
		unownedCap = 5
	}
	page = min(max(page, 1), 100000)
	today := core.Day(now)
	vis, visArgs := Visible(u, "t")

	// Active people, viewer first, with how much each has open.
	args := append(slices.Clone(visArgs), u.ID, core.PageSize+1, (page-1)*core.PageSize)
	err := s.each(ctx, `SELECT p.id, p.name, count(t.id)
		FROM users p
		LEFT JOIN task_assignees a ON a.user_id = p.id
		LEFT JOIN tasks t ON t.id = a.task_id AND `+isOpen+` AND `+vis+`
		WHERE p.active = 1
		GROUP BY p.id
		ORDER BY (p.id = ?) DESC, p.name COLLATE NOCASE, p.id
		LIMIT ? OFFSET ?`, args, func(r *sql.Rows) error {
		var l PersonLane
		if err := r.Scan(&l.UserID, &l.Name, &l.Open); err != nil {
			return err
		}
		out.Lanes = append(out.Lanes, l)
		return nil
	})
	if err != nil {
		return out, err
	}
	if len(out.Lanes) > core.PageSize {
		out.Lanes, out.MorePeople = out.Lanes[:core.PageSize], true
	}

	// Unowned counts across all visible open tasks.
	sumArgs := append([]any{today}, visArgs...)
	if err := s.app.RDB.QueryRowContext(ctx, `SELECT
			count(*) FILTER (WHERE `+hasNoOwner+`),
			count(*) FILTER (WHERE `+hasNoOwner+` AND t.due_date < ?)
		FROM tasks t
		WHERE `+vis+` AND `+isOpen, sumArgs...).
		Scan(&out.UnownedCount, &out.UnownedLate); err != nil {
		return out, err
	}

	var allIDs []int64
	seen := map[int64]bool{}
	addID := func(id int64) {
		if !seen[id] {
			seen[id] = true
			allIDs = append(allIDs, id)
		}
	}

	type pick struct {
		id   int64
		week bool
	}
	laneOrder := map[int64][]pick{}
	var focus map[int64]Focus
	if len(out.Lanes) > 0 {
		userIDs := make([]int64, len(out.Lanes))
		for i, l := range out.Lanes {
			userIDs[i] = l.UserID
		}
		if focus, err = s.NowOn(ctx, u, userIDs); err != nil {
			return out, err
		}
		for _, f := range focus {
			addID(f.TaskID)
		}
		inUsers, uArgs := marks(userIDs)
		from, to := weekSpan(now)
		tArgs := append([]any{from, to}, uArgs...)
		tArgs = append(tArgs, visArgs...)
		// One more than shown, as the current task is taken out.
		tArgs = append(tArgs, laneCap+1)
		// The week first, by due date; then the rest, by priority.
		err = s.each(ctx, `SELECT user_id, id, week FROM (
				SELECT user_id, id, week, row_number() OVER (
					PARTITION BY user_id
					ORDER BY week DESC, CASE WHEN week THEN COALESCE(week_date, '9999') END,
						priority = 0, priority, due_date IS NULL, due_date, id
				) AS n
				FROM (
					SELECT a.user_id, t.id, t.priority, t.due_date, `+weekDate+` AS week_date,
						(d.task_id IS NOT NULL OR COALESCE(`+weekDate+` BETWEEN ? AND ?, 0)) AS week
					FROM task_assignees a
					JOIN tasks t ON t.id = a.task_id
					LEFT JOIN day_plan d ON d.task_id = t.id AND d.user_id = a.user_id
					WHERE a.user_id IN (`+inUsers+`) AND `+isOpen+` AND `+vis+`
				)
			) WHERE n <= ? ORDER BY user_id, n`, tArgs, func(r *sql.Rows) error {
			var uid int64
			var p pick
			if err := r.Scan(&uid, &p.id, &p.week); err != nil {
				return err
			}
			laneOrder[uid] = append(laneOrder[uid], p)
			addID(p.id)
			return nil
		})
		if err != nil {
			return out, err
		}
	}

	var unownedIDs []int64
	if out.UnownedCount > 0 {
		uArgs := append(slices.Clone(visArgs), unownedCap)
		unownedIDs, err = collect(ctx, s.app.RDB, scanID, `SELECT t.id FROM tasks t
			WHERE `+vis+` AND `+isOpen+` AND `+hasNoOwner+`
			ORDER BY t.priority = 0, t.priority ASC, t.due_date IS NULL, t.due_date ASC, t.id ASC
			LIMIT ?`, uArgs...)
		if err != nil {
			return out, err
		}
		for _, id := range unownedIDs {
			addID(id)
		}
	}

	byID, err := s.loadLaneTasks(ctx, u, allIDs, today, now)
	if err != nil {
		return out, err
	}
	for i := range out.Lanes {
		l := &out.Lanes[i]
		f := focus[l.UserID]
		if t, ok := byID[f.TaskID]; ok {
			l.Now, l.Since, l.Stuck = &t, f.Since, f.Stuck
		}
		picks := laneOrder[l.UserID]
		l.Suggested = len(picks) > 0 && !slices.ContainsFunc(picks, func(p pick) bool {
			return p.week && p.id != f.TaskID
		})
		most := laneCap
		if l.Suggested {
			most = suggested
		}
		for _, p := range picks {
			t, ok := byID[p.id]
			if ok && p.id != f.TaskID && p.week != l.Suggested && len(l.Tasks) < most {
				l.Tasks = append(l.Tasks, t)
			}
		}
		l.Suggested = l.Suggested && len(l.Tasks) > 0
	}
	for _, tid := range unownedIDs {
		if t, ok := byID[tid]; ok {
			out.Unowned = append(out.Unowned, t)
		}
	}
	return out, nil
}

// MyHome loads one page of u's open tasks grouped into Late, Today, Next 7 days,
// and Later or no date.
func (s *Store) MyHome(ctx context.Context, u *core.User, now time.Time, page int) (MyHomeData, error) {
	var out MyHomeData
	if !signedIn(u) {
		return out, nil
	}
	page = min(max(page, 1), 100000)
	today := core.Day(now)
	from, to := weekSpan(now)
	vis, visArgs := Visible(u, "t")

	focus, err := s.NowOn(ctx, u, []int64{u.ID})
	if err != nil {
		return out, err
	}
	f := focus[u.ID]

	args := []any{from, to, u.ID, u.ID, u.ID}
	args = append(args, visArgs...)
	args = append(args, f.TaskID, core.PageSize+1, (page-1)*core.PageSize)

	type rowItem struct {
		grp     int
		id      int64
		picked  bool
		inGroup int
	}
	var items []rowItem
	var ids []int64
	rows, err := s.app.RDB.QueryContext(ctx, `WITH m AS (
			SELECT t.id, t.due_date, t.priority, `+weekDate+` AS week_date,
				d.task_id IS NOT NULL AS picked,
				CASE WHEN d.task_id IS NOT NULL OR `+weekDate+` BETWEEN ? AND ? THEN 0 ELSE 1 END AS grp
			FROM tasks t
			LEFT JOIN day_plan d ON d.task_id = t.id AND d.user_id = ?
			WHERE t.id IN (
				SELECT task_id FROM task_assignees WHERE user_id = ?
				UNION
				SELECT task_id FROM day_plan WHERE user_id = ?
			) AND `+isOpen+` AND `+vis+` AND t.id <> ?
		)
		SELECT m.grp, m.id, m.picked,
			count(*) OVER (PARTITION BY m.grp),
			count(*) OVER ()
		FROM m
		ORDER BY m.grp, CASE WHEN m.grp = 0 THEN COALESCE(m.week_date, '9999') END,
			m.priority = 0, m.priority, m.due_date IS NULL, m.due_date, m.id
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(items) >= core.PageSize {
			out.More = true
			break
		}
		var it rowItem
		if err := rows.Scan(&it.grp, &it.id, &it.picked, &it.inGroup, &out.Open); err != nil {
			return out, err
		}
		items = append(items, it)
		ids = append(ids, it.id)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()

	// Nobody has picked and nothing falls due: the top few stand in.
	if page == 1 && len(items) > 0 && items[0].grp == 1 {
		out.Suggested = true
		n := min(suggested, len(items))
		rest := items[0].inGroup - n
		for i := range items {
			if i < n {
				items[i].grp, items[i].inGroup = 0, n
			} else {
				items[i].inGroup = rest
			}
		}
	}

	if f.TaskID != 0 {
		ids = append(ids, f.TaskID)
	}
	byID, err := s.loadLaneTasks(ctx, u, ids, today, now)
	if err != nil {
		return out, err
	}
	if t, ok := byID[f.TaskID]; ok {
		out.Now, out.Since, out.Stuck = &t, f.Since, f.Stuck
		out.Open++
	}
	for _, it := range items {
		t, ok := byID[it.id]
		if !ok {
			continue
		}
		t.Picked = it.picked
		name := myLaneNames[it.grp]
		if n := len(out.Lanes); n == 0 || out.Lanes[n-1].Name != name {
			out.Lanes = append(out.Lanes, TimeLane{Name: name, Count: it.inGroup})
		}
		last := &out.Lanes[len(out.Lanes)-1]
		last.Tasks = append(last.Tasks, t)
	}
	return out, nil
}

func (s *Store) loadLaneTasks(ctx context.Context, u *core.User, ids []int64, today string, now time.Time) (map[int64]LaneTask, error) {
	byID := make(map[int64]LaneTask, len(ids))
	if len(ids) == 0 || !signedIn(u) {
		return byID, nil
	}
	in, idArgs := marks(ids)
	parentVis, parentArgs := Visible(u, "pt")
	vis, visArgs := Visible(u, "t")

	err := s.each(ctx, `SELECT t.id, t.title, t.status, t.priority, COALESCE(t.due_date,''), t.repeat,
			COALESCE(t.project_id,0), COALESCE(pr.name,''),
			COALESCE(t.parent_id,0), COALESCE(pt.title,''),
			CASE WHEN pt.id IS NULL THEN 0 ELSE `+parentVis+` END, t.expected_minutes
		FROM tasks t
		LEFT JOIN projects pr ON pr.id = t.project_id
		LEFT JOIN tasks pt ON pt.id = t.parent_id
		WHERE t.id IN (`+in+`) AND `+vis, slices.Concat(parentArgs, idArgs, visArgs), func(r *sql.Rows) error {
		var t LaneTask
		if err := r.Scan(&t.ID, &t.Title, &t.Status, &t.Priority, &t.DueDate, &t.Repeat,
			&t.ProjectID, &t.ProjectName, &t.ParentID, &t.ParentTitle, &t.ParentVisible, &t.Expected); err != nil {
			return err
		}
		t.DueLabel, t.Overdue, t.DaysLate = formatHomeDue(t.DueDate, today, now)
		t.RepeatLabel = formatRepeat(t.Repeat)
		byID[t.ID] = t
		return nil
	})
	if err != nil {
		return nil, err
	}

	own := make(map[int64]bool, len(byID))
	for id, t := range byID {
		own[id] = t.Expected > 0
	}
	err = s.each(ctx, `SELECT parent_id, count(*), sum(status = 'done'), sum(expected_minutes) FROM tasks
		WHERE parent_id IN (`+in+`) AND status <> 'archived' GROUP BY parent_id`, idArgs,
		func(r *sql.Rows) error {
			var id int64
			var all, done, expected int
			if err := r.Scan(&id, &all, &done, &expected); err != nil {
				return err
			}
			if t, ok := byID[id]; ok {
				t.Subtasks, t.SubtasksDone = all, done
				if !own[id] {
					t.Expected = expected
				}
				byID[id] = t
			}
			return nil
		})
	if err != nil {
		return nil, err
	}

	err = s.each(ctx, `SELECT a.task_id, p.id, p.name FROM task_assignees a
		JOIN users p ON p.id = a.user_id
		WHERE a.task_id IN (`+in+`)
		ORDER BY p.name COLLATE NOCASE, p.id`, idArgs,
		func(r *sql.Rows) error {
			var id int64
			var p Person
			if err := r.Scan(&id, &p.ID, &p.Name); err != nil {
				return err
			}
			if t, ok := byID[id]; ok {
				t.Assignees = append(t.Assignees, p)
				byID[id] = t
			}
			return nil
		})
	if err != nil {
		return nil, err
	}

	logged, args := "", slices.Concat(idArgs, idArgs)
	if !u.IsLead() {
		logged, args = `WHERE e.user_id = ?`, append(args, u.ID)
	}
	err = s.each(ctx, `SELECT x.root, sum(e.minutes) FROM (
			SELECT id AS root, id FROM tasks WHERE id IN (`+in+`)
			UNION ALL SELECT parent_id, id FROM tasks WHERE parent_id IN (`+in+`)
		) x JOIN time_entries e ON e.task_id = x.id `+logged+` GROUP BY x.root`, args,
		func(r *sql.Rows) error {
			var id int64
			var minutes int
			if err := r.Scan(&id, &minutes); err != nil {
				return err
			}
			if t, ok := byID[id]; ok {
				t.Minutes = minutes
				byID[id] = t
			}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return byID, nil
}
