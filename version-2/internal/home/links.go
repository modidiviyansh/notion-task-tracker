package home

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"updesk/internal/core"
)

const (
	maxLinks    = 50 // one page, so reordering never crosses pages
	maxLinkName = 60
	maxLinkDesc = 120
	maxLinkURL  = 500
)

type link struct {
	ID                     int64
	Name, URL, Description string
	Host                   string
	First, Last            bool
	Typed                  linkForm // what the edit row holds
	Error                  string   // why that edit was refused
}

type linkForm struct{ Name, URL, Description string }

type linksData struct {
	Links []link
	Form  linkForm // what was typed into "Add a link", when it was refused
	Error string

	EditID    int64 // the link whose edit was refused
	Edit      linkForm
	EditError string
}

func (h *handler) linkList(ctx context.Context) ([]link, error) {
	rows, err := h.app.RDB.QueryContext(ctx,
		`SELECT id, name, url, description FROM app_links ORDER BY position, id LIMIT ?`, maxLinks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []link
	for rows.Next() {
		var l link
		if err := rows.Scan(&l.ID, &l.Name, &l.URL, &l.Description); err != nil {
			return nil, err
		}
		if u, err := url.Parse(l.URL); err == nil {
			l.Host = strings.TrimPrefix(u.Host, "www.")
		}
		l.Typed = linkForm{l.Name, l.URL, l.Description}
		out = append(out, l)
	}
	if len(out) > 0 {
		out[0].First, out[len(out)-1].Last = true, true
	}
	return out, rows.Err()
}

func (h *handler) links(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.renderLinks(w, r, u, linksData{}, http.StatusOK)
}

func (h *handler) renderLinks(w http.ResponseWriter, r *http.Request, u *core.User, d linksData, status int) {
	var err error
	if d.Links, err = h.linkList(r.Context()); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	if d.EditID != 0 {
		i := slices.IndexFunc(d.Links, func(l link) bool { return l.ID == d.EditID })
		if i < 0 {
			h.app.NotFound(w, r, u)
			return
		}
		d.Links[i].Typed, d.Links[i].Error = d.Edit, d.EditError
	}
	h.views.Render(w, r, u, "links.html", core.Page{Title: "UpLinks", Nav: "links", Data: d, Status: status})
}

// webURL accepts a full http or https address and nothing else.
func webURL(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) > maxLinkURL || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\'
	}) {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return "", false
	}
	return u.String(), true
}

// readLink checks the form; problem is "" when it is fine.
func readLink(r *http.Request) (f linkForm, problem string) {
	f = linkForm{
		Name:        oneLine(r.PostFormValue("name")),
		URL:         strings.TrimSpace(r.PostFormValue("url")),
		Description: oneLine(r.PostFormValue("description")),
	}
	address, ok := webURL(f.URL)
	switch {
	case f.Name == "" || utf8.RuneCountInString(f.Name) > maxLinkName:
		problem = "Give the link a name of up to 60 characters."
	case !ok:
		problem = "The address must be a full web address starting with https:// or http://."
	case utf8.RuneCountInString(f.Description) > maxLinkDesc:
		problem = "Keep the description under 120 characters."
	default:
		f.URL = address
	}
	return f, problem
}

var errTooMany = errors.New("too many links")

func (h *handler) addLink(w http.ResponseWriter, r *http.Request, u *core.User) {
	f, problem := readLink(r)
	if problem == "" {
		err := h.app.Tx(r.Context(), func(tx *sql.Tx) error {
			var count, last int
			if err := tx.QueryRowContext(r.Context(),
				`SELECT count(*), COALESCE(max(position),0) FROM app_links`).Scan(&count, &last); err != nil {
				return err
			}
			if count >= maxLinks {
				return errTooMany
			}
			_, err := tx.ExecContext(r.Context(), `INSERT INTO app_links (name, url, description, position) VALUES (?,?,?,?)`,
				f.Name, f.URL, f.Description, last+1)
			return err
		})
		switch {
		case errors.Is(err, errTooMany):
			problem = "UpLinks is full (50). Remove one first."
		case err != nil:
			h.app.ServerError(w, r, err)
			return
		}
	}
	if problem != "" {
		h.renderLinks(w, r, u, linksData{Form: f, Error: problem}, http.StatusBadRequest)
		return
	}
	h.redirect(w, r, "/links", "ok", f.Name+" is up.")
}

func (h *handler) editLink(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	f, problem := readLink(r)
	if problem != "" {
		h.renderLinks(w, r, u, linksData{EditID: id, Edit: f, EditError: problem}, http.StatusBadRequest)
		return
	}
	res, err := h.app.DB.ExecContext(r.Context(), `UPDATE app_links SET name = ?, url = ?, description = ? WHERE id = ?`,
		f.Name, f.URL, f.Description, id)
	h.changed(w, r, u, res, err, "/links", "Link saved.")
}

// moveLink swaps a link with its neighbour and renumbers the positions.
func (h *handler) moveLink(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	step := 0
	switch r.PostFormValue("dir") {
	case "up":
		step = -1
	case "down":
		step = 1
	default:
		h.app.BadRequest(w, r, u, "A link moves up or down.")
		return
	}
	ctx := r.Context()
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM app_links ORDER BY position, id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var one int64
			if err := rows.Scan(&one); err != nil {
				return err
			}
			ids = append(ids, one)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		i := slices.Index(ids, id)
		if i < 0 {
			return sql.ErrNoRows
		}
		if j := i + step; j >= 0 && j < len(ids) {
			ids[i], ids[j] = ids[j], ids[i]
		}
		for position, one := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE app_links SET position = ? WHERE id = ?`, position+1, one); err != nil {
				return err
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		h.app.NotFound(w, r, u)
	case err != nil:
		h.app.ServerError(w, r, err)
	default:
		http.Redirect(w, r, "/links", http.StatusSeeOther)
	}
}

func (h *handler) deleteLink(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	res, err := h.app.DB.ExecContext(r.Context(), `DELETE FROM app_links WHERE id = ?`, id)
	h.changed(w, r, u, res, err, "/links", "Link removed.")
}
