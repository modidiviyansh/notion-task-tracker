package store

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"strings"

	"updesk/internal/core"
)

// Comment is a note on a task.
type Comment struct {
	ID, TaskID, UserID int64
	Author             string
	Body               string
	CreatedAt          string
}

// Comments returns a page of a visible task's comments. Page 1 holds the newest
// core.PageSize; each page reads oldest first. older says whether page+1 exists.
func (s *Store) Comments(ctx context.Context, u *core.User, taskID int64, page int) (comments []Comment, older bool, err error) {
	if ok, err := CanSee(ctx, s.app.RDB, u, taskID); err != nil {
		return nil, false, err
	} else if !ok {
		return nil, false, ErrNotFound
	}
	page = min(max(page, 1), 100000)
	comments, err = collect(ctx, s.app.RDB, func(r *sql.Rows, c *Comment) error {
		return r.Scan(&c.ID, &c.TaskID, &c.UserID, &c.Author, &c.Body, &c.CreatedAt)
	}, `SELECT c.id, c.task_id, c.user_id, p.name, c.body, c.created_at FROM comments c
		JOIN users p ON p.id = c.user_id WHERE c.task_id = ? ORDER BY c.id DESC LIMIT ? OFFSET ?`,
		taskID, core.PageSize+1, (page-1)*core.PageSize)
	if len(comments) > core.PageSize {
		comments, older = comments[:core.PageSize], true
	}
	slices.Reverse(comments)
	return comments, older, err
}

// AddComment comments on a visible task.
func (s *Store) AddComment(ctx context.Context, u *core.User, taskID int64, body string) (int64, error) {
	if !writer(u) {
		return 0, ErrForbidden
	}
	body = strings.TrimSpace(cleanText(body))
	if body == "" {
		return 0, InputError("Write something first.")
	}
	if len([]rune(body)) > 10_000 {
		return 0, InputError("That comment is too long.")
	}
	var id int64
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		if ok, err := CanSee(ctx, tx, u, taskID); err != nil {
			return err
		} else if !ok {
			return ErrNotFound
		}
		now := core.Stamp(s.app.Now())
		res, err := tx.ExecContext(ctx, `INSERT INTO comments (task_id, user_id, body, created_at) VALUES (?,?,?,?)`,
			taskID, u.ID, body, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated_by = ?, updated_at = ? WHERE id = ?`, u.ID, now, taskID)
		return err
	})
	return id, err
}

// Link is a pull request or commit that mentions a task.
type Link struct {
	ID, TaskID                  int64
	Kind, URL, Title, CreatedAt string // Kind is "pr" or "commit"
}

// Links lists a visible task's GitHub links, oldest first (at most 100).
func (s *Store) Links(ctx context.Context, u *core.User, taskID int64) ([]Link, error) {
	if ok, err := CanSee(ctx, s.app.RDB, u, taskID); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrNotFound
	}
	return collect(ctx, s.app.RDB, func(r *sql.Rows, l *Link) error {
		return r.Scan(&l.ID, &l.TaskID, &l.Kind, &l.URL, &l.Title, &l.CreatedAt)
	}, `SELECT id, task_id, kind, url, title, created_at FROM task_links WHERE task_id = ? ORDER BY id LIMIT 100`, taskID)
}

// AddLink records a GitHub link for the webhook, which acts for nobody: check the
// signature and author before calling. added is false for a link already there;
// an unknown task is ErrNotFound.
func (s *Store) AddLink(ctx context.Context, taskID int64, kind, link, title string) (added bool, err error) {
	if kind != "pr" && kind != "commit" {
		return false, InputError("A link is a pull request or a commit.")
	}
	parsed, perr := url.Parse(link)
	if perr != nil || !strings.HasPrefix(link, "https://github.com/") || parsed.Host != "github.com" ||
		parsed.User != nil || len(link) > 2000 {
		return false, InputError("Only https://github.com/ links are kept.")
	}
	if r := []rune(cleanLine(title)); len(r) > 300 {
		title = string(r[:300])
	} else {
		title = string(r)
	}
	err = s.app.Tx(ctx, func(tx *sql.Tx) error {
		now := core.Stamp(s.app.Now())
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE id = ?`, taskID).Scan(&one); err != nil {
			return err
		}
		if one == 0 {
			return ErrNotFound
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO task_links (task_id, kind, url, title, created_at) VALUES (?,?,?,?,?)
			ON CONFLICT (task_id, url) DO NOTHING`, taskID, kind, link, title, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		added = true
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated_at = ? WHERE id = ?`, now, taskID)
		return err
	})
	return added && err == nil, err
}
