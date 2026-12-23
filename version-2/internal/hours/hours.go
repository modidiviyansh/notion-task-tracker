package hours

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	maxDayMinutes = 24 * 60
	maxNote       = 500 // characters
	pickerSize    = 200
)

var funcs = template.FuncMap{
	"weekday": func(day string) string {
		t, err := core.ParseDay(day)
		if err != nil {
			return ""
		}
		return t.Format("Mon")
	},
	"sheetLabel": func(status string) string {
		switch status {
		case "submitted":
			return "Submitted"
		case "approved":
			return "Approved"
		case "rejected":
			return "Sent back"
		}
		return "Not submitted"
	},
}

var (
	decimalRE = regexp.MustCompile(`^([0-9]{0,2})(?:\.([0-9]{1,2}))?$`)
	clockRE   = regexp.MustCompile(`^([0-9]{1,2}):([0-5][0-9])$`)
)

// parseMinutes reads "1.5", ".25" or "1:30" as minutes, 1 to 24 hours.
func parseMinutes(s string) (int, error) {
	bad := refusal("Write hours like 1.5 or 1:30, up to 24.")
	s = strings.TrimSpace(s)
	var minutes int
	if m := clockRE.FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[1])
		min, _ := strconv.Atoi(m[2])
		minutes = h*60 + min
	} else if m := decimalRE.FindStringSubmatch(s); m != nil && s != "" {
		h, _ := strconv.Atoi(m[1]) // "" is 0
		hundredths, _ := strconv.Atoi((m[2] + "00")[:2])
		minutes = h*60 + (hundredths*60+50)/100
	} else {
		return 0, bad
	}
	if minutes < 1 || minutes > maxDayMinutes {
		return 0, bad
	}
	return minutes, nil
}

// formatHours formats minutes for an editable input so parseMinutes reads it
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

func weekURL(week string) string { return "/hours?week=" + week }
func dayURL(day string) string   { return "/hours?day=" + day }

// cleanNote makes one tidy line.
func cleanNote(s string) (string, error) {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))), " ")
	if len([]rune(s)) > maxNote {
		return "", refusal("Keep the note under 500 characters.")
	}
	return s, nil
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type sheet struct {
	Status      string // "" not submitted, submitted, approved, rejected
	Note        string
	SubmittedAt string
}

// Locked weeks take no changes.
func (s sheet) Locked() bool { return s.Status == "submitted" || s.Status == "approved" }

func readSheet(ctx context.Context, q querier, user int64, week string) (sheet, error) {
	var s sheet
	err := q.QueryRowContext(ctx, `SELECT status, note, submitted_at FROM timesheets WHERE user_id = ? AND week_start = ?`,
		user, week).Scan(&s.Status, &s.Note, &s.SubmittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return sheet{}, nil
	}
	return s, err
}

// open refuses a change to a locked week.
func open(ctx context.Context, tx *sql.Tx, user int64, week string) error {
	s, err := readSheet(ctx, tx, user, week)
	if err == nil && s.Locked() {
		return refusal("That week is " + s.Status + ", so it is locked.")
	}
	return err
}

type entry struct {
	ID, TaskID int64
	Day        string
	Minutes    int
	Note       string
	Title      string
	Seen       bool // the viewer may still see the task; Title is empty if not
}

type dayTotal struct {
	Day     string
	Minutes int
}

type weekData struct {
	Week, End string // Monday and Sunday
	Prev      string // the Mondays before and after
	Next      string
	Days      []dayTotal
	Total     int
	Entries   []entry
	Pager     core.Pager
	Sheet     sheet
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
	if d.Sheet, err = readSheet(ctx, h.app.RDB, owner, d.Week); err != nil {
		return d, err
	}
	totals := map[string]int{}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM time_entries
		WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`, owner, d.Week, d.End)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var m int
		if err := rows.Scan(&day, &m); err != nil {
			return d, err
		}
		totals[day] = m
		d.Total += m
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	for i := range 7 {
		day := core.Day(start.AddDate(0, 0, i))
		d.Days = append(d.Days, dayTotal{day, totals[day]})
	}

	vis, args := store.Visible(viewer, "t")
	args = append(args, owner, d.Week, d.End, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)
	list, err := h.app.RDB.QueryContext(ctx, `SELECT e.id, e.task_id, e.day, e.minutes, e.note,
			CASE WHEN `+vis+` THEN t.title ELSE '' END
		FROM time_entries e JOIN tasks t ON t.id = e.task_id
		WHERE e.user_id = ? AND e.day BETWEEN ? AND ?
		ORDER BY e.day, e.id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return d, err
	}
	defer list.Close()
	for list.Next() {
		var e entry
		if err := list.Scan(&e.ID, &e.TaskID, &e.Day, &e.Minutes, &e.Note, &e.Title); err != nil {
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

type taskOption struct {
	ID    int64
	Title string
}

// picker lists the tasks offered in the form: the viewer's own tasks that are
// open or finished lately. picked is offered too when visible.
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

// meta loads other weeks that were sent back to u, and the count of submitted
// weeks waiting for u to decide.
func (h *handler) meta(ctx context.Context, u *core.User, excludeWeek string) (sentBack []string, waiting int, err error) {
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT week_start FROM timesheets
		WHERE user_id = ? AND status = 'rejected' AND week_start <> ? ORDER BY week_start DESC LIMIT 5`, u.ID, excludeWeek)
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
		if err := h.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM timesheets s JOIN users p ON p.id = s.user_id
			WHERE s.status = 'submitted' AND `+may, args...).Scan(&waiting); err != nil {
			return nil, 0, err
		}
	}
	return sentBack, waiting, nil
}

type pageData struct {
	weekData
	Tasks     []taskOption
	Picked    int64
	Day       string   // what the form starts with
	Today     string   // the latest day that can be logged
	CanSubmit bool     // open, has hours, not in the future
	SentBack  []string // other weeks waiting to be fixed
	Waiting   int      // weeks for this lead to decide
	Typed     typed
}

// typed is what a refused entry held, to fill the form again.
type typed struct {
	Hours, Note string
	Back        string // the task page to return to once it is logged
	Error       string
}

func (h *handler) week(w http.ResponseWriter, r *http.Request, u *core.User) {
	start := h.thisWeek()
	if t, ok := parseDay(r.URL.Query().Get("week")); ok {
		start = monday(t)
	}
	h.renderWeek(w, r, u, start, pageData{Picked: id(r.URL.Query().Get("task"))}, http.StatusOK)
}

// renderWeek shows one week of u's own. d carries what the form starts with.
func (h *handler) renderWeek(w http.ResponseWriter, r *http.Request, u *core.User, start time.Time, d pageData, status int) {
	ctx := r.Context()
	now := h.thisWeek()
	week, err := h.loadWeek(r, u, u.ID, start)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d.weekData, d.Today = week, h.app.Today()
	if d.Typed.Error == "" {
		d.Day = d.Today
		if !start.Equal(now) {
			d.Day = d.Week
		}
	}
	d.CanSubmit = !d.Sheet.Locked() && d.Total > 0 && !start.After(now)
	if d.Typed.Error != "" || !d.Sheet.Locked() && !start.After(now) {
		if d.Tasks, err = h.picker(ctx, u, d.Picked); err != nil {
			h.app.ServerError(w, r, err)
			return
		}
	}
	if d.SentBack, d.Waiting, err = h.meta(ctx, u, d.Week); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "week.html", core.Page{Title: "UpHours", Nav: "hours", Data: d, Status: status})
}

// add logs time for the signed-in person. The task page posts here too, with
// next set to come back to itself.
func (h *handler) add(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	next := r.PostFormValue("next")
	back := "/hours"
	if next != "" {
		back = core.SafeNext(next)
	}
	dayText := strings.TrimSpace(r.PostFormValue("day"))
	if dayText == "" {
		dayText = h.app.Today()
	}
	day, ok := parseDay(dayText)
	start := h.thisWeek()
	if ok {
		start = monday(day)
	}
	week := core.Day(start)
	if next == "" {
		back = weekURL(week)
	}

	var minutes int
	var locked bool
	task := id(r.PostFormValue("task_id"))
	note, err := cleanNote(r.PostFormValue("note"))
	if err == nil {
		minutes, err = parseMinutes(r.PostFormValue("hours"))
	}
	switch {
	case !ok:
		err = refusal("Choose a day.")
	case err != nil:
	case core.Day(day) > h.app.Today():
		err = refusal("That day has not happened yet.")
	case task == 0:
		err = refusal("Choose a task.")
	default:
		err = h.app.Tx(ctx, func(tx *sql.Tx) error {
			ok, err := store.CanSee(ctx, tx, u, task)
			if err != nil {
				return err
			}
			if !ok {
				return errNotFound
			}
			if err := open(ctx, tx, u.ID, week); err != nil {
				locked = true
				return err
			}
			var logged int
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(minutes),0) FROM time_entries WHERE user_id = ? AND day = ?`,
				u.ID, core.Day(day)).Scan(&logged); err != nil {
				return err
			}
			if logged+minutes > maxDayMinutes {
				return refusal("A day holds 24 hours. You already have " + core.FormatMinutes(logged) + " on that one.")
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
				VALUES (?,?,?,?,?,?)`, u.ID, task, core.Day(day), minutes, note, core.Stamp(h.app.Now()))
			return err
		})
	}
	var no refusal
	if errors.As(err, &no) && !locked {
		if back == "/hours" || strings.HasPrefix(back, "/hours?day=") {
			dayStr := h.app.Today()
			if ok && core.Day(day) <= dayStr {
				dayStr = core.Day(day)
			}
			as := r.Clone(ctx)
			as.URL.RawQuery = "day=" + dayStr
			h.renderDay(w, as, u, dayStr, dayData{
				Picked: task,
				AddTyped: typed{
					Hours: r.PostFormValue("hours"), Note: r.PostFormValue("note"), Error: string(no),
				},
			}, nil, http.StatusBadRequest)
			return
		}
		// Something to correct: show the week's form again, still filled in,
		// also when the entry came from a task page.
		d := pageData{Picked: task, Day: dayText, Typed: typed{
			Hours: r.PostFormValue("hours"), Note: r.PostFormValue("note"), Error: string(no),
		}}
		if next != "" {
			d.Typed.Back = back
		}
		as := r.Clone(ctx) // so that the page's own links stay on this week
		as.URL.RawQuery = "week=" + week
		h.renderWeek(w, as, u, start, d, http.StatusBadRequest)
		return
	}
	h.done(w, r, u, back, "Logged "+core.FormatMinutes(minutes)+".", err)
}

// remove deletes one of the person's own entries from an open week.
func (h *handler) remove(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	entryID := id(r.PathValue("id"))
	back := "/hours"
	next := r.PostFormValue("next")
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		var dayText string
		err := tx.QueryRowContext(ctx, `SELECT day FROM time_entries WHERE id = ? AND user_id = ?`, entryID, u.ID).Scan(&dayText)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		day, err := core.ParseDay(dayText)
		if err != nil {
			return err
		}
		week := core.Day(monday(day))
		back = weekURL(week)
		if next != "" {
			back = core.SafeNext(next)
		}
		if err := open(ctx, tx, u.ID, week); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM time_entries WHERE id = ? AND user_id = ?`, entryID, u.ID)
		return err
	})
	h.done(w, r, u, back, "Entry removed.", err)
}

// submit sends the person's week for approval, which locks it.
func (h *handler) submit(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	day, ok := parseDay(r.PostFormValue("week"))
	if !ok {
		h.done(w, r, u, "/hours", "", refusal("Choose a week."))
		return
	}
	start := monday(day)
	week, end := core.Day(start), core.Day(start.AddDate(0, 0, 6))
	back := weekURL(week)
	if next := r.PostFormValue("next"); next != "" {
		back = core.SafeNext(next)
	}
	var err error
	if start.After(h.thisWeek()) {
		err = refusal("That week has not started yet.")
	} else {
		err = h.app.Tx(ctx, func(tx *sql.Tx) error {
			if err := open(ctx, tx, u.ID, week); err != nil {
				return err
			}
			var entries int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM time_entries WHERE user_id = ? AND day BETWEEN ? AND ?`,
				u.ID, week, end).Scan(&entries); err != nil {
				return err
			}
			if entries == 0 {
				return refusal("Log some hours before you submit the week.")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO timesheets (user_id, week_start, status, submitted_at)
				VALUES (?,?,'submitted',?)
				ON CONFLICT (user_id, week_start) DO UPDATE SET status = 'submitted', note = '',
					submitted_at = excluded.submitted_at, decided_by = NULL, decided_at = NULL`,
				u.ID, week, core.Stamp(h.app.Now())); err != nil {
				return err
			}
			return h.app.NotifyDeciders(ctx, tx, u.ID, core.InboxItem{
				Kind: "hours_submitted", WeekStart: week, WeekUser: u.ID,
			})
		})
	}
	h.done(w, r, u, back, "Week submitted. It is locked while it waits for approval.", err)
}
