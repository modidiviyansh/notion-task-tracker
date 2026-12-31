// Package inbox: /inbox and marking notifications as read.
package inbox

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strconv"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static/*
var files embed.FS

type handler struct {
	app   *core.App
	views *core.Views
}

// Register adds the routes of Inbox.
func Register(app *core.App) {
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("inbox", static)
	h := &handler{app: app, views: app.Views(files, "templates/*.html")}

	app.Page("GET /inbox", h.list)
	app.Page("POST /inbox/read-all", h.readAll)
	app.Page("POST /inbox/{id}/read", h.readOne)
}

type item struct {
	ID          int64
	Actor       string
	Kind        string
	TaskID      int64
	TaskTitle   string
	TaskVisible bool
	LeaveID     int64
	LeaveDates  string
	NoticeID    int64
	NoticeTitle string
	WeekStart   string
	WeekUser    int64
	ReadAt      string
	CreatedAt   string
}

func (i item) Unread() bool { return i.ReadAt == "" }

func (i item) Link() string {
	switch i.Kind {
	case "task_assigned":
		if i.TaskVisible && i.TaskID > 0 {
			return fmt.Sprintf("/tasks/%d", i.TaskID)
		}
	case "task_comment", "task_mention":
		if i.TaskVisible && i.TaskID > 0 {
			return fmt.Sprintf("/tasks/%d#comments", i.TaskID)
		}
	case "leave_asked":
		return "/leave/approvals"
	case "leave_approved", "leave_rejected":
		return "/leave"
	case "hours_submitted":
		return fmt.Sprintf("/hours/approvals/%d/%s", i.WeekUser, i.WeekStart)
	case "hours_approved", "hours_rejected":
		return "/hours?week=" + i.WeekStart
	case "notice":
		return "/notices"
	}
	return ""
}

type pageData struct {
	Invites []core.MeetingInvite // meetings to add to my hours
	Items   []item
	Pager   core.Pager
	Unread  int
}

func (h *handler) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	page := core.PageNumber(r)
	vis, visArgs := store.Visible(u, "t")
	decides, decidesArgs := core.Decides(u, "lu")
	args := slices.Concat(visArgs, []any{u.ID}, decidesArgs, []any{u.ID, core.PageSize + 1, (page - 1) * core.PageSize})
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT i.id, COALESCE(a.name, 'Someone'), i.kind,
			COALESCE(i.task_id, 0),
			CASE WHEN t.id IS NOT NULL AND `+vis+` THEN t.title ELSE '' END,
			COALESCE(i.leave_id, 0), COALESCE(l.start_date, ''), COALESCE(l.end_date, ''),
			CASE WHEN l.id IS NOT NULL AND (l.status = 'approved' OR l.user_id = ? OR `+decides+`) THEN 1 ELSE 0 END,
			COALESCE(i.notice_id, 0), COALESCE(n.title, ''),
			COALESCE(i.week_start, ''), COALESCE(i.week_user, 0),
			COALESCE(i.read_at, ''), i.created_at
		FROM inbox i
		LEFT JOIN users a ON a.id = i.actor_id
		LEFT JOIN tasks t ON t.id = i.task_id
		LEFT JOIN leave_requests l ON l.id = i.leave_id
		LEFT JOIN users lu ON lu.id = l.user_id
		LEFT JOIN notices n ON n.id = i.notice_id
		WHERE i.user_id = ?
		ORDER BY i.id DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	defer rows.Close()

	now := h.app.Now()
	var items []item
	for rows.Next() {
		var it item
		var leaveStart, leaveEnd string
		var leaveVisible bool
		if err := rows.Scan(&it.ID, &it.Actor, &it.Kind, &it.TaskID, &it.TaskTitle,
			&it.LeaveID, &leaveStart, &leaveEnd, &leaveVisible, &it.NoticeID, &it.NoticeTitle,
			&it.WeekStart, &it.WeekUser, &it.ReadAt, &it.CreatedAt); err != nil {
			h.app.ServerError(w, r, err)
			return
		}
		it.TaskVisible = it.TaskTitle != ""
		if leaveVisible && leaveStart != "" {
			it.LeaveDates = core.FormatDate(leaveStart, now)
			if leaveEnd != "" && leaveEnd != leaveStart {
				it.LeaveDates += " to " + core.FormatDate(leaveEnd, now)
			}
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	rows.Close()

	var unread int
	if err := h.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM inbox WHERE user_id = ? AND read_at IS NULL`, u.ID).Scan(&unread); err != nil {
		h.app.ServerError(w, r, err)
		return
	}

	invites, err := h.app.MeetingInvites(ctx, u.ID)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}

	d := pageData{
		Invites: invites,
		Items:   items[:min(len(items), core.PageSize)],
		Pager:   core.NewPager(r, len(items) > core.PageSize),
		Unread:  unread,
	}
	h.views.Render(w, r, u, "inbox.html", core.Page{Title: "Inbox", Nav: "inbox", Data: d})
}

func (h *handler) readOne(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		h.app.NotFound(w, r, u)
		return
	}
	res, err := h.app.DB.ExecContext(r.Context(), `UPDATE inbox SET read_at = COALESCE(read_at, ?) WHERE id = ? AND user_id = ?`,
		core.Stamp(h.app.Now()), id, u.ID)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	if n == 0 {
		h.app.NotFound(w, r, u)
		return
	}
	http.Redirect(w, r, returnTo(r), http.StatusSeeOther)
}

func (h *handler) readAll(w http.ResponseWriter, r *http.Request, u *core.User) {
	if _, err := h.app.DB.ExecContext(r.Context(), `UPDATE inbox SET read_at = ? WHERE user_id = ? AND read_at IS NULL`,
		core.Stamp(h.app.Now()), u.ID); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	http.Redirect(w, r, returnTo(r), http.StatusSeeOther)
}

func returnTo(r *http.Request) string {
	if next := r.PostFormValue("next"); next != "" {
		return core.SafeNext(next)
	}
	return "/inbox"
}
