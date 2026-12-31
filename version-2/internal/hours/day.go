package hours

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"updesk/internal/core"
	"updesk/internal/store"
)

// openSize is how many open tasks "Tomorrow" offers.
const openSize = 50

// dayRow is one line of the diary. Key names it in the form:
//
//	t<entry>  time saved on a task
//	o<id>     saved standup, meeting or other time
//	s<task>   a task with nothing saved on this day yet
//	n<number> a standup, meeting or other row not saved yet
type dayRow struct {
	Key           string
	Kind          string // task, standup, meeting, other
	EntryID       int64  // 0 until saved
	TaskID        int64
	Minutes       int
	Hours, Note   string // what the inputs hold
	WasHours      string // what was saved when the form was made
	WasNote       string
	ProjectID     int64
	WasProject    int64
	Added         bool // put there by hand and not saved, so it can be taken out
	Seen          bool // false if the viewer lost sight of a logged task
	Title         string
	Status        string
	Priority      int
	Picked        bool
	Project       string
	ParentID      int64
	ParentTitle   string
	ParentVisible bool

	// Standups and meetings only.
	MeetingID int64
	Length    int      // the meeting's, in minutes
	By        string   // who logged it, if not u
	Team      []person // who can be a participant, ticked if they are
	WasWith   []int64
	// The minutes of the meeting, and what they were when the page was made.
	Actionables, WasActionables string
	Learnings, WasLearnings     string
}

// Tagged counts the others ticked.
func (r dayRow) Tagged() (n int) {
	for _, p := range r.Team {
		if p.On {
			n++
		}
	}
	return n
}

// Saved reports whether the row is in the database.
func (r dayRow) Saved() bool { return r.EntryID > 0 }

type dayGroup struct {
	ParentHeader  bool // true when the parent is only a heading for its subtasks
	ParentID      int64
	ParentTitle   string
	ParentVisible bool
	Rows          []dayRow // parent or standalone task rows
	Subtasks      []dayRow
}

type option struct {
	ID   int64
	Name string
}

// pick is an open task that can be chosen for tomorrow.
type pick struct {
	ID      int64
	Title   string
	On, Was bool
}

type dayData struct {
	Day       string
	Today     string
	PrevDay   string
	NextDay   string // empty when Day >= Today
	Week      string // Monday of Day's week
	WeekDays  []weekDay
	WeekTotal int
	DayTotal  int // what is saved
	State     weekDay
	Editable  bool

	Groups   []dayGroup // task rows
	Others   []dayRow   // standups, meetings and other work
	Done     []dayRow   // what is saved, for the standup
	Projects []option
	Tasks    []taskOption
	Picked   int64 // the task asked for, preselected to add

	Blockers, WasBlockers string
	Open                  []pick

	SentBack      []string
	Waiting       int
	Help          int64                // the UpDocs page on logging hours, or 0
	Invites       []core.MeetingInvite // meetings on this day to add or leave out
	Error, Notice string
	Unsaved       bool   // the form holds something that is not saved
	Focus         string // the row just added
}

func (h *handler) day(w http.ResponseWriter, r *http.Request, u *core.User) {
	dayStr := h.app.Today()
	if t, ok := parseDay(r.URL.Query().Get("day")); ok {
		dayStr = core.Day(t)
	}
	h.renderDay(w, r, u, dayStr, dayData{Picked: id(r.URL.Query().Get("task"))}, nil, http.StatusOK)
}

// renderDay shows one day of u's own. extra carries messages; posted is a form
// that came back, so that nothing typed is lost.
func (h *handler) renderDay(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, extra dayData, posted url.Values, status int) {
	if posted != nil {
		extra.Picked = id(posted.Get("add_task"))
	}
	d, err := h.loadDay(r.Context(), u, dayStr, extra.Picked, posted)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d.Picked, d.Error, d.Notice, d.Focus = extra.Picked, extra.Error, extra.Notice, extra.Focus
	d.Unsaved = posted != nil && unsaved(posted)
	h.views.Render(w, r, u, "day.html", core.Page{Title: "UpHours", Nav: "hours", Data: d, Status: status})
}

// loadDay reads one day of u's own. picked is offered to add, whatever it is, and
// posted, if a form came back, is laid over what is saved.
func (h *handler) loadDay(ctx context.Context, u *core.User, dayStr string, picked int64, posted url.Values) (dayData, error) {
	dayTime, _ := core.ParseDay(dayStr)
	start := monday(dayTime)
	today := h.app.Today()
	d := dayData{
		Day:     dayStr,
		Today:   today,
		PrevDay: core.Day(dayTime.AddDate(0, 0, -1)),
		Week:    core.Day(start),
		State:   weekDay{Day: dayStr, Status: store.DayDraft},
	}
	if dayStr < today {
		d.NextDay = core.Day(dayTime.AddDate(0, 0, 1))
	}
	var err error
	if d.WeekDays, d.WeekTotal, err = h.days(ctx, u.ID, start); err != nil {
		return d, err
	}
	for _, wd := range d.WeekDays {
		if wd.Day == dayStr {
			d.State, d.DayTotal = wd, wd.Minutes
		}
	}
	d.Editable = !store.DayLocked(d.State.Status) && dayStr <= today
	d.Blockers, d.WasBlockers = d.State.Blockers, d.State.Blockers

	rows, err := h.savedRows(ctx, u, dayStr)
	if err != nil {
		return d, err
	}
	team, err := h.teammates(ctx, u)
	if err != nil {
		return d, err
	}
	d.Done = slices.Clone(rows)
	invites, err := h.app.MeetingInvites(ctx, u.ID)
	if err != nil {
		return d, err
	}
	for _, i := range invites {
		if i.Day == dayStr {
			d.Invites = append(d.Invites, i)
		}
		for j := range d.WeekDays {
			if d.WeekDays[j].Day == i.Day {
				d.WeekDays[j].Invite = true
			}
		}
	}
	if d.Editable {
		suggested, err := h.suggestions(ctx, u, dayStr)
		if err != nil {
			return d, err
		}
		rows = append(rows, suggested...)
		if err := h.meetingRows(ctx, u, dayStr, rows, team); err != nil {
			return d, err
		}
		if posted != nil {
			if rows, err = h.overlay(ctx, u, rows, posted); err != nil {
				return d, err
			}
		}
		if d.Open, err = h.openTasks(ctx, u); err != nil {
			return d, err
		}
		if posted != nil {
			overlayStandup(&d, posted)
		}
		if d.Projects, err = h.projects(ctx, u.ID, dayStr); err != nil {
			return d, err
		}
		if d.Tasks, err = h.picker(ctx, u, picked); err != nil {
			return d, err
		}
	}
	if !d.Editable {
		if err := h.meetingRows(ctx, u, dayStr, rows, team); err != nil {
			return d, err
		}
		d.Done = slices.Clone(rows)
	}
	var tasks []dayRow
	for _, r := range rows {
		if r.Kind == "task" {
			tasks = append(tasks, r)
		} else {
			d.Others = append(d.Others, r)
		}
	}
	d.Groups = groupDayRows(tasks)
	if d.Help, err = store.HoursHelp(ctx, h.app.RDB); err != nil {
		return d, err
	}
	d.SentBack, d.Waiting, err = h.meta(ctx, u, dayStr)
	return d, err
}

// savedRows reads what u has saved for a day: task time, then the rest.
func (h *handler) savedRows(ctx context.Context, u *core.User, dayStr string) ([]dayRow, error) {
	vis, visArgs := store.Visible(u, "t")
	parentVis, pArgs := store.Visible(u, "pt")
	args := slices.Concat(visArgs, pArgs, []any{u.ID, dayStr})
	erows, err := h.app.RDB.QueryContext(ctx, `SELECT e.id, e.task_id, e.minutes, e.note,
			(`+vis+`) AS seen, t.title, t.status, t.priority,
			COALESCE(t.parent_id, 0), COALESCE(pt.title, ''),
			CASE WHEN pt.id IS NULL THEN 0 ELSE (`+parentVis+`) END,
			(dp.task_id IS NOT NULL AND t.status IN ('backlog','todo','doing','review')),
			COALESCE(pr.name, '')
		FROM time_entries e
		JOIN tasks t ON t.id = e.task_id
		LEFT JOIN tasks pt ON pt.id = t.parent_id
		LEFT JOIN projects pr ON pr.id = t.project_id
		LEFT JOIN day_plan dp ON dp.task_id = t.id AND dp.user_id = e.user_id
		WHERE e.user_id = ? AND e.day = ?
		ORDER BY e.id`, args...)
	if err != nil {
		return nil, err
	}
	defer erows.Close()
	var rows []dayRow
	for erows.Next() {
		row := dayRow{Kind: "task"}
		if err := erows.Scan(&row.EntryID, &row.TaskID, &row.Minutes, &row.Note,
			&row.Seen, &row.Title, &row.Status, &row.Priority,
			&row.ParentID, &row.ParentTitle, &row.ParentVisible,
			&row.Picked, &row.Project); err != nil {
			return nil, err
		}
		row.Key = "t" + strconv.FormatInt(row.EntryID, 10)
		row.Hours = formatHours(row.Minutes)
		row.WasHours, row.WasNote = row.Hours, row.Note
		if !row.Seen {
			row.Title, row.Status, row.Priority = "", "", 0
			row.ParentID, row.ParentTitle, row.ParentVisible = 0, "", false
			row.Picked, row.Project = false, ""
		}
		rows = append(rows, row)
	}
	if err := erows.Err(); err != nil {
		return nil, err
	}
	erows.Close()

	orows, err := h.app.RDB.QueryContext(ctx, `SELECT o.id, o.kind, o.minutes, o.note,
			COALESCE(o.project_id, 0), COALESCE(pr.name, '')
		FROM other_time o LEFT JOIN projects pr ON pr.id = o.project_id
		WHERE o.user_id = ? AND o.day = ? ORDER BY o.id`, u.ID, dayStr)
	if err != nil {
		return nil, err
	}
	defer orows.Close()
	for orows.Next() {
		row := dayRow{Seen: true}
		if err := orows.Scan(&row.EntryID, &row.Kind, &row.Minutes, &row.Note, &row.ProjectID, &row.Project); err != nil {
			return nil, err
		}
		row.Key = "o" + strconv.FormatInt(row.EntryID, 10)
		row.Hours = formatHours(row.Minutes)
		row.WasHours, row.WasNote, row.WasProject = row.Hours, row.Note, row.ProjectID
		rows = append(rows, row)
	}
	return rows, orows.Err()
}

// taskColumns and scanTask read a task as a row not yet logged.
func taskColumns(u *core.User) (string, []any) {
	parentVis, args := store.Visible(u, "pt")
	return `SELECT t.id, t.title, t.status, t.priority,
			COALESCE(t.parent_id, 0), COALESCE(pt.title, ''),
			CASE WHEN pt.id IS NULL THEN 0 ELSE (` + parentVis + `) END,
			dp.task_id IS NOT NULL AND t.status IN ('backlog','todo','doing','review'), COALESCE(pr.name, '')
		FROM tasks t
		LEFT JOIN tasks pt ON pt.id = t.parent_id
		LEFT JOIN projects pr ON pr.id = t.project_id
		LEFT JOIN day_plan dp ON dp.task_id = t.id AND dp.user_id = ?`, append(args, u.ID)
}

func scanTask(scan func(...any) error) (dayRow, error) {
	row := dayRow{Kind: "task", Seen: true}
	err := scan(&row.TaskID, &row.Title, &row.Status, &row.Priority,
		&row.ParentID, &row.ParentTitle, &row.ParentVisible, &row.Picked, &row.Project)
	row.Key = "s" + strconv.FormatInt(row.TaskID, 10)
	return row, err
}

// suggestions are the tasks listed before anything is typed: picked, in progress
// and finished on that day, with nothing of u's saved on it yet.
func (h *handler) suggestions(ctx context.Context, u *core.User, dayStr string) ([]dayRow, error) {
	from, _ := core.ParseDay(dayStr)
	query, args := taskColumns(u)
	vis, visArgs := store.Visible(u, "t")
	args = slices.Concat(args, visArgs, []any{u.ID, core.Stamp(from), core.Stamp(from.AddDate(0, 0, 1)), u.ID, u.ID, dayStr})
	rows, err := h.app.RDB.QueryContext(ctx, query+` WHERE `+vis+`
			AND (t.status IN ('backlog','todo','doing','review')
					AND (dp.task_id IS NOT NULL
						OR t.status = 'doing' AND EXISTS (SELECT 1 FROM task_assignees ta WHERE ta.task_id = t.id AND ta.user_id = ?))
				OR t.status = 'done' AND t.completed_at >= ? AND t.completed_at < ?
					AND (dp.task_id IS NOT NULL
						OR EXISTS (SELECT 1 FROM task_assignees ta WHERE ta.task_id = t.id AND ta.user_id = ?)))
			AND NOT EXISTS (SELECT 1 FROM time_entries e WHERE e.task_id = t.id AND e.user_id = ? AND e.day = ?)
		ORDER BY t.priority = 0, t.priority, t.id
		LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dayRow
	for rows.Next() {
		row, err := scanTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// overlay puts what was typed back on the rows. A saved row that was not touched
// shows what is saved now; a touched one keeps what it was made from, so that a
// change made elsewhere meanwhile is still noticed.
func (h *handler) overlay(ctx context.Context, u *core.User, rows []dayRow, posted url.Values) ([]dayRow, error) {
	at := map[string]int{}
	for i, r := range rows {
		at[r.Key] = i
	}
	done := map[string]bool{}
	for _, key := range posted["row"] {
		kind, n, ok := splitKey(key)
		if !ok || done[key] {
			continue
		}
		done[key] = true
		hours, note := posted.Get("hours_"+key), posted.Get("note_"+key)
		project := id(posted.Get("project_" + key))
		if i, ok := at[key]; ok {
			r := &rows[i]
			if r.Saved() {
				if !r.Seen || !touched(posted, key) && !meetingTouched(posted, key) {
					continue
				}
				r.WasHours, r.WasNote = posted.Get("was_hours_"+key), posted.Get("was_note_"+key)
				r.WasProject = id(posted.Get("was_project_" + key))
			}
			r.Hours, r.Note, r.ProjectID = hours, note, project
			typedMeeting(r, posted)
			continue
		}
		switch kind {
		case 's':
			query, args := taskColumns(u)
			vis, visArgs := store.Visible(u, "t")
			row, err := scanTask(h.app.RDB.QueryRowContext(ctx, query+` WHERE t.id = ? AND `+vis,
				slices.Concat(args, []any{n}, visArgs)...).Scan)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			row.Added, row.Hours, row.Note = true, hours, note
			rows = append(rows, row)
		case 'n':
			if k := posted.Get("kind_" + key); otherKind(k) {
				row := dayRow{Key: key, Kind: k, Seen: true, Added: true,
					Hours: hours, Note: note, ProjectID: project}
				if shared(k) {
					team, err := h.teammates(ctx, u)
					if err != nil {
						return nil, err
					}
					row.Team = team
					typedMeeting(&row, posted)
				}
				rows = append(rows, row)
			}
		}
	}
	return rows, nil
}

func overlayStandup(d *dayData, posted url.Values) {
	if posted.Has("blockers") && cleanBlock(posted.Get("blockers")) != cleanBlock(posted.Get("was_blockers")) {
		d.Blockers, d.WasBlockers = posted.Get("blockers"), posted.Get("was_blockers")
	}
	for i := range d.Open {
		p := &d.Open[i]
		key := strconv.FormatInt(p.ID, 10)
		on, was := slices.Contains(posted["pick"], key), slices.Contains(posted["was_pick"], key)
		if on != was {
			p.On, p.Was = on, was
		}
	}
}

// openTasks are u's open tasks, the picked ones first: the same picks as My day.
func (h *handler) openTasks(ctx context.Context, u *core.User) ([]pick, error) {
	vis, visArgs := store.Visible(u, "t")
	args := slices.Concat([]any{u.ID}, visArgs, []any{u.ID, openSize})
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT t.id, t.title, dp.task_id IS NOT NULL
		FROM tasks t LEFT JOIN day_plan dp ON dp.task_id = t.id AND dp.user_id = ?
		WHERE `+vis+` AND t.status IN ('backlog','todo','doing','review')
			AND (dp.task_id IS NOT NULL OR EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id AND a.user_id = ?))
		ORDER BY dp.task_id IS NULL, t.status = 'doing' DESC, t.priority = 0, t.priority, t.id
		LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pick
	for rows.Next() {
		var p pick
		if err := rows.Scan(&p.ID, &p.Title, &p.On); err != nil {
			return nil, err
		}
		p.Was = p.On
		out = append(out, p)
	}
	return out, rows.Err()
}

// projects are the ones a meeting or other row can name.
func (h *handler) projects(ctx context.Context, user int64, dayStr string) ([]option, error) {
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT id, name FROM projects
		WHERE archived = 0 OR id IN (SELECT project_id FROM other_time WHERE user_id = ? AND day = ?)
		ORDER BY name COLLATE NOCASE, id LIMIT 200`, user, dayStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []option
	for rows.Next() {
		var o option
		if err := rows.Scan(&o.ID, &o.Name); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// splitKey reads a row's key.
func splitKey(key string) (kind byte, n int64, ok bool) {
	if len(key) < 2 || !strings.ContainsRune("tosn", rune(key[0])) {
		return 0, 0, false
	}
	n, err := strconv.ParseInt(key[1:], 10, 64)
	return key[0], n, err == nil && n >= 0
}

func otherKind(k string) bool { return k == "standup" || k == "meeting" || k == "other" }

// touched reports whether a saved row differs from what the form was made with.
// A row whose hours were not sent at all was not touched: only an emptied box
// removes an entry.
func touched(f url.Values, key string) bool {
	if !f.Has("hours_" + key) {
		return false
	}
	return strings.TrimSpace(f.Get("hours_"+key)) != strings.TrimSpace(f.Get("was_hours_"+key)) ||
		f.Get("note_"+key) != f.Get("was_note_"+key) ||
		id(f.Get("project_"+key)) != id(f.Get("was_project_"+key))
}

// unsaved reports whether the form holds anything that is not in the database.
func unsaved(f url.Values) bool {
	for _, key := range f["row"] {
		kind, _, ok := splitKey(key)
		switch {
		case !ok:
		case kind == 'n':
			return true
		case kind == 's':
			if strings.TrimSpace(f.Get("hours_"+key)+f.Get("note_"+key)) != "" {
				return true
			}
		case touched(f, key) || meetingTouched(f, key):
			return true
		}
	}
	if cleanBlock(f.Get("blockers")) != cleanBlock(f.Get("was_blockers")) {
		return true
	}
	on, was := slices.Clone(f["pick"]), slices.Clone(f["was_pick"])
	slices.Sort(on)
	slices.Sort(was)
	return !slices.Equal(on, was)
}

// cleanBlock tidies the blockers box, which may hold several lines.
func cleanBlock(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s))
}

// groupDayRows nests subtasks under their parents and orders groups deterministically.
func groupDayRows(rows []dayRow) []dayGroup {
	hasChild := map[int64]bool{}
	for _, r := range rows {
		if r.Seen && r.ParentID > 0 {
			hasChild[r.ParentID] = true
		}
	}
	var groups []*dayGroup
	byParent := map[int64]*dayGroup{}
	for _, r := range rows {
		switch {
		case !r.Seen:
			groups = append(groups, &dayGroup{Rows: []dayRow{r}})
		case r.ParentID > 0:
			g := byParent[r.ParentID]
			if g == nil {
				g = &dayGroup{
					ParentHeader:  true,
					ParentID:      r.ParentID,
					ParentTitle:   r.ParentTitle,
					ParentVisible: r.ParentVisible,
				}
				byParent[r.ParentID] = g
				groups = append(groups, g)
			}
			g.Subtasks = append(g.Subtasks, r)
		case hasChild[r.TaskID]:
			g := byParent[r.TaskID]
			if g == nil {
				g = &dayGroup{
					ParentID:      r.TaskID,
					ParentTitle:   r.Title,
					ParentVisible: true,
				}
				byParent[r.TaskID] = g
				groups = append(groups, g)
			}
			g.ParentHeader = false
			g.ParentTitle = r.Title
			g.ParentVisible = true
			g.Rows = append(g.Rows, r)
		default:
			groups = append(groups, &dayGroup{Rows: []dayRow{r}})
		}
	}

	groupOrder := func(g *dayGroup) (hidden bool, prio int, taskID int64) {
		if len(g.Rows) > 0 && !g.Rows[0].Seen {
			return true, 0, g.Rows[0].EntryID
		}
		if len(g.Rows) > 0 {
			return false, g.Rows[0].Priority, g.Rows[0].TaskID
		}
		return false, g.Subtasks[0].Priority, g.ParentID
	}
	sort.SliceStable(groups, func(i, j int) bool {
		hi, pi, ti := groupOrder(groups[i])
		hj, pj, tj := groupOrder(groups[j])
		if hi != hj {
			return !hi
		}
		if (pi == 0) != (pj == 0) {
			return pi != 0
		}
		if pi != pj {
			return pi < pj
		}
		return ti < tj
	})

	out := make([]dayGroup, len(groups))
	for i, g := range groups {
		sort.SliceStable(g.Subtasks, func(a, b int) bool {
			sa, sb := g.Subtasks[a], g.Subtasks[b]
			if (sa.Priority == 0) != (sb.Priority == 0) {
				return sa.Priority != 0
			}
			if sa.Priority != sb.Priority {
				return sa.Priority < sb.Priority
			}
			if sa.TaskID != sb.TaskID {
				return sa.TaskID < sb.TaskID
			}
			return sa.EntryID < sb.EntryID
		})
		out[i] = *g
	}
	return out
}
