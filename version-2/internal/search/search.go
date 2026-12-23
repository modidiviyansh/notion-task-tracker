package search

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	maxQuery      = 200
	fragmentLimit = 6
	pageLimit     = 20
	maxLinks      = 50
)

type docHit struct {
	ID        int64
	Title     template.HTML
	Snippet   template.HTML
	UpdatedAt string
}

type linkHit struct {
	ID          int64
	Name        string
	URL         string
	Description string
}

type personHit struct {
	ID        int64
	Name      string
	RoleLabel string
}

type results struct {
	Query  string
	IsLead bool
	Tasks  []store.Task
	Docs   []docHit
	Links  []linkHit
	People []personHit
	Total  int
}

var marks = strings.NewReplacer("\x02", "<mark>", "\x03", "</mark>")

func highlighted(s string) template.HTML {
	return template.HTML(marks.Replace(template.HTMLEscapeString(s)))
}

func clipQuery(q string) string {
	q = strings.TrimSpace(q)
	if runes := []rune(q); len(runes) > maxQuery {
		q = string(runes[:maxQuery])
	}
	return q
}

func matchesWords(words []string, fields ...string) bool {
	if len(words) == 0 {
		return false
	}
	haystack := strings.ToLower(strings.Join(fields, " "))
	for _, w := range words {
		if !strings.Contains(haystack, w) {
			return false
		}
	}
	return true
}

func (f *feature) query(ctx context.Context, u *core.User, q string, limit int) (results, error) {
	res := results{Query: q, IsLead: u.IsLead()}
	if q == "" {
		return res, nil
	}

	tasks, _, err := f.store.List(ctx, u, store.Filter{
		Tab:     store.TabAll,
		Search:  q,
		PerPage: limit,
	})
	if err != nil {
		return res, err
	}
	res.Tasks = tasks

	docs, err := f.searchDocs(ctx, q, limit)
	if err != nil {
		return res, err
	}
	res.Docs = docs

	words := strings.Fields(strings.ToLower(q))
	links, err := f.searchLinks(ctx, words, limit)
	if err != nil {
		return res, err
	}
	res.Links = links

	if u.IsLead() {
		people, err := f.searchPeople(ctx, words, limit)
		if err != nil {
			return res, err
		}
		res.People = people
	}

	res.Total = len(res.Tasks) + len(res.Docs) + len(res.Links) + len(res.People)
	return res, nil
}

// searchDocs reuses UpDocs's docs_fts index (non-archived docs only).
func (f *feature) searchDocs(ctx context.Context, q string, limit int) ([]docHit, error) {
	match := core.FTSQuery(q)
	if match == "" {
		return nil, nil
	}
	rows, err := f.app.RDB.QueryContext(ctx, `WITH top(id, score) AS MATERIALIZED (
			SELECT d.id, bm25(docs_fts, 10.0, 1.0) FROM docs_fts JOIN docs d ON d.id = docs_fts.rowid
			WHERE docs_fts MATCH ?1 AND d.archived = 0
			ORDER BY 2, 1 LIMIT ?2)
		SELECT d.id,
			highlight(docs_fts, 0, char(2), char(3)),
			snippet(docs_fts, 1, char(2), char(3), '…', 20), d.updated_at
		FROM docs_fts CROSS JOIN top ON top.id = +docs_fts.rowid CROSS JOIN docs d ON d.id = top.id
		WHERE docs_fts MATCH ?1
		ORDER BY top.score, top.id`,
		match, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []docHit
	for rows.Next() {
		var h docHit
		var title, snippet string
		if err := rows.Scan(&h.ID, &title, &snippet, &h.UpdatedAt); err != nil {
			return nil, err
		}
		h.Title, h.Snippet = highlighted(title), highlighted(snippet)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (f *feature) searchLinks(ctx context.Context, words []string, limit int) ([]linkHit, error) {
	rows, err := f.app.RDB.QueryContext(ctx,
		`SELECT id, name, url, description FROM app_links ORDER BY position, id LIMIT ?`, maxLinks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []linkHit
	for rows.Next() {
		var l linkHit
		if err := rows.Scan(&l.ID, &l.Name, &l.URL, &l.Description); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(l.URL, "https://") && !strings.HasPrefix(l.URL, "http://") {
			continue
		}
		if matchesWords(words, l.Name, l.Description, l.URL) {
			out = append(out, l)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, rows.Err()
}

func (f *feature) searchPeople(ctx context.Context, words []string, limit int) ([]personHit, error) {
	users, err := f.store.ActiveUsers(ctx)
	if err != nil {
		return nil, err
	}
	var out []personHit
	for _, person := range users {
		if !matchesWords(words, person.Name, person.Email) {
			continue
		}
		role := "Member"
		if person.IsAdmin() {
			role = "Admin"
		} else if person.IsManager {
			role = "Team manager"
		}
		out = append(out, personHit{ID: person.ID, Name: person.Name, RoleLabel: role})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (f *feature) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := clipQuery(r.URL.Query().Get("q"))
	frag := r.URL.Query().Get("fragment") == "1"
	if frag && q == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		return
	}
	limit := pageLimit
	if frag {
		limit = fragmentLimit
	}
	res, err := f.query(r.Context(), u, q, limit)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	if frag {
		f.views.Fragment(w, r, "search-results", res)
		return
	}
	title := "Search"
	if q != "" {
		title = "Search: " + q
	}
	f.views.Render(w, r, u, "search.html", core.Page{Title: title, Data: res})
}

type assigneeOption struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (f *feature) assignees(w http.ResponseWriter, r *http.Request, _ *core.User) {
	users, err := f.store.ActiveUsers(r.Context())
	if err != nil {
		f.fail(w, r, err)
		return
	}
	out := make([]assigneeOption, 0, len(users))
	for _, person := range users {
		out = append(out, assigneeOption{ID: person.ID, Name: person.Name})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		f.app.Log.Error("encode assignees", "error", err)
	}
}
