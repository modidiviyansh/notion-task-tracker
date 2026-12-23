package home

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"updesk/internal/core"
)

const (
	maxNoticeTitle = 200
	maxNoticeBody  = 10_000
	maxChatBody    = 1_500 // the rest is read in UpDesk
)

type notice struct {
	ID        int64
	Title     string
	Body      string
	Pinned    bool
	ExpiresOn string // last day it is shown, or ""
	CreatedAt string
	Author    string
	Expired   bool
}

type noticeForm struct {
	ID                   int64
	Title, Body, Expires string
	Pinned, Chat         bool
}

type noticesData struct {
	Notices []notice
	Pager   core.Pager
	Form    noticeForm
	Error   string
}

const noticeColumns = `n.id, n.title, n.body, n.pinned, COALESCE(n.expires_on,''), n.created_at, p.name`

func (h *handler) scanNotice(row interface{ Scan(...any) error }) (notice, error) {
	var n notice
	err := row.Scan(&n.ID, &n.Title, &n.Body, &n.Pinned, &n.ExpiresOn, &n.CreatedAt, &n.Author)
	n.Expired = n.ExpiresOn != "" && n.ExpiresOn < h.app.Today()
	return n, err
}

// noticeList returns pinned notices first, then the newest; expired ones only if
// asked for, and then last.
func (h *handler) noticeList(ctx context.Context, expired bool, limit, offset int) ([]notice, error) {
	today := h.app.Today()
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT `+noticeColumns+`
		FROM notices n JOIN users p ON p.id = n.created_by
		WHERE ? OR n.expires_on IS NULL OR n.expires_on >= ?
		ORDER BY COALESCE(n.expires_on < ?, 0), n.pinned DESC, n.created_at DESC, n.id DESC
		LIMIT ? OFFSET ?`, expired, today, today, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []notice
	for rows.Next() {
		n, err := h.scanNotice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (h *handler) notices(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.renderNotices(w, r, u, noticesData{Form: noticeForm{Chat: true}}, http.StatusOK)
}

// renderNotices shows the list; admins also see expired notices.
func (h *handler) renderNotices(w http.ResponseWriter, r *http.Request, u *core.User, d noticesData, status int) {
	page := core.PageNumber(r)
	list, err := h.noticeList(r.Context(), u.IsAdmin(), core.PageSize+1, (page-1)*core.PageSize)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	d.Pager = core.NewPager(r, len(list) > core.PageSize)
	d.Notices = list[:min(len(list), core.PageSize)]
	h.views.Render(w, r, u, "notices.html", core.Page{Title: "UpNotices", Nav: "notices", Data: d, Status: status})
}

// readNotice checks the form; problem is "" when it is fine.
func readNotice(r *http.Request) (f noticeForm, problem string) {
	f = noticeForm{
		Title:   oneLine(r.PostFormValue("title")),
		Body:    strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(r.PostFormValue("body"), ""), "\r\n", "\n")),
		Expires: strings.TrimSpace(r.PostFormValue("expires_on")),
		Pinned:  r.PostFormValue("pinned") != "",
		Chat:    r.PostFormValue("chat") != "",
	}
	switch {
	case f.Title == "":
		problem = "Give the notice a title."
	case utf8.RuneCountInString(f.Title) > maxNoticeTitle:
		problem = "Keep the title under 200 characters."
	case utf8.RuneCountInString(f.Body) > maxNoticeBody:
		problem = "That notice is too long. Keep it under 10,000 characters."
	case f.Expires != "":
		if _, err := core.ParseDay(f.Expires); err != nil {
			problem = "The last day is not a date. Dates look like 2026-01-31."
		}
	}
	return f, problem
}

func nullDay(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (h *handler) addNotice(w http.ResponseWriter, r *http.Request, u *core.User) {
	f, problem := readNotice(r)
	if problem == "" && f.Expires != "" && f.Expires < h.app.Today() {
		problem = "That last day has already passed."
	}
	if problem != "" {
		h.renderNotices(w, r, u, noticesData{Form: f, Error: problem}, http.StatusBadRequest)
		return
	}
	now := core.Stamp(h.app.Now())
	if err := h.app.Tx(r.Context(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(r.Context(), `INSERT INTO notices
				(title, body, pinned, expires_on, created_by, created_at, updated_at) VALUES (?,?,?,?,?,?,?)`,
			f.Title, f.Body, f.Pinned, nullDay(f.Expires), u.ID, now, now)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		return h.app.NotifyActive(r.Context(), tx, u.ID, core.InboxItem{Kind: "notice", NoticeID: id})
	}); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	if f.Chat {
		// Saved already: a closed browser tab must not cancel the message.
		h.app.Chat(context.WithoutCancel(r.Context()), h.chatText(f))
	}
	h.redirect(w, r, "/notices", "ok", "Notice posted.")
}

func (h *handler) chatText(f noticeForm) string {
	body := f.Body
	if runes := []rune(body); len(runes) > maxChatBody {
		body = string(runes[:maxChatBody]) + "…"
	}
	text := "*Notice: " + core.ChatEscape(f.Title) + "*\n"
	if body != "" {
		text += core.ChatEscape(body) + "\n"
	}
	return text + h.app.Config.BaseURL + "/notices"
}

func (h *handler) noticeByID(ctx context.Context, id int64) (notice, error) {
	return h.scanNotice(h.app.RDB.QueryRowContext(ctx, `SELECT `+noticeColumns+`
		FROM notices n JOIN users p ON p.id = n.created_by WHERE n.id = ?`, id))
}

func (h *handler) noticePage(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	n, err := h.noticeByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		h.app.NotFound(w, r, u)
		return
	}
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	f := noticeForm{ID: n.ID, Title: n.Title, Body: n.Body, Expires: n.ExpiresOn, Pinned: n.Pinned}
	h.views.Render(w, r, u, "notice.html", core.Page{Title: "Edit notice", Nav: "notices", Data: noticesData{Form: f}})
}

func (h *handler) editNotice(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	f, problem := readNotice(r)
	f.ID = id
	if problem != "" {
		h.views.Render(w, r, u, "notice.html", core.Page{Title: "Edit notice", Nav: "notices",
			Status: http.StatusBadRequest, Data: noticesData{Form: f, Error: problem}})
		return
	}
	res, err := h.app.DB.ExecContext(r.Context(), `UPDATE notices SET title = ?, body = ?, pinned = ?, expires_on = ?,
		updated_at = ? WHERE id = ?`, f.Title, f.Body, f.Pinned, nullDay(f.Expires), core.Stamp(h.app.Now()), id)
	h.changed(w, r, u, res, err, "/notices", "Notice saved.")
}

func (h *handler) pinNotice(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	pinned, done := 0, "Unpinned."
	if r.PostFormValue("pinned") == "1" {
		pinned, done = 1, "Pinned to the top."
	}
	res, err := h.app.DB.ExecContext(r.Context(), `UPDATE notices SET pinned = ?, updated_at = ? WHERE id = ?`,
		pinned, core.Stamp(h.app.Now()), id)
	h.changed(w, r, u, res, err, "/notices", done)
}

// expireNotice takes a notice down today by making yesterday its last day.
func (h *handler) expireNotice(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	now := h.app.Now()
	res, err := h.app.DB.ExecContext(r.Context(), `UPDATE notices SET expires_on = ?, updated_at = ? WHERE id = ?`,
		core.Day(now.AddDate(0, 0, -1)), core.Stamp(now), id)
	h.changed(w, r, u, res, err, "/notices", "Notice expired. Only admins can still see it.")
}

func (h *handler) deleteNotice(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	res, err := h.app.DB.ExecContext(r.Context(), `DELETE FROM notices WHERE id = ?`, id)
	h.changed(w, r, u, res, err, "/notices", "Notice deleted.")
}

// changed finishes a change to one row: not found if it matched nothing.
func (h *handler) changed(w http.ResponseWriter, r *http.Request, u *core.User, res sql.Result, err error, back, done string) {
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	switch {
	case err != nil:
		h.app.ServerError(w, r, err)
	case n == 0:
		h.app.NotFound(w, r, u)
	default:
		h.redirect(w, r, back, "ok", done)
	}
}
