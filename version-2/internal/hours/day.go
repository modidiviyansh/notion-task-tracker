package hours

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

type dayRow struct {
	EntryID       int64 // 0 for a task not yet logged on this day
	TaskID        int64
	Minutes       int
	Hours         string
	Note          string
	WasHours      string
	WasNote       string
	Seen          bool // false if the viewer lost sight of a logged task
	Title         string
	Status        string
	Priority      int
	Picked        bool
	Project       string
	ParentID      int64
	ParentTitle   string
	ParentVisible bool
}

type dayGroup struct {
	ParentHeader  bool // true when the parent is only a heading for its subtasks
	ParentID      int64
	ParentTitle   string
	ParentVisible bool
	Rows          []dayRow // parent or standalone task rows
	Subtasks      []dayRow
}

type weekDayLink struct {
	Day     string
	Minutes int
}

type dayData struct {
	Day       string
	Today     string
	PrevDay   string
	NextDay   string // empty when Day >= Today
	Week      string // Monday of Day's week
	End       string // Sunday of Day's week
	WeekDays  []weekDayLink
	WeekTotal int
	DayTotal  int
	Sheet     sheet
	CanSubmit bool
	Editable  bool
	Groups    []dayGroup
	Pager     core.Pager
	Tasks     []taskOption
	Picked    int64
	SentBack  []string
	Waiting   int
	SaveError string
	AddTyped  typed
}

func (h *handler) hours(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	if q.Has("week") || q.Get("view") == "week" {
		h.week(w, r, u)
		return
	}
	h.day(w, r, u)
}

func (h *handler) day(w http.ResponseWriter, r *http.Request, u *core.User) {
	dayStr := h.app.Today()
	if t, ok := parseDay(r.URL.Query().Get("day")); ok {
		dayStr = core.Day(t)
	}
	h.renderDay(w, r, u, dayStr, dayData{Picked: id(r.URL.Query().Get("task"))}, nil, http.StatusOK)
}

func (h *handler) loadDay(r *http.Request, u *core.User, dayStr string) (dayData, error) {
	ctx := r.Context()
	dayTime, _ := core.ParseDay(dayStr)
	start := monday(dayTime)
	today := h.app.Today()
	d := dayData{
		Day:     dayStr,
		Today:   today,
		PrevDay: core.Day(dayTime.AddDate(0, 0, -1)),
		Week:    core.Day(start),
		End:     core.Day(start.AddDate(0, 0, 6)),
	}
	if dayStr < today {
		d.NextDay = core.Day(dayTime.AddDate(0, 0, 1))
	}
	var err error
	if d.Sheet, err = readSheet(ctx, h.app.RDB, u.ID, d.Week); err != nil {
		return d, err
	}
	totals := map[string]int{}
	trows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM time_entries
		WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`, u.ID, d.Week, d.End)
	if err != nil {
		return d, err
	}
	defer trows.Close()
	for trows.Next() {
		var day string
		var m int
		if err := trows.Scan(&day, &m); err != nil {
			return d, err
		}
		totals[day] = m
		d.WeekTotal += m
	}
	if err := trows.Err(); err != nil {
		return d, err
	}
	trows.Close()
	d.DayTotal = totals[dayStr]
	for i := range 7 {
		day := core.Day(start.AddDate(0, 0, i))
		d.WeekDays = append(d.WeekDays, weekDayLink{day, totals[day]})
	}
	d.CanSubmit = !d.Sheet.Locked() && d.WeekTotal > 0 && !start.After(h.thisWeek())
	d.Editable = !d.Sheet.Locked() && dayStr <= today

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
		return d, err
	}
	defer erows.Close()
	var rows []dayRow
	for erows.Next() {
		var row dayRow
		if err := erows.Scan(&row.EntryID, &row.TaskID, &row.Minutes, &row.Note,
			&row.Seen, &row.Title, &row.Status, &row.Priority,
			&row.ParentID, &row.ParentTitle, &row.ParentVisible,
			&row.Picked, &row.Project); err != nil {
			return d, err
		}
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
		return d, err
	}
	erows.Close()

	if d.Editable {
		sargs := slices.Concat(pArgs, []any{u.ID}, visArgs, []any{u.ID, u.ID, dayStr})
		srows, err := h.app.RDB.QueryContext(ctx, `SELECT t.id, t.title, t.status, t.priority,
				COALESCE(t.parent_id, 0), COALESCE(pt.title, ''),
				CASE WHEN pt.id IS NULL THEN 0 ELSE (`+parentVis+`) END,
				dp.task_id IS NOT NULL, COALESCE(pr.name, '')
			FROM tasks t
			LEFT JOIN tasks pt ON pt.id = t.parent_id
			LEFT JOIN projects pr ON pr.id = t.project_id
			LEFT JOIN day_plan dp ON dp.task_id = t.id AND dp.user_id = ?
			WHERE `+vis+`
				AND t.status IN ('backlog','todo','doing','review')
				AND (dp.task_id IS NOT NULL
					OR t.status = 'doing' AND EXISTS (SELECT 1 FROM task_assignees ta WHERE ta.task_id = t.id AND ta.user_id = ?))
				AND NOT EXISTS (SELECT 1 FROM time_entries e WHERE e.task_id = t.id AND e.user_id = ? AND e.day = ?)
			ORDER BY t.priority = 0, t.priority, t.id
			LIMIT 200`, sargs...)
		if err != nil {
			return d, err
		}
		defer srows.Close()
		for srows.Next() {
			var row dayRow
			row.Seen = true
			if err := srows.Scan(&row.TaskID, &row.Title, &row.Status, &row.Priority,
				&row.ParentID, &row.ParentTitle, &row.ParentVisible,
				&row.Picked, &row.Project); err != nil {
				return d, err
			}
			rows = append(rows, row)
		}
		if err := srows.Err(); err != nil {
			return d, err
		}
	}

	d.Groups, d.Pager = paginateDayGroups(r, groupDayRows(rows))
	return d, nil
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

func paginateDayGroups(r *http.Request, groups []dayGroup) ([]dayGroup, core.Pager) {
	offset := (core.PageNumber(r) - 1) * core.PageSize
	limit := core.PageSize
	pos := 0
	hasNext := false
	var out []dayGroup

	for _, g := range groups {
		var pg dayGroup
		pg.ParentHeader = g.ParentHeader
		pg.ParentID = g.ParentID
		pg.ParentTitle = g.ParentTitle
		pg.ParentVisible = g.ParentVisible

		for _, row := range g.Rows {
			if pos >= offset && pos < offset+limit {
				pg.Rows = append(pg.Rows, row)
			} else if pos >= offset+limit {
				hasNext = true
			}
			pos++
		}
		for _, sub := range g.Subtasks {
			if pos >= offset && pos < offset+limit {
				pg.Subtasks = append(pg.Subtasks, sub)
			} else if pos >= offset+limit {
				hasNext = true
			}
			pos++
		}
		if len(pg.Rows) > 0 || len(pg.Subtasks) > 0 {
			if len(pg.Rows) == 0 && len(pg.Subtasks) > 0 && pg.ParentID > 0 {
				pg.ParentHeader = true
			}
			out = append(out, pg)
		}
	}
	return out, core.NewPager(r, hasNext)
}

func overlayDayForm(groups []dayGroup, posted *url.Values) {
	if posted == nil {
		return
	}
	apply := func(r *dayRow) {
		if r.EntryID > 0 {
			k := strconv.FormatInt(r.EntryID, 10)
			if posted.Has("entry_hours_" + k) {
				r.Hours = posted.Get("entry_hours_" + k)
			}
			if posted.Has("entry_note_" + k) {
				r.Note = posted.Get("entry_note_" + k)
			}
		} else if r.TaskID > 0 {
			k := strconv.FormatInt(r.TaskID, 10)
			if posted.Has("task_hours_" + k) {
				r.Hours = posted.Get("task_hours_" + k)
			}
			if posted.Has("task_note_" + k) {
				r.Note = posted.Get("task_note_" + k)
			}
		}
	}
	for i := range groups {
		for j := range groups[i].Rows {
			apply(&groups[i].Rows[j])
		}
		for j := range groups[i].Subtasks {
			apply(&groups[i].Subtasks[j])
		}
	}
}

func (h *handler) renderDay(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, d dayData, posted *url.Values, status int) {
	ctx := r.Context()
	loaded, err := h.loadDay(r, u, dayStr)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	loaded.Picked = d.Picked
	loaded.SaveError = d.SaveError
	loaded.AddTyped = d.AddTyped
	overlayDayForm(loaded.Groups, posted)

	if loaded.Editable || loaded.AddTyped.Error != "" {
		if loaded.Tasks, err = h.picker(ctx, u, loaded.Picked); err != nil {
			h.app.ServerError(w, r, err)
			return
		}
	}
	if loaded.SentBack, loaded.Waiting, err = h.meta(ctx, u, loaded.Week); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "day.html", core.Page{Title: "UpHours", Nav: "hours", Data: loaded, Status: status})
}

// saveDay saves edits, removals and new entries from the one-screen daily
// sheet in a single transaction.
func (h *handler) saveDay(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	dayText := strings.TrimSpace(r.PostFormValue("day"))
	day, ok := parseDay(dayText)
	today := h.app.Today()
	if !ok {
		h.renderDay(w, r, u, today, dayData{SaveError: "Choose a day."}, nil, http.StatusBadRequest)
		return
	}
	dayStr := core.Day(day)
	if dayStr > today {
		as := r.Clone(ctx)
		as.URL.RawQuery = "day=" + dayStr
		h.renderDay(w, as, u, dayStr, dayData{SaveError: "That day has not happened yet."}, nil, http.StatusBadRequest)
		return
	}
	week := core.Day(monday(day))

	var locked bool
	var dayTotal int
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		if err := open(ctx, tx, u.ID, week); err != nil {
			locked = true
			return err
		}
		nowStamp := core.Stamp(h.app.Now())

		seenEntry := map[int64]bool{}
		for _, rawID := range r.PostForm["entry_id"] {
			eid := id(rawID)
			if eid == 0 {
				return errNotFound
			}
			if seenEntry[eid] {
				continue
			}
			seenEntry[eid] = true

			rawHours := strings.TrimSpace(r.PostFormValue("entry_hours_" + rawID))
			rawNote := r.PostFormValue("entry_note_" + rawID)
			hasWas := r.PostForm.Has("was_entry_hours_"+rawID) || r.PostForm.Has("was_entry_note_"+rawID)
			wasHours := strings.TrimSpace(r.PostFormValue("was_entry_hours_" + rawID))
			wasNote := r.PostFormValue("was_entry_note_" + rawID)
			if hasWas && rawHours == wasHours && rawNote == wasNote {
				continue
			}

			var taskID int64
			var entryDay string
			var curMin int
			var curNote string
			err := tx.QueryRowContext(ctx, `SELECT task_id, day, minutes, note FROM time_entries WHERE id = ? AND user_id = ?`,
				eid, u.ID).Scan(&taskID, &entryDay, &curMin, &curNote)
			if errors.Is(err, sql.ErrNoRows) || err == nil && entryDay != dayStr {
				return errNotFound
			}
			if err != nil {
				return err
			}
			if hasWas {
				wasMin, werr := parseMinutes(wasHours)
				cleanWasNote, nerr := cleanNote(wasNote)
				if werr != nil || nerr != nil || wasMin != curMin || cleanWasNote != curNote {
					canSee, serr := store.CanSee(ctx, tx, u, taskID)
					if serr != nil {
						return serr
					}
					if !canSee {
						return errNotFound
					}
					return refusal("Your hours for " + core.Key(taskID) + " changed since you opened this page. Reload to see the latest.")
				}
			}
			if rawHours == "" {
				if _, err := tx.ExecContext(ctx, `DELETE FROM time_entries WHERE id = ? AND user_id = ?`, eid, u.ID); err != nil {
					return err
				}
				continue
			}

			canSee, err := store.CanSee(ctx, tx, u, taskID)
			if err != nil {
				return err
			}
			if !canSee {
				return errNotFound
			}
			note, err := cleanNote(rawNote)
			if err != nil {
				return err
			}
			minutes, err := parseMinutes(rawHours)
			if err != nil {
				return err
			}
			if minutes != curMin || note != curNote {
				if _, err := tx.ExecContext(ctx, `UPDATE time_entries SET minutes = ?, note = ? WHERE id = ? AND user_id = ?`,
					minutes, note, eid, u.ID); err != nil {
					return err
				}
			}
		}

		seenTask := map[int64]bool{}
		for _, rawID := range r.PostForm["task_id"] {
			tid := id(rawID)
			if tid > 0 && seenTask[tid] {
				continue
			}
			if tid > 0 {
				seenTask[tid] = true
			}
			rawHours := strings.TrimSpace(r.PostFormValue("task_hours_" + rawID))
			rawNote := r.PostFormValue("task_note_" + rawID)
			if rawHours == "" && strings.TrimSpace(rawNote) == "" {
				continue
			}
			if tid == 0 {
				return errNotFound
			}
			canSee, err := store.CanSee(ctx, tx, u, tid)
			if err != nil {
				return err
			}
			if !canSee {
				return errNotFound
			}
			note, err := cleanNote(rawNote)
			if err != nil {
				return err
			}
			if rawHours == "" {
				return refusal("Enter hours for " + core.Key(tid) + ", or clear the note.")
			}
			minutes, err := parseMinutes(rawHours)
			if err != nil {
				return err
			}
			var existing int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM time_entries WHERE user_id = ? AND task_id = ? AND day = ?`,
				u.ID, tid, dayStr).Scan(&existing); err != nil {
				return err
			}
			if existing > 0 {
				return refusal("Hours for " + core.Key(tid) + " were already logged on that day. Reload to edit them.")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
				VALUES (?,?,?,?,?,?)`, u.ID, tid, dayStr, minutes, note, nowStamp); err != nil {
				return err
			}
		}

		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(minutes), 0) FROM time_entries WHERE user_id = ? AND day = ?`,
			u.ID, dayStr).Scan(&dayTotal); err != nil {
			return err
		}
		if dayTotal > maxDayMinutes {
			return refusal("A day holds 24 hours. Those entries total " + core.FormatMinutes(dayTotal) + ".")
		}
		return nil
	})

	var no refusal
	if errors.As(err, &no) && !locked {
		as := r.Clone(ctx)
		as.URL.RawQuery = "day=" + dayStr
		h.renderDay(w, as, u, dayStr, dayData{SaveError: string(no)}, &r.PostForm, http.StatusBadRequest)
		return
	}
	msg := "Saved."
	if dayTotal > 0 {
		msg = "Saved. " + core.FormatMinutes(dayTotal) + " logged."
	}
	h.done(w, r, u, dayURL(dayStr), msg, err)
}
