// Package leave: UpLeave. A person asks for days off and an admin or a team
// manager approves or rejects (core.Decides says whose). A request's kind and
// reason are for its owner and whoever may decide it; everyone else learns only
// the name and dates of approved leave.
package leave

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"updesk/internal/core"
)

//go:embed templates/*.html
var templates embed.FS

const (
	maxText   = 500 // characters of a reason or note
	maxDays   = 366
	awayAhead = 60 // days shown in "who is away"
)

var (
	kindLabels   = map[string]string{"casual": "Casual", "sick": "Sick", "other": "Other"}
	statusLabels = map[string]string{"pending": "Pending", "approved": "Approved", "rejected": "Rejected", "cancelled": "Cancelled"}
)

var funcs = template.FuncMap{
	"kindLabel":  func(s string) string { return kindLabels[s] },
	"leaveLabel": func(s string) string { return statusLabels[s] },
}

type handler struct {
	app   *core.App
	views *core.Views
}

// Register adds the routes of UpLeave.
func Register(app *core.App) {
	h := &handler{app: app}
	h.views = app.ViewsFunc(templates, funcs, "templates/*.html")

	app.Page("GET /leave", h.page)
	app.Page("POST /leave", h.request)
	app.Page("POST /leave/{id}/cancel", h.cancel)

	app.LeadPage("GET /leave/approvals", h.queue)
	app.LeadPage("POST /leave/{id}/approve", h.approve)
	app.LeadPage("POST /leave/{id}/reject", h.reject)
}

// refusal is a message for the person who asked, not a fault.
type refusal string

func (e refusal) Error() string { return string(e) }

var errNotFound = errors.New("not found")

// done reports the outcome of a change and goes back.
func (h *handler) done(w http.ResponseWriter, r *http.Request, u *core.User, back, ok string, err error) {
	var no refusal
	switch {
	case err == nil:
		h.app.Flash(w, "ok", ok)
	case errors.As(err, &no):
		h.app.Flash(w, "error", string(no))
	case errors.Is(err, errNotFound):
		h.app.NotFound(w, r, u)
		return
	default:
		h.app.ServerError(w, r, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

type leave struct {
	ID         int64
	Name       string // only in the approval queue
	Kind       string
	Start, End string
	Half       bool
	Reason     string
	Status     string
	Note       string // the decider's
	CreatedAt  string
}

// away is all that anyone else learns about approved leave.
type away struct {
	Name       string
	Start, End string
	Half       bool
}

type pageData struct {
	Mine    []leave
	Pager   core.Pager
	Away    []away
	Today   string
	Waiting int       // requests for this lead to decide
	Form    typedForm // what was typed, when the request was refused
	Error   string
}

type typedForm struct {
	Kind, From, To, Reason string
	Half                   bool
}

func (h *handler) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.render(w, r, u, pageData{}, http.StatusOK)
}

func (h *handler) render(w http.ResponseWriter, r *http.Request, u *core.User, d pageData, status int) {
	ctx := r.Context()
	d.Today = h.app.Today()
	var err error
	d.Mine, err = h.leaves(ctx, `SELECT l.id, '', l.kind, l.start_date, l.end_date, l.half_day, l.reason, l.status,
			l.decided_note, l.created_at
		FROM leave_requests l WHERE l.user_id = ? ORDER BY l.start_date DESC, l.id DESC LIMIT ? OFFSET ?`,
		u.ID, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d.Pager = core.NewPager(r, len(d.Mine) > core.PageSize)
	d.Mine = d.Mine[:min(len(d.Mine), core.PageSize)]

	if d.Away, err = h.whoIsAway(ctx, d.Today); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	if u.IsLead() {
		may, args := core.Decides(u, "p")
		if err := h.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM leave_requests l JOIN users p ON p.id = l.user_id
			WHERE l.status = 'pending' AND `+may, args...).Scan(&d.Waiting); err != nil {
			h.app.ServerError(w, r, err)
			return
		}
	}
	h.views.Render(w, r, u, "leave.html", core.Page{Title: "UpLeave", Nav: "leave", Data: d, Status: status})
}

func (h *handler) leaves(ctx context.Context, query string, args ...any) ([]leave, error) {
	rows, err := h.app.RDB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []leave
	for rows.Next() {
		var l leave
		if err := rows.Scan(&l.ID, &l.Name, &l.Kind, &l.Start, &l.End, &l.Half, &l.Reason, &l.Status, &l.Note, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// whoIsAway lists approved leave from today on. It selects names and dates only,
// so there is nothing private to leak into the page.
func (h *handler) whoIsAway(ctx context.Context, today string) ([]away, error) {
	from, err := core.ParseDay(today)
	if err != nil {
		return nil, err
	}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT p.name, l.start_date, l.end_date, l.half_day
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'approved' AND p.active = 1 AND l.end_date >= ? AND l.start_date <= ?
		ORDER BY l.start_date, p.name COLLATE NOCASE, l.id LIMIT ?`,
		today, core.Day(from.AddDate(0, 0, awayAhead)), core.PageSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []away
	for rows.Next() {
		var a away
		if err := rows.Scan(&a.Name, &a.Start, &a.End, &a.Half); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// cleanText makes one tidy line.
func cleanText(s string) (string, error) {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))), " ")
	if len([]rune(s)) > maxText {
		return "", refusal("Keep it under 500 characters.")
	}
	return s, nil
}

func parseDay(s string) (time.Time, bool) {
	t, err := core.ParseDay(strings.TrimSpace(s))
	return t, err == nil && t.Year() >= 2000 && t.Year() <= 2100
}

// requestForm reads and checks a new request. An empty "to" means one day.
func requestForm(r *http.Request) (l leave, err error) {
	l.Kind = r.PostFormValue("kind")
	if kindLabels[l.Kind] == "" {
		return l, refusal("Choose what kind of leave it is.")
	}
	start, ok := parseDay(r.PostFormValue("from"))
	if !ok {
		return l, refusal("Choose the first day.")
	}
	end := start
	if to := r.PostFormValue("to"); to != "" {
		if end, ok = parseDay(to); !ok {
			return l, refusal("Choose the last day.")
		}
	}
	if end.Before(start) {
		return l, refusal("The last day is before the first.")
	}
	if end.After(start.AddDate(0, 0, maxDays-1)) {
		return l, refusal("That is more than a year. Ask for less.")
	}
	l.Start, l.End = core.Day(start), core.Day(end)
	l.Half = r.PostFormValue("half_day") != ""
	if l.Half && l.Start != l.End {
		return l, refusal("A half day is a single day.")
	}
	l.Reason, err = cleanText(r.PostFormValue("reason"))
	return l, err
}

func (h *handler) request(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	l, err := requestForm(r)
	if err == nil {
		err = h.app.Tx(ctx, func(tx *sql.Tx) error {
			var clashes int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM leave_requests
				WHERE user_id = ? AND status IN ('pending','approved') AND start_date <= ? AND end_date >= ?`,
				u.ID, l.End, l.Start).Scan(&clashes); err != nil {
				return err
			}
			if clashes > 0 {
				return refusal("You already have leave pending or approved on some of those days.")
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, half_day, reason, created_at)
				VALUES (?,?,?,?,?,?,?)`, u.ID, l.Kind, l.Start, l.End, l.Half, l.Reason, core.Stamp(h.app.Now()))
			if err != nil {
				return err
			}
			leaveID, err := res.LastInsertId()
			if err != nil {
				return err
			}
			return h.app.NotifyDeciders(ctx, tx, u.ID, core.InboxItem{Kind: "leave_asked", LeaveID: leaveID})
		})
	}
	if err == nil {
		h.app.Chat(context.WithoutCancel(ctx), h.chatText(u.Name, l.Start, l.End))
	}
	var no refusal
	if errors.As(err, &no) { // show the form again, still filled in
		h.render(w, r, u, pageData{Error: string(no), Form: typedForm{
			Kind: r.PostFormValue("kind"), From: r.PostFormValue("from"), To: r.PostFormValue("to"),
			Reason: r.PostFormValue("reason"), Half: r.PostFormValue("half_day") != "",
		}}, http.StatusBadRequest)
		return
	}
	h.done(w, r, u, "/leave", "Request sent. It is waiting for approval.", err)
}

// chatText formats a new leave request for Google Chat: name and dates only,
// never the reason or kind.
func (h *handler) chatText(name, start, end string) string {
	dates := core.FormatDate(start, h.app.Now())
	if end != "" && end != start {
		dates += " to " + core.FormatDate(end, h.app.Now())
	}
	return "*Leave request:* " + core.ChatEscape(name) + ", " + dates + "\n" + h.app.Config.BaseURL + "/leave/approvals"
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// cancel withdraws the person's own pending request. Anyone else's, admins
// included, is "not found".
func (h *handler) cancel(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	id := pathID(r)
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM leave_requests WHERE id = ? AND user_id = ?`, id, u.ID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if status != "pending" {
			return refusal("Only a pending request can be cancelled.")
		}
		_, err = tx.ExecContext(ctx, `UPDATE leave_requests SET status = 'cancelled' WHERE id = ?`, id)
		return err
	})
	h.done(w, r, u, "/leave", "Request cancelled.", err)
}

type queueData struct {
	Requests []leave
	Pager    core.Pager
}

func (h *handler) queue(w http.ResponseWriter, r *http.Request, u *core.User) {
	may, args := core.Decides(u, "p")
	list, err := h.leaves(r.Context(), `SELECT l.id, p.name, l.kind, l.start_date, l.end_date, l.half_day, l.reason,
			l.status, l.decided_note, l.created_at
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'pending' AND `+may+` ORDER BY l.start_date, l.id LIMIT ? OFFSET ?`,
		append(args, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)...)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d := queueData{Requests: list[:min(len(list), core.PageSize)], Pager: core.NewPager(r, len(list) > core.PageSize)}
	h.views.Render(w, r, u, "queue.html", core.Page{Title: "Leave to approve", Nav: "leave", Data: d})
}

// decide settles a pending request. A request this lead may not decide is "not
// found". The form's "next", a local path, says where to go back to.
func (h *handler) decide(w http.ResponseWriter, r *http.Request, u *core.User, status, ok string) {
	ctx := r.Context()
	id := pathID(r)
	note, err := cleanText(r.PostFormValue("note"))
	if err == nil {
		err = h.app.Tx(ctx, func(tx *sql.Tx) error {
			var old string
			var ownerID int64
			may, args := core.Decides(u, "p")
			err := tx.QueryRowContext(ctx, `SELECT l.status, l.user_id FROM leave_requests l JOIN users p ON p.id = l.user_id
				WHERE l.id = ? AND `+may, append([]any{id}, args...)...).Scan(&old, &ownerID)
			if errors.Is(err, sql.ErrNoRows) {
				return errNotFound
			}
			if err != nil {
				return err
			}
			if old != "pending" {
				return refusal("That request is no longer pending.")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE leave_requests SET status = ?, decided_by = ?, decided_note = ?, decided_at = ?
				WHERE id = ?`, status, u.ID, note, core.Stamp(h.app.Now()), id); err != nil {
				return err
			}
			return h.app.Notify(ctx, tx, core.InboxItem{UserID: ownerID, ActorID: u.ID, Kind: "leave_" + status, LeaveID: id})
		})
	}
	back := "/leave/approvals"
	if next := r.PostFormValue("next"); next != "" {
		back = core.SafeNext(next)
	}
	h.done(w, r, u, back, ok, err)
}

func (h *handler) approve(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.decide(w, r, u, "approved", "Leave approved.")
}

func (h *handler) reject(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.decide(w, r, u, "rejected", "Leave rejected.")
}
