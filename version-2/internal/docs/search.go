package docs

import (
	"context"
	"html/template"
	"strings"

	"updesk/internal/core"
)

const maxQuery = 200 // characters

type hit struct {
	ID        int64
	Title     template.HTML
	Snippet   template.HTML
	UpdatedAt string
}

// The highlight marks are control characters, which cleanBody and cleanTitle
// never let into a page.
var marks = strings.NewReplacer("\x02", "<mark>", "\x03", "</mark>")

// highlighted escapes a search excerpt and only then adds the <mark> tags.
func highlighted(s string) template.HTML {
	return template.HTML(marks.Replace(template.HTMLEscapeString(s)))
}

// search finds pages holding every word of q, best first, a page at a time.
// Whatever q holds, core.FTSQuery quotes it, so it cannot be FTS5 syntax.
//
// It ranks first and cuts excerpts second: in one query SQLite would cut them
// for every matching page before sorting, which is slow on a big wiki. CROSS
// JOIN and the + keep that second step to one pass over the index: looking the
// pages up one by one repeats the whole prefix search each time.
func (d *docs) search(ctx context.Context, q string, archived bool, page int) ([]hit, bool, error) {
	match := core.FTSQuery(q)
	if match == "" {
		return nil, false, nil
	}
	rows, err := d.app.RDB.QueryContext(ctx, `WITH top(id, score) AS MATERIALIZED (
			SELECT d.id, bm25(docs_fts, 10.0, 1.0) FROM docs_fts JOIN docs d ON d.id = docs_fts.rowid
			WHERE docs_fts MATCH ?1 AND d.archived = ?2
			ORDER BY 2, 1 LIMIT ?3 OFFSET ?4)
		SELECT d.id,
			highlight(docs_fts, 0, char(2), char(3)),
			snippet(docs_fts, 1, char(2), char(3), '…', 24), d.updated_at
		FROM docs_fts CROSS JOIN top ON top.id = +docs_fts.rowid CROSS JOIN docs d ON d.id = top.id
		WHERE docs_fts MATCH ?1
		ORDER BY top.score, top.id`,
		match, archived, core.PageSize+1, (page-1)*core.PageSize)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []hit
	for rows.Next() {
		var h hit
		var title, snippet string
		if err := rows.Scan(&h.ID, &title, &snippet, &h.UpdatedAt); err != nil {
			return nil, false, err
		}
		h.Title, h.Snippet = highlighted(title), highlighted(snippet)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > core.PageSize
	return out[:min(len(out), core.PageSize)], more, nil
}
