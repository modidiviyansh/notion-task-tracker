package hours

import (
	"database/sql"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"updesk/internal/core"
)

type waiting struct {
	UserID      int64
	Name        string
	Week        string
	SubmittedAt string
	Minutes     int
	Entries     int
}

type queueData struct {
	Weeks    []waiting
	Pager    core.Pager
	From, To string // what the export form starts with
}

func (h *handler) queue(w http.ResponseWriter, r *http.Request, u *core.User) {
	today := h.app.Today()
	d := queueData{From: today[:8] + "01", To: today}
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(r.Context(), `SELECT s.user_id, p.name, s.week_start, s.submitted_at,
			COALESCE(sum(e.minutes),0), count(e.id)
		FROM timesheets s
		JOIN users p ON p.id = s.user_id
		LEFT JOIN time_entries e ON e.user_id = s.user_id AND e.day BETWEEN s.week_start AND date(s.week_start, '+6 days')
		WHERE s.status = 'submitted' AND `+may+`
		GROUP BY s.user_id, s.week_start
		ORDER BY s.week_start, p.name COLLATE NOCASE, s.user_id
		LIMIT ? OFFSET ?`, append(args, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)...)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x waiting
		if err := rows.Scan(&x.UserID, &x.Name, &x.Week, &x.SubmittedAt, &x.Minutes, &x.Entries); err != nil {
			h.app.ServerError(w, r, err)
			return
		}
		d.Weeks = append(d.Weeks, x)
	}
	if err := rows.Err(); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d.Pager = core.NewPager(r, len(d.Weeks) > core.PageSize)
	d.Weeks = d.Weeks[:min(len(d.Weeks), core.PageSize)]
	h.views.Render(w, r, u, "approvals.html", core.Page{Title: "Hours to approve", Nav: "hours", Data: d})
}

type reviewData struct {
	weekData
	UserID      int64
	Name        string
	Fix, Reason string // why sending back was refused, and the reason typed
}

// target reads {user} and {week} from the path; week must be a Monday.
func target(r *http.Request) (user int64, week string, ok bool) {
	user, week = id(r.PathValue("user")), r.PathValue("week")
	day, ok := parseDay(week)
	return user, week, ok && user > 0 && core.Day(monday(day)) == week
}

func (h *handler) review(w http.ResponseWriter, r *http.Request, u *core.User) {
	user, week, ok := target(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	h.renderReview(w, r, u, user, week, reviewData{}, http.StatusOK)
}

func (h *handler) renderReview(w http.ResponseWriter, r *http.Request, u *core.User, user int64, week string, d reviewData, status int) {
	d.UserID = user
	may, args := core.Decides(u, "p")
	err := h.app.RDB.QueryRowContext(r.Context(), `SELECT p.name FROM timesheets s JOIN users p ON p.id = s.user_id
		WHERE s.user_id = ? AND s.week_start = ? AND `+may, append([]any{user, week}, args...)...).Scan(&d.Name)
	if errors.Is(err, sql.ErrNoRows) {
		h.app.NotFound(w, r, u)
		return
	}
	if err == nil {
		start, _ := parseDay(week)
		d.weekData, err = h.loadWeek(r, u, user, start)
	}
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "review.html", core.Page{Title: "Review hours", Nav: "hours", Data: d, Status: status})
}

// decide approves or sends back a submitted week. submitted_at in the form ties
// the decision to what the lead was looking at: a week sent back, changed and
// submitted again since then is not decided by an old page. A week this lead may
// not decide is "not found". "next", a local path, says where to go back to.
func (h *handler) decide(w http.ResponseWriter, r *http.Request, u *core.User, status, ok string) {
	ctx := r.Context()
	user, week, valid := target(r)
	if !valid {
		h.app.NotFound(w, r, u)
		return
	}
	note, err := cleanNote(r.PostFormValue("note"))
	if status == "approved" {
		note, err = "", nil
	} else if err == nil && note == "" {
		err = refusal("Say why you are sending it back.")
	}
	if err == nil {
		err = h.app.Tx(ctx, func(tx *sql.Tx) error {
			may, args := core.Decides(u, "p")
			var one int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM users p WHERE p.id = ? AND `+may,
				append([]any{user}, args...)...).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return errNotFound
			}
			if err != nil {
				return err
			}
			s, err := readSheet(ctx, tx, user, week)
			switch {
			case err != nil:
				return err
			case s.Status == "":
				return errNotFound
			case s.Status != "submitted":
				return refusal("That week is no longer waiting for a decision.")
			case s.SubmittedAt != r.PostFormValue("submitted_at"):
				return refusal("That week was submitted again. Look at it once more.")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE timesheets SET status = ?, note = ?, decided_by = ?, decided_at = ?
				WHERE user_id = ? AND week_start = ?`, status, note, u.ID, core.Stamp(h.app.Now()), user, week); err != nil {
				return err
			}
			return h.app.Notify(ctx, tx, core.InboxItem{
				UserID: user, ActorID: u.ID, Kind: "hours_" + status, WeekStart: week, WeekUser: user,
			})
		})
	}
	var no refusal
	if status == "rejected" && errors.As(err, &no) {
		as := r.Clone(ctx) // so that the page's own links lead to the review
		as.URL.Path, as.URL.RawQuery = "/hours/approvals/"+strconv.FormatInt(user, 10)+"/"+week, ""
		h.renderReview(w, as, u, user, week, reviewData{Fix: string(no), Reason: r.PostFormValue("note")}, http.StatusBadRequest)
		return
	}
	back := "/hours/approvals"
	if next := r.PostFormValue("next"); next != "" {
		back = core.SafeNext(next)
	}
	h.done(w, r, u, back, ok, err)
}

func (h *handler) approve(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.decide(w, r, u, "approved", "Approved and locked.")
}

func (h *handler) reject(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.decide(w, r, u, "rejected", "Sent back. The week is open again.")
}

// neutral stops a spreadsheet from running a cell as a formula.
func neutral(s string) string {
	if s == "" {
		return s
	}
	if t := strings.TrimLeft(s, " "); s[0] == '\t' || s[0] == '\r' || s[0] == '\n' ||
		t != "" && strings.ContainsRune("=+-@", rune(t[0])) {
		return "'" + s
	}
	return s
}

// export sends every entry in a date range as CSV.
func (h *handler) export(w http.ResponseWriter, r *http.Request, u *core.User) {
	from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
	first, ok1 := parseDay(from)
	last, ok2 := parseDay(to)
	if !ok1 || !ok2 || last.Before(first) || last.After(first.AddDate(1, 0, 0)) {
		h.done(w, r, u, "/hours/approvals", "", refusal("Choose a from and to date, no more than a year apart."))
		return
	}
	rows, err := h.app.RDB.QueryContext(r.Context(), `SELECT e.day, p.name, p.email, COALESCE(pr.name,''),
			e.task_id, t.title, e.minutes, e.note, COALESCE(s.status,'')
		FROM time_entries e
		JOIN users p ON p.id = e.user_id
		JOIN tasks t ON t.id = e.task_id
		LEFT JOIN projects pr ON pr.id = t.project_id
		LEFT JOIN timesheets s ON s.user_id = e.user_id AND s.week_start = date(e.day, 'weekday 0', '-6 days')
		WHERE e.day BETWEEN ? AND ?
		ORDER BY e.day, p.name COLLATE NOCASE, e.id`, from, to)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	defer rows.Close()

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="updesk-hours-`+from+`-to-`+to+`.csv"`)
	// Past this point the status is sent; a failure aborts the connection so
	// that half a file is never taken for a whole one.
	abort := func(err error) {
		h.app.Log.Error("hours export", "error", err)
		panic(http.ErrAbortHandler)
	}
	if _, err := io.WriteString(w, "\ufeff"); err != nil { // so Excel reads UTF-8
		abort(err)
	}
	out := csv.NewWriter(w)
	out.Write([]string{"Date", "Person", "Email", "Project", "Task", "Title", "Hours", "Minutes", "Note", "Week"})
	for rows.Next() {
		var day, name, email, project, title, note, status string
		var task int64
		var minutes int
		if err := rows.Scan(&day, &name, &email, &project, &task, &title, &minutes, &note, &status); err != nil {
			abort(err)
		}
		if status == "" {
			status = "open"
		}
		out.Write([]string{day, neutral(name), neutral(email), neutral(project), core.Key(task), neutral(title),
			strconv.FormatFloat(float64(minutes)/60, 'f', 2, 64), strconv.Itoa(minutes), neutral(note), status})
	}
	if err := rows.Err(); err != nil {
		abort(err)
	}
	out.Flush()
	if err := out.Error(); err != nil {
		abort(err)
	}
}
