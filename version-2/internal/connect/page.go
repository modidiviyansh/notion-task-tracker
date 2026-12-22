package connect

import (
	"database/sql"
	"net/http"
	"net/url"
	"strconv"

	"updesk/internal/core"
)

type connected struct {
	ID                    int64
	Name, Since, LastUsed string
}

type pageData struct {
	URL, Install, Command string
	Apps                  []connected
	Pager                 core.Pager
}

// page shows how to connect Claude, and what this person has connected.
func (s *service) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	// Only approvals that can still be used: not revoked, with a live token.
	rows, err := s.app.RDB.QueryContext(r.Context(), `
		SELECT g.id, g.client_name, g.created_at, COALESCE(g.last_used_at, '') FROM oauth_grants g
		WHERE g.user_id = ? AND g.revoked_at IS NULL
			AND EXISTS (SELECT 1 FROM oauth_tokens t WHERE t.grant_id = g.id AND t.used_at IS NULL AND t.expires_at > ?)
		ORDER BY g.id DESC LIMIT ? OFFSET ?`,
		u.ID, core.Stamp(s.app.Now()), core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)
	if err != nil {
		s.app.ServerError(w, r, err)
		return
	}
	defer rows.Close()
	d := pageData{
		URL: s.resource,
		Install: "https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=UpDesk&connectorUrl=" +
			url.QueryEscape(s.resource),
		Command: "claude mcp add --transport http updesk " + s.resource,
	}
	for rows.Next() {
		var a connected
		if err := rows.Scan(&a.ID, &a.Name, &a.Since, &a.LastUsed); err != nil {
			s.app.ServerError(w, r, err)
			return
		}
		d.Apps = append(d.Apps, a)
	}
	if err := rows.Err(); err != nil {
		s.app.ServerError(w, r, err)
		return
	}
	more := len(d.Apps) > core.PageSize
	d.Apps = d.Apps[:min(len(d.Apps), core.PageSize)]
	d.Pager = core.NewPager(r, more)
	s.views.Render(w, r, u, "connect.html", core.Page{Title: "UpConnect", Nav: "connect", Data: d})
}

// disconnect ends one of the person's own approvals, at once.
func (s *service) disconnect(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.app.NotFound(w, r, u)
		return
	}
	found := false
	err = s.app.Tx(r.Context(), func(tx *sql.Tx) error {
		var clientID string
		err := tx.QueryRowContext(r.Context(), `SELECT client_id FROM oauth_grants
			WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, id, u.ID).Scan(&clientID)
		if err != nil {
			return ignoreNoRows(err)
		}
		found = true
		// A code approved a moment ago must not reconnect what was just cut.
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_codes WHERE user_id = ? AND client_id = ?`, u.ID, clientID); err != nil {
			return err
		}
		return revoke(r.Context(), tx, id, core.Stamp(s.app.Now()))
	})
	switch {
	case err != nil:
		s.app.ServerError(w, r, err)
	case !found:
		s.app.NotFound(w, r, u)
	default:
		s.app.Flash(w, "ok", "Disconnected. That app can no longer reach UpDesk.")
		http.Redirect(w, r, "/connect", http.StatusSeeOther)
	}
}
