package docs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	keepRevisions = 20
	maxTitle      = 200     // characters
	maxText       = 100_000 // characters in a page body
	maxMentions   = 200     // task links kept per page (what store.Refs takes)
)

var (
	errNotFound = errors.New("page not found")
	errStale    = errors.New("someone else saved first")
)

// inputError is a mistake worded for the person who made it.
type inputError string

func (e inputError) Error() string { return string(e) }

type doc struct {
	ID, Parent, Version int64
	Title, Body         string
	Archived            bool
	UpdatedBy           int64
	UpdaterName         string
	CreatorName         string
	CreatedAt           string
	UpdatedAt           string
}

// edit is what an editor form sends.
type edit struct {
	Title, Body string
	Parent      int64 // chosen in the form
	ParentWas   int64 // what the form started with; the page moves only if these differ
	Version     int64 // the version the person started from
	Over        int64 // the newer version they agreed to replace
}

// cleanTitle makes one tidy line.
func cleanTitle(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cleanBody normalises line ends and drops control characters, which also keeps
// the search highlight markers out of stored text.
func cleanBody(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return '\n'
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

func (e edit) check() error {
	switch {
	case e.Title == "":
		return inputError("Give the page a title.")
	case utf8.RuneCountInString(e.Title) > maxTitle:
		return inputError("Keep the title under 200 characters.")
	case utf8.RuneCountInString(e.Body) > maxText:
		return inputError("That page is too long (100,000 characters at most). Split it into sub-pages.")
	}
	return nil
}

func get(ctx context.Context, q store.Querier, id int64) (doc, error) {
	var d doc
	err := q.QueryRowContext(ctx, `SELECT d.id, IFNULL(d.parent_id,0), d.version, d.title, d.body, d.archived,
			d.updated_by, IFNULL(u.name,''), IFNULL(c.name,''), d.created_at, d.updated_at
		FROM docs d LEFT JOIN users u ON u.id = d.updated_by LEFT JOIN users c ON c.id = d.created_by
		WHERE d.id = ?`, id).
		Scan(&d.ID, &d.Parent, &d.Version, &d.Title, &d.Body, &d.Archived,
			&d.UpdatedBy, &d.UpdaterName, &d.CreatorName, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return d, errNotFound
	}
	return d, err
}

// checkParent refuses a parent that is missing, the page itself or one of its
// own sub-pages. id is 0 for a page that does not exist yet.
func checkParent(ctx context.Context, tx *sql.Tx, id, parent int64) error {
	if parent == 0 {
		return nil
	}
	// UNION (not UNION ALL) ends even if the data already held a loop.
	var found, loop int
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (
			SELECT id FROM docs WHERE id = ?
			UNION
			SELECT d.parent_id FROM docs d JOIN up ON d.id = up.id WHERE d.parent_id IS NOT NULL)
		SELECT count(*), IFNULL(max(id = ?), 0) FROM up`, parent, id).Scan(&found, &loop)
	switch {
	case err != nil:
		return err
	case found == 0:
		return inputError("That parent page is gone. Choose another.")
	case loop != 0:
		return inputError("A page cannot sit inside itself or one of its own sub-pages.")
	}
	return nil
}

// linkTasks makes doc_tasks match the UP-12 mentions in the page. Keys that name
// no task are ignored, silently.
func linkTasks(ctx context.Context, tx *sql.Tx, id int64, title, body string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM doc_tasks WHERE doc_id = ?`, id); err != nil {
		return err
	}
	refs := core.TaskRefs(title + "\n" + body)
	for _, task := range refs[:min(len(refs), maxMentions)] {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO doc_tasks (doc_id, task_id)
			SELECT ?, id FROM tasks WHERE id = ?`, id, task); err != nil {
			return err
		}
	}
	return nil
}

func (d *docs) insert(ctx context.Context, u *core.User, e edit) (int64, error) {
	if err := e.check(); err != nil {
		return 0, err
	}
	var id int64
	err := d.app.Tx(ctx, func(tx *sql.Tx) error {
		if err := checkParent(ctx, tx, 0, e.Parent); err != nil {
			return err
		}
		now := core.Stamp(d.app.Now())
		res, err := tx.ExecContext(ctx, `INSERT INTO docs (parent_id, title, body, created_by, updated_by, created_at, updated_at)
			VALUES (NULLIF(?,0),?,?,?,?,?,?)`, e.Parent, e.Title, e.Body, u.ID, u.ID, now, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		return linkTasks(ctx, tx, id, e.Title, e.Body)
	})
	return id, err
}

// save applies an edit. It answers errStale, changing nothing, when the text
// differs from a version the person has not seen.
func (d *docs) save(ctx context.Context, u *core.User, id int64, e edit) error {
	if err := e.check(); err != nil {
		return err
	}
	return d.app.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, id)
		if err != nil {
			return err
		}
		changed := e.Title != cur.Title || e.Body != cur.Body
		if changed && e.Version != cur.Version && e.Over != cur.Version {
			return errStale
		}
		if e.Parent != e.ParentWas && e.Parent != cur.Parent {
			if err := checkParent(ctx, tx, id, e.Parent); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE docs SET parent_id = NULLIF(?,0) WHERE id = ?`, e.Parent, id); err != nil {
				return err
			}
		}
		if !changed {
			return nil
		}
		return d.replace(ctx, tx, u, cur, e.Title, e.Body)
	})
}

// replace puts new text on a page, keeping the old text as a revision (with the
// person who wrote it and when).
func (d *docs) replace(ctx context.Context, tx *sql.Tx, u *core.User, cur doc, title, body string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO doc_revisions (doc_id, title, body, user_id, created_at)
		VALUES (?,?,?,?,?)`, cur.ID, cur.Title, cur.Body, cur.UpdatedBy, cur.UpdatedAt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM doc_revisions WHERE doc_id = ? AND id NOT IN
		(SELECT id FROM doc_revisions WHERE doc_id = ? ORDER BY id DESC LIMIT ?)`, cur.ID, cur.ID, keepRevisions); err != nil {
		return err
	}
	// A plain UPDATE: INSERT OR REPLACE would corrupt the search index.
	if _, err := tx.ExecContext(ctx, `UPDATE docs SET title = ?, body = ?, version = version + 1,
		updated_by = ?, updated_at = ? WHERE id = ?`, title, body, u.ID, core.Stamp(d.app.Now()), cur.ID); err != nil {
		return err
	}
	return linkTasks(ctx, tx, cur.ID, title, body)
}

type revision struct {
	ID          int64
	Title, Body string
	Who, When   string
}

func (d *docs) revisions(ctx context.Context, id int64) ([]revision, error) {
	rows, err := d.app.RDB.QueryContext(ctx, `SELECT r.id, r.title, IFNULL(u.name,''), r.created_at
		FROM doc_revisions r LEFT JOIN users u ON u.id = r.user_id
		WHERE r.doc_id = ? ORDER BY r.id DESC LIMIT ?`, id, keepRevisions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []revision
	for rows.Next() {
		var r revision
		if err := rows.Scan(&r.ID, &r.Title, &r.Who, &r.When); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// getRevision finds a revision of this page only.
func getRevision(ctx context.Context, q store.Querier, id, rev int64) (revision, error) {
	var r revision
	err := q.QueryRowContext(ctx, `SELECT r.id, r.title, r.body, IFNULL(u.name,''), r.created_at
		FROM doc_revisions r LEFT JOIN users u ON u.id = r.user_id
		WHERE r.id = ? AND r.doc_id = ?`, rev, id).Scan(&r.ID, &r.Title, &r.Body, &r.Who, &r.When)
	if errors.Is(err, sql.ErrNoRows) {
		return r, errNotFound
	}
	return r, err
}

// restoreRevision puts an old text back, if the page is still at version.
func (d *docs) restoreRevision(ctx context.Context, u *core.User, id, rev, version int64) error {
	return d.app.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, id)
		if err != nil {
			return err
		}
		old, err := getRevision(ctx, tx, id, rev)
		if err != nil {
			return err
		}
		if old.Title == cur.Title && old.Body == cur.Body {
			return nil
		}
		if cur.Version != version {
			return errStale
		}
		return d.replace(ctx, tx, u, cur, old.Title, old.Body)
	})
}

func (d *docs) setArchived(ctx context.Context, id int64, archived bool) error {
	res, err := d.app.DB.ExecContext(ctx, `UPDATE docs SET archived = ? WHERE id = ?`, archived, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errNotFound
	}
	return nil
}

// delete removes a page with its history. Its sub-pages move up a level.
func (d *docs) delete(ctx context.Context, id int64) error {
	return d.app.Tx(ctx, func(tx *sql.Tx) error {
		cur, err := get(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE docs SET parent_id = NULLIF(?,0) WHERE parent_id = ?`, cur.Parent, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM docs WHERE id = ?`, id)
		return err
	})
}

// mentions lists the tasks the page names that u may see.
func (d *docs) mentions(ctx context.Context, u *core.User, id int64) ([]store.Ref, error) {
	rows, err := d.app.RDB.QueryContext(ctx, `SELECT task_id FROM doc_tasks WHERE doc_id = ? ORDER BY task_id LIMIT ?`, id, maxMentions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var task int64
		if err := rows.Scan(&task); err != nil {
			return nil, err
		}
		ids = append(ids, task)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return d.tasks.Refs(ctx, u, ids)
}
