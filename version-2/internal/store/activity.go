package store

import (
	"context"
	"database/sql"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"updesk/internal/core"
)

// Comment is a note on a task.
type Comment struct {
	ID, TaskID, UserID int64
	Author             string
	Kind               string // one of core.CommentKinds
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
		return r.Scan(&c.ID, &c.TaskID, &c.UserID, &c.Author, &c.Kind, &c.Body, &c.CreatedAt)
	}, `SELECT c.id, c.task_id, c.user_id, p.name, c.kind, c.body, c.created_at FROM comments c
		JOIN users p ON p.id = c.user_id WHERE c.task_id = ? ORDER BY c.id DESC LIMIT ? OFFSET ?`,
		taskID, core.PageSize+1, (page-1)*core.PageSize)
	if len(comments) > core.PageSize {
		comments, older = comments[:core.PageSize], true
	}
	slices.Reverse(comments)
	return comments, older, err
}

// AddComment posts a plain update on a visible task.
func (s *Store) AddComment(ctx context.Context, u *core.User, taskID int64, body string) (int64, error) {
	return s.AddCommentOfKind(ctx, u, taskID, "", body)
}

// AddCommentOfKind comments on a visible task. kind is one of core.CommentKinds;
// "" is a plain update.
func (s *Store) AddCommentOfKind(ctx context.Context, u *core.User, taskID int64, kind, body string) (int64, error) {
	if !writer(u) {
		return 0, ErrForbidden
	}
	if kind == "" {
		kind = core.CommentKinds[0]
	}
	if !slices.Contains(core.CommentKinds, kind) {
		return 0, InputError("Pick a comment type from the list.")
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
		res, err := tx.ExecContext(ctx, `INSERT INTO comments (task_id, user_id, kind, body, created_at) VALUES (?,?,?,?,?)`,
			taskID, u.ID, kind, body, now)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE tasks SET updated_by = ?, updated_at = ? WHERE id = ?`, u.ID, now, taskID); err != nil {
			return err
		}
		return s.notifyComment(ctx, tx, u, taskID, body)
	})
	return id, err
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}

func (s *Store) notifyComment(ctx context.Context, tx *sql.Tx, actor *core.User, taskID int64, body string) error {
	mentioned, err := s.mentionedUsers(ctx, tx, body)
	if err != nil {
		return err
	}
	seen := map[int64]bool{actor.ID: true}
	for _, m := range mentioned {
		if seen[m.ID] {
			continue
		}
		ok, err := CanSee(ctx, tx, &m, taskID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		seen[m.ID] = true
		if err := s.app.Notify(ctx, tx, core.InboxItem{
			UserID: m.ID, ActorID: actor.ID, Kind: "task_mention", TaskID: taskID,
		}); err != nil {
			return err
		}
	}
	assignees, err := collect(ctx, tx, scanID, `SELECT user_id FROM task_assignees WHERE task_id = ?`, taskID)
	if err != nil {
		return err
	}
	for _, aid := range assignees {
		if seen[aid] {
			continue
		}
		seen[aid] = true
		if err := s.app.Notify(ctx, tx, core.InboxItem{
			UserID: aid, ActorID: actor.ID, Kind: "task_comment", TaskID: taskID,
		}); err != nil {
			return err
		}
	}
	var createdBy int64
	if err := tx.QueryRowContext(ctx, `SELECT created_by FROM tasks WHERE id = ?`, taskID).Scan(&createdBy); err != nil {
		return err
	}
	if !seen[createdBy] {
		seen[createdBy] = true
		if err := s.app.Notify(ctx, tx, core.InboxItem{
			UserID: createdBy, ActorID: actor.ID, Kind: "task_comment", TaskID: taskID,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) mentionedUsers(ctx context.Context, tx *sql.Tx, body string) ([]core.User, error) {
	if !strings.ContainsRune(body, '@') {
		return nil, nil
	}
	users, err := collect(ctx, tx, func(r *sql.Rows, u *core.User) error {
		return r.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager)
	}, `SELECT `+userCols+` FROM users WHERE active = 1 ORDER BY name COLLATE NOCASE, id LIMIT 500`)
	if err != nil {
		return nil, err
	}
	byWords := slices.Clone(users)
	slices.SortStableFunc(byWords, func(a, b core.User) int {
		return len(strings.Fields(b.Name)) - len(strings.Fields(a.Name))
	})

	var out []core.User
	seen := map[int64]bool{}
	add := func(u core.User) {
		if !seen[u.ID] {
			seen[u.ID] = true
			out = append(out, u)
		}
	}
	for i := 0; i < len(body); {
		r, w := utf8.DecodeRuneInString(body[i:])
		if r != '@' {
			i += w
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(body[:i])
			if isWordRune(prev) {
				i += w
				continue
			}
		}
		rest := body[i+w:]
		if u, step, ok := matchMultiWord(rest, byWords); ok {
			add(u)
			i += w + step
			continue
		}
		end := 0
		for end < len(rest) {
			c, cw := utf8.DecodeRuneInString(rest[end:])
			if !isWordRune(c) && c != '.' && c != '_' && c != '-' {
				break
			}
			end += cw
		}
		tok := strings.TrimRight(rest[:end], ".,;:!?_-")
		if tok != "" {
			if u, err := matchUser(users, tok); err == nil {
				add(u)
			}
		}
		i += w + end
	}
	return out, nil
}

func matchMultiWord(rest string, users []core.User) (core.User, int, bool) {
	for _, u := range users {
		fields := strings.Fields(u.Name)
		if len(fields) < 2 {
			continue
		}
		full := strings.Join(fields, " ")
		if len(rest) < len(full) || !strings.EqualFold(rest[:len(full)], full) {
			continue
		}
		if len(rest) > len(full) {
			next, _ := utf8.DecodeRuneInString(rest[len(full):])
			if isWordRune(next) {
				continue
			}
		}
		return u, len(full), true
	}
	return core.User{}, 0, false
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
