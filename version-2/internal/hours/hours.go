package hours

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

const pickerSize = 200

var funcs = template.FuncMap{
	"weekday": func(day string) string {
		t, err := core.ParseDay(day)
		if err != nil {
			return ""
		}
		return t.Format("Mon")
	},
	"dayLabel":  dayLabel,
	"kindLabel": kindLabel,
}

func dayLabel(status string) string {
	switch status {
	case store.DaySubmitted:
		return "Submitted"
	case store.DayApproved:
		return "Approved"
	case store.DaySentBack:
		return "Sent back"
	}
	return "Draft"
}

func kindLabel(kind string) string {
	switch kind {
	case "standup":
		return "Standup"
	case "meeting":
		return "Meeting"
	case "other":
		return "Other"
	}
	return "Task"
}

// formatHours formats minutes for an editable input so dates.ParseHours reads it
// back identically.
func formatHours(m int) string {
	if m <= 0 {
		return ""
	}
	if m%60 == 0 {
		return strconv.Itoa(m / 60)
	}
	return fmt.Sprintf("%d:%02d", m/60, m%60)
}

const badHours = store.InputError("Write hours like 1.5 or 1:30, up to 24.")

// monday is the first day of the week that day is in.
func monday(day time.Time) time.Time {
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}

// parseDay accepts a real date of a sensible year.
func parseDay(s string) (time.Time, bool) {
	t, err := core.ParseDay(s)
	return t, err == nil && t.Year() >= 2000 && t.Year() <= 2100
}

// thisWeek is the Monday of the current week in India.
func (h *handler) thisWeek() time.Time {
	today, _ := core.ParseDay(h.app.Today())
	return monday(today)
}

func dayURL(day string) string { return "/hours?day=" + day }

type taskOption struct {
	ID    int64
	Title string
}

// picker lists the tasks offered to add: the viewer's own tasks that are open or
// finished lately. picked is offered too when visible.
func (h *handler) picker(ctx context.Context, u *core.User, picked int64) ([]taskOption, error) {
	vis, args := store.Visible(u, "t")
	since := core.Stamp(h.app.Now().AddDate(0, 0, -30))
	args = append(args, picked, u.ID, since, picked, pickerSize)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT t.id, t.title FROM tasks t WHERE `+vis+`
		AND (t.id = ? OR EXISTS (SELECT 1 FROM task_assignees a WHERE a.task_id = t.id AND a.user_id = ?)
			AND (t.status IN ('backlog','todo','doing','review') OR t.status = 'done' AND t.completed_at >= ?))
		ORDER BY t.id = ? DESC, t.status = 'doing' DESC, t.priority = 0, t.priority, t.updated_at DESC, t.id DESC
		LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []taskOption
	for rows.Next() {
		var o taskOption
		if err := rows.Scan(&o.ID, &o.Title); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// meta loads the other days sent back to u, and the count of weeks waiting for u
// to decide.
func (h *handler) meta(ctx context.Context, u *core.User, excludeDay string) (sentBack []string, waiting int, err error) {
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day FROM diary_days
		WHERE user_id = ? AND status = 'sent_back' AND day <> ? ORDER BY day DESC LIMIT 7`, u.ID, excludeDay)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, 0, err
		}
		sentBack = append(sentBack, s)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close() // free the reader before the next query
	if u.IsLead() {
		may, args := core.Decides(u, "p")
		if err := h.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM diary_days d
			JOIN users p ON p.id = d.user_id WHERE d.status = 'submitted' AND `+may+`
			GROUP BY d.user_id, date(d.day, 'weekday 0', '-6 days'))`, args...).Scan(&waiting); err != nil {
			return nil, 0, err
		}
	}
	return sentBack, waiting, nil
}

// weekDay is one day of a person's week.
type weekDay struct {
	Day            string
	Minutes        int
	Status         string
	Blockers, Note string // Note says why it was sent back
	Invite         bool   // a meeting on it is waiting to be added
}

type entry struct {
	Kind    string
	TaskID  int64
	Day     string
	Minutes int
	Note    string
	Title   string
	Project string
	Seen    bool // the viewer may still see the task; Title is empty if not
}

type weekData struct {
	Week, End string // Monday and Sunday
	Prev      string // the Mondays before and after
	Next      string
	Days      []weekDay
	Total     int
	Entries   []entry
	Pager     core.Pager
}

// days reads the seven days from start of one person.
func (h *handler) days(ctx context.Context, owner int64, start time.Time) (days []weekDay, total int, err error) {
	at := map[string]int{}
	for i := range 7 {
		day := core.Day(start.AddDate(0, 0, i))
		at[day] = i
		days = append(days, weekDay{Day: day, Status: store.DayDraft})
	}
	first, last := days[0].Day, days[6].Day
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM all_time
		WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`, owner, first, last)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var m int
		if err := rows.Scan(&day, &m); err != nil {
			return nil, 0, err
		}
		days[at[day]].Minutes = m
		total += m
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	states, err := h.app.RDB.QueryContext(ctx, `SELECT day, status, blockers, note FROM diary_days
		WHERE user_id = ? AND day BETWEEN ? AND ?`, owner, first, last)
	if err != nil {
		return nil, 0, err
	}
	defer states.Close()
	for states.Next() {
		var d weekDay
		if err := states.Scan(&d.Day, &d.Status, &d.Blockers, &d.Note); err != nil {
			return nil, 0, err
		}
		i := at[d.Day]
		d.Minutes = days[i].Minutes
		days[i] = d
	}
	return days, total, states.Err()
}

// loadWeek reads one person's week as viewer may see it: hours are the owner's
// records, but a task's title is shown only while viewer can see the task.
func (h *handler) loadWeek(r *http.Request, viewer *core.User, owner int64, start time.Time) (weekData, error) {
	ctx := r.Context()
	d := weekData{
		Week: core.Day(start), End: core.Day(start.AddDate(0, 0, 6)),
		Prev: core.Day(start.AddDate(0, 0, -7)), Next: core.Day(start.AddDate(0, 0, 7)),
	}
	var err error
	if d.Days, d.Total, err = h.days(ctx, owner, start); err != nil {
		return d, err
	}
	vis, args := store.Visible(viewer, "t")
	args = append(args, owner, d.Week, d.End, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)
	list, err := h.app.RDB.QueryContext(ctx, `SELECT a.kind, COALESCE(a.task_id,0), a.day, a.minutes, a.note,
			CASE WHEN t.id IS NOT NULL AND `+vis+` THEN t.title ELSE '' END,
			CASE WHEN a.kind = 'task' THEN '' ELSE COALESCE(pr.name,'') END
		FROM all_time a
		LEFT JOIN tasks t ON t.id = a.task_id
		LEFT JOIN projects pr ON pr.id = a.project_id
		WHERE a.user_id = ? AND a.day BETWEEN ? AND ?
		ORDER BY a.day, a.created_at, a.kind, a.id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return d, err
	}
	defer list.Close()
	for list.Next() {
		var e entry
		if err := list.Scan(&e.Kind, &e.TaskID, &e.Day, &e.Minutes, &e.Note, &e.Title, &e.Project); err != nil {
			return d, err
		}
		e.Seen = e.Title != "" // titles are never blank
		d.Entries = append(d.Entries, e)
	}
	if err := list.Err(); err != nil {
		return d, err
	}
	d.Pager = core.NewPager(r, len(d.Entries) > core.PageSize)
	d.Entries = d.Entries[:min(len(d.Entries), core.PageSize)]
	return d, nil
}

type weekPage struct {
	weekData
	Today    string
	SentBack []string
	Waiting  int
}

func (h *handler) hours(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	if q.Has("week") || q.Get("view") == "week" {
		h.week(w, r, u)
		return
	}
	h.day(w, r, u)
}

// week is a read-only summary of one week of u's own.
func (h *handler) week(w http.ResponseWriter, r *http.Request, u *core.User) {
	start := h.thisWeek()
	if t, ok := parseDay(r.URL.Query().Get("week")); ok {
		start = monday(t)
	}
	week, err := h.loadWeek(r, u, u.ID, start)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d := weekPage{weekData: week, Today: h.app.Today()}
	if d.SentBack, d.Waiting, err = h.meta(r.Context(), u, ""); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "week.html", core.Page{Title: "UpHours", Nav: "hours", Data: d})
}

// logPage is the form for one entry, shown when POST /hours was refused, with
// what was typed still in it.
type logPage struct {
	Error       string
	Task        int64
	Tasks       []taskOption
	Day, Today  string
	Hours, Note string
	Next        string
}

// add logs one entry for the signed-in person. The task page posts here, with
// next set to come back to itself.
func (h *handler) add(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	next := r.PostFormValue("next")
	dayText := strings.TrimSpace(r.PostFormValue("day"))
	if dayText == "" {
		dayText = h.app.Today()
	}
	day, ok := parseDay(dayText)
	task := id(r.PostFormValue("task_id"))
	minutes, fine := dates.ParseHours(r.PostFormValue("hours"))
	var err error
	switch {
	case !ok:
		err = store.InputError("Choose a day.")
	case !fine:
		err = badHours
	case task == 0:
		err = store.InputError("Choose a task.")
	default:
		// The store holds the rules: a task u can see, a note, an open day
		// that has happened, and 24 hours in it.
		err = h.store.Update(ctx, u, task, store.Patch{Log: &store.TimeLog{
			Day: core.Day(day), Minutes: minutes, Note: r.PostFormValue("note"),
		}})
	}
	back := dayURL(h.app.Today())
	if ok {
		back = dayURL(core.Day(day))
	}
	if next != "" {
		back = core.SafeNext(next)
	}
	// A locked day has nothing to correct here: the message goes back with them.
	var no store.InputError
	locked := false
	if ok && errors.As(err, &no) {
		status, serr := store.DayStatus(ctx, h.app.RDB, u.ID, core.Day(day))
		if serr != nil {
			h.app.ServerError(w, r, serr)
			return
		}
		locked = store.DayLocked(status)
	}
	if locked || !errors.As(err, &no) {
		h.done(w, r, u, back, "Logged "+core.FormatMinutes(minutes)+".", err)
		return
	}
	d := logPage{
		Error: string(no), Task: task, Day: dayText, Today: h.app.Today(),
		Hours: r.PostFormValue("hours"), Note: r.PostFormValue("note"),
	}
	if next != "" {
		d.Next = back
	}
	if ok {
		d.Day = core.Day(day)
	}
	if d.Tasks, err = h.picker(ctx, u, task); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "log.html", core.Page{Title: "Log time", Nav: "hours", Data: d, Status: http.StatusBadRequest})
}

// reopen unlocks a day u submitted. An approved day stays locked.
func (h *handler) reopen(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	back := "/hours"
	day, ok := parseDay(r.PostFormValue("day"))
	if ok {
		back = dayURL(core.Day(day))
	}
	if next := r.PostFormValue("next"); next != "" {
		back = core.SafeNext(next)
	}
	if !ok {
		h.done(w, r, u, back, "", store.InputError("Choose a day."))
		return
	}
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		status, err := store.DayStatus(ctx, tx, u.ID, core.Day(day))
		switch {
		case err != nil:
			return err
		case status == store.DayApproved:
			return store.InputError("That day is approved, so it cannot be reopened. Ask a lead to send it back.")
		case status != store.DaySubmitted:
			return nil // already open
		}
		_, err = tx.ExecContext(ctx, `UPDATE diary_days SET status = 'draft' WHERE user_id = ? AND day = ?`,
			u.ID, core.Day(day))
		return err
	})
	h.done(w, r, u, back, "The day is open. Submit it again when you are done.", err)
}
