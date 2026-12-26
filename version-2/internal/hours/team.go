package hours

// The Team tab: one day of everybody, for leads.

import (
	"context"
	"database/sql"
	"net/http"

	"updesk/internal/core"
)

// listSize bounds the lists that gather everybody's lines.
const listSize = 200

type member struct {
	ID              int64
	Name            string
	Status          string // of the diary day
	TaskWork, Other int
	Leave           int // 0 none, 1 half a day, 2 the whole day
	Decides         bool
}

// State says in a few words where this person's day stands.
func (m member) State() string {
	switch {
	case m.Status == "submitted" || m.Status == "approved" || m.Status == "sent_back":
		return dayLabel(m.Status)
	case m.TaskWork+m.Other > 0:
		return "Not submitted"
	case m.Leave == 2:
		return "On leave"
	}
	return "Nothing logged"
}

type said struct {
	Name, Text string
}

type overTask struct {
	ID               int64
	Title            string
	Logged, Expected int
}

type chosen struct {
	Name  string
	Tasks []taskOption
}

type teamData struct {
	Day, Today, PrevDay, NextDay, Week string
	People                             []member
	Pager                              core.Pager
	Blockers                           []said
	Over                               []overTask
	Picks                              []chosen
}

func (h *handler) team(w http.ResponseWriter, r *http.Request, u *core.User) {
	today := h.app.Today()
	day, ok := parseDay(r.URL.Query().Get("day"))
	if !ok || core.Day(day) > today {
		day, _ = core.ParseDay(today)
	}
	d := teamData{Day: core.Day(day), Today: today, PrevDay: core.Day(day.AddDate(0, 0, -1)), Week: core.Day(monday(day))}
	if d.Day < today {
		d.NextDay = core.Day(day.AddDate(0, 0, 1))
	}
	if err := h.loadTeam(r, u, &d); err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	h.views.Render(w, r, u, "team.html", core.Page{Title: "Team hours", Nav: "hours", Data: d})
}

// each runs a query and hands over its rows one by one.
func (h *handler) each(ctx context.Context, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := h.app.RDB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (h *handler) loadTeam(r *http.Request, u *core.User, d *teamData) error {
	ctx := r.Context()
	may, args := core.Decides(u, "p")
	// Someone who joined later is left out, unless they wrote that day anyway.
	args = append(args, d.Day, d.Day, d.Day, d.Day, d.Day, d.Day, core.PageSize+1, (core.PageNumber(r)-1)*core.PageSize)
	err := h.each(ctx, `SELECT p.id, p.name, (`+may+`),
			COALESCE((SELECT status FROM diary_days WHERE user_id = p.id AND day = ?), 'draft'),
			(SELECT COALESCE(sum(minutes),0) FROM time_entries WHERE user_id = p.id AND day = ?),
			(SELECT COALESCE(sum(minutes),0) FROM other_time WHERE user_id = p.id AND day = ?),
			COALESCE((SELECT max(CASE half_day WHEN 1 THEN 1 ELSE 2 END) FROM leave_requests
				WHERE user_id = p.id AND status = 'approved' AND ? BETWEEN start_date AND end_date), 0)
		FROM users p
		WHERE p.active = 1 AND (date(p.created_at, '+330 minutes') <= ?
			OR EXISTS (SELECT 1 FROM all_time WHERE user_id = p.id AND day = ?))
		ORDER BY p.name COLLATE NOCASE, p.id LIMIT ? OFFSET ?`, args, func(rows *sql.Rows) error {
		var m member
		if err := rows.Scan(&m.ID, &m.Name, &m.Decides, &m.Status, &m.TaskWork, &m.Other, &m.Leave); err != nil {
			return err
		}
		d.People = append(d.People, m)
		return nil
	})
	if err != nil {
		return err
	}
	d.Pager = core.NewPager(r, len(d.People) > core.PageSize)
	d.People = d.People[:min(len(d.People), core.PageSize)]

	err = h.each(ctx, `SELECT p.name, d.blockers FROM diary_days d JOIN users p ON p.id = d.user_id
		WHERE d.day = ? AND d.blockers <> '' AND p.active = 1
		ORDER BY p.name COLLATE NOCASE, p.id LIMIT ?`, []any{d.Day, listSize}, func(rows *sql.Rows) error {
		var s said
		if err := rows.Scan(&s.Name, &s.Text); err != nil {
			return err
		}
		d.Blockers = append(d.Blockers, s)
		return nil
	})
	if err != nil {
		return err
	}

	// A main task expects what was typed on it, or what its subtasks add up to,
	// and has the time of both.
	err = h.each(ctx, `SELECT id, title, logged, expected FROM (
			SELECT t.id, t.title,
				COALESCE(NULLIF(t.expected_minutes, 0),
					(SELECT sum(c.expected_minutes) FROM tasks c WHERE c.parent_id = t.id), 0) AS expected,
				COALESCE((SELECT sum(e.minutes) FROM time_entries e
					WHERE e.task_id IN (SELECT c.id FROM tasks c WHERE c.id = t.id OR c.parent_id = t.id)), 0) AS logged
			FROM tasks t WHERE t.parent_id IS NULL AND t.status IN ('backlog','todo','doing','review'))
		WHERE expected > 0 AND logged > expected
		ORDER BY logged - expected DESC, id LIMIT ?`, []any{core.PageSize}, func(rows *sql.Rows) error {
		var o overTask
		if err := rows.Scan(&o.ID, &o.Title, &o.Logged, &o.Expected); err != nil {
			return err
		}
		d.Over = append(d.Over, o)
		return nil
	})
	if err != nil {
		return err
	}

	last := int64(0)
	return h.each(ctx, `SELECT p.id, p.name, t.id, t.title
		FROM day_plan d
		JOIN users p ON p.id = d.user_id
		JOIN tasks t ON t.id = d.task_id
		WHERE p.active = 1 AND t.status IN ('backlog','todo','doing','review')
		ORDER BY p.name COLLATE NOCASE, p.id, t.priority = 0, t.priority, t.id LIMIT ?`, []any{listSize},
		func(rows *sql.Rows) error {
			var person int64
			var name string
			var o taskOption
			if err := rows.Scan(&person, &name, &o.ID, &o.Title); err != nil {
				return err
			}
			if person != last {
				d.Picks, last = append(d.Picks, chosen{Name: name}), person
			}
			d.Picks[len(d.Picks)-1].Tasks = append(d.Picks[len(d.Picks)-1].Tasks, o)
			return nil
		})
}
