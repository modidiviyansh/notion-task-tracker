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
	"updesk/internal/store"
)

type waiting struct {
	UserID      int64
	Name        string
	Week        string
	SubmittedAt string
	Days        int
	Minutes     int
}

type queueData struct {
	Weeks    []waiting
	Pager    core.Pager
	From, To string // what the export form starts with
}

// queue is one row per person and week that has submitted days.
func (h *handler) queue(w http.ResponseWriter, r *http.Request, u *core.User) {
	today := h.app.Today()
	d := queueData{From: today[:8] + "01", To: today}
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(r.Context(), `SELECT d.user_id, p.name,
			date(d.day, 'weekday 0', '-6 days') AS week, max(d.submitted_at), count(*),
			COALESCE(sum((SELECT sum(a.minutes) FROM all_time a WHERE a.user_id = d.user_id AND a.day = d.day)), 0)
		FROM diary_days d
		JOIN users p ON p.id = d.user_id
		WHERE d.status = 'submitted' AND `+may+`
		GROUP BY d.user_id, week
		ORDER BY week, p.name COLLATE NOCASE, d.user_id
		LIMIT ? OFFSET ?`, append(args, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)...)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var x waiting
		if err := rows.Scan(&x.UserID, &x.Name, &x.Week, &x.SubmittedAt, &x.Days, &x.Minutes); err != nil {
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
	SubmittedAt string // the latest among the submitted days, "" if none
	CanApprove  bool
	CanSendBack bool
	Fix, Reason string // why sending back was refused, and the reason typed
}

// target reads {user} and {week} from the path; week must be a Monday.
func target(r *http.Request) (user int64, week string, ok bool) {
	user, week = id(r.PathValue("user")), r.PathValue("week")
	day, ok := parseDay(week)
	return user, week, ok && user > 0 && core.Day(monday(day)) == week
}

// decisionState is what a decision on a week is checked against.
const decisionState = `SELECT count(*),
		COALESCE(sum(status = 'submitted'), 0), COALESCE(sum(status = 'approved'), 0),
		COALESCE(max(CASE WHEN status = 'submitted' THEN submitted_at END), '')
	FROM diary_days WHERE user_id = ? AND day BETWEEN ? AND date(?, '+6 days')`

func (h *handler) review(w http.ResponseWriter, r *http.Request, u *core.User) {
	user, week, ok := target(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	h.renderReview(w, r, u, user, week, reviewData{}, http.StatusOK)
}

func (h *handler) renderReview(w http.ResponseWriter, r *http.Request, u *core.User, user int64, week string, d reviewData, status int) {
	ctx := r.Context()
	d.UserID = user
	may, args := core.Decides(u, "p")
	err := h.app.RDB.QueryRowContext(ctx, `SELECT p.name FROM users p WHERE p.id = ? AND `+may,
		append([]any{user}, args...)...).Scan(&d.Name)
	if errors.Is(err, sql.ErrNoRows) {
		h.app.NotFound(w, r, u)
		return
	}
	var days, submitted, approved int
	if err == nil {
		err = h.app.RDB.QueryRowContext(ctx, decisionState, user, week, week).Scan(&days, &submitted, &approved, &d.SubmittedAt)
	}
	if err == nil {
		d.CanApprove, d.CanSendBack = submitted > 0, submitted+approved > 0
		start, _ := parseDay(week)
		d.weekData, err = h.loadWeek(r, u, user, start)
	}
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "review.html", core.Page{Title: "Review hours", Nav: "hours", Data: d, Status: status})
}

// decide approves a week's submitted days, or sends back its submitted and
// approved ones. submitted_at in the form ties the decision to what the lead was
// looking at: a day submitted since then is not decided by an old page. A week
// this lead may not decide is "not found". "next", a local path, says where to go
// back to.
func (h *handler) decide(w http.ResponseWriter, r *http.Request, u *core.User, status, ok string) {
	ctx := r.Context()
	user, week, valid := target(r)
	if !valid {
		h.app.NotFound(w, r, u)
		return
	}
	var note string
	var err error
	if status == store.DaySentBack {
		if note, err = store.CheckNote(r.PostFormValue("note")); err != nil {
			err = store.InputError("Say why you are sending it back, in up to 500 characters.")
		}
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
			var days, submitted, approved int
			var latest string
			if err := tx.QueryRowContext(ctx, decisionState, user, week, week).Scan(&days, &submitted, &approved, &latest); err != nil {
				return err
			}
			from, kind, count := "status = 'submitted'", "hours_approved", submitted
			if status == store.DaySentBack {
				from, kind, count = "status IN ('submitted','approved')", "hours_rejected", submitted+approved
			}
			switch {
			case days == 0:
				return errNotFound
			case count == 0:
				return store.InputError("That week has nothing waiting for a decision.")
			case latest != r.PostFormValue("submitted_at"):
				return store.InputError("A day was submitted again. Look at the week once more.")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE diary_days SET status = ?, note = ?, decided_by = ?, decided_at = ?
				WHERE user_id = ? AND day BETWEEN ? AND date(?, '+6 days') AND `+from,
				status, note, u.ID, core.Stamp(h.app.Now()), user, week, week); err != nil {
				return err
			}
			return h.app.Notify(ctx, tx, core.InboxItem{
				UserID: user, ActorID: u.ID, Kind: kind, WeekStart: week, WeekUser: user,
			})
		})
	}
	var no store.InputError
	if status == store.DaySentBack && errors.As(err, &no) {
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
	h.decide(w, r, u, store.DayApproved, "Approved and locked.")
}

func (h *handler) reject(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.decide(w, r, u, store.DaySentBack, "Sent back. Those days are open again.")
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
		h.done(w, r, u, "/hours/approvals", "", store.InputError("Choose a from and to date, no more than a year apart."))
		return
	}
	rows, err := h.app.RDB.QueryContext(r.Context(), `SELECT a.day, p.name, p.email, a.kind, COALESCE(pr.name,''),
			COALESCE(a.task_id,0), COALESCE(t.title,''), a.minutes, a.note, COALESCE(d.status,'draft')
		FROM all_time a
		JOIN users p ON p.id = a.user_id
		LEFT JOIN tasks t ON t.id = a.task_id
		LEFT JOIN projects pr ON pr.id = a.project_id
		LEFT JOIN diary_days d ON d.user_id = a.user_id AND d.day = a.day
		WHERE a.day BETWEEN ? AND ?
		ORDER BY a.day, p.name COLLATE NOCASE, a.created_at, a.kind, a.id`, from, to)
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
	out.Write([]string{"Date", "Person", "Email", "Kind", "Project", "Task", "Title", "Hours", "Minutes", "Note", "Day status"})
	for rows.Next() {
		var day, name, email, kind, project, title, note, status, key string
		var task int64
		var minutes int
		if err := rows.Scan(&day, &name, &email, &kind, &project, &task, &title, &minutes, &note, &status); err != nil {
			abort(err)
		}
		if task > 0 {
			key = core.Key(task)
		}
		out.Write([]string{day, neutral(name), neutral(email), kind, neutral(project), key, neutral(title),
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
