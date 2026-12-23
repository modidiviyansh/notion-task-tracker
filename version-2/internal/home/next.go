package home

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"updesk/internal/core"
)

const (
	nextNotices = 3
	awayDays    = 7      // how far ahead "who is away" and "this week" look
	fullDay     = 8 * 60 // the height of the week's bars, unless a day is longer

	isOpen = `t.status IN ('backlog','todo','doing','review')`
)

type away struct {
	UserID           int64
	Name, Start, End string
	Half, Today      bool
}

// nextData is UpNext: Team today for a lead, My day for everyone.
type nextData struct {
	Date, Greeting, FirstName string

	Lead bool   // may switch to Team today
	Team bool   // Team today is shown, not My day
	Here string // where the forms on this page come back to

	Notices     []notice
	MoreNotices bool
	Links       []link

	Desk  teamData // Team today
	Day   dayData  // My day
	Pager core.Pager
}

// greeting goes by the clock in India.
func greeting(hour int) string {
	switch {
	case hour < 5:
		return "Up late"
	case hour < 12:
		return "Good morning"
	case hour < 17:
		return "Good afternoon"
	}
	return "Good evening"
}

// monday is the first day of t's week.
func monday(t time.Time) time.Time {
	return t.AddDate(0, 0, -(int(t.Weekday())+6)%7)
}

// next shows a lead the team, unless they ask for their own day. Anyone else
// gets their own day whatever they ask for.
func (h *handler) next(w http.ResponseWriter, r *http.Request, u *core.User) {
	team := u.IsLead() && r.URL.Query().Get("view") != "mine"
	page := core.PageNumber(r)
	d, more, err := h.nextData(r.Context(), u, team, page)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	// Ticking off the last task of a page leaves nothing on it.
	if page > 1 && len(d.Desk.People) == 0 && len(d.Day.Groups) == 0 {
		first := "/"
		if u.IsLead() && !team {
			first = "/?view=mine"
		}
		http.Redirect(w, r, first, http.StatusSeeOther)
		return
	}
	d.Here = r.URL.RequestURI()
	d.Pager = core.NewPager(r, more)
	h.views.Render(w, r, u, "next.html", core.Page{Title: "UpNext", Nav: "next", Data: d})
}

// nextData reads one page of UpNext; more says whether there is another.
func (h *handler) nextData(ctx context.Context, u *core.User, team bool, page int) (d nextData, more bool, err error) {
	now := h.app.Now().In(h.app.IST)
	d = nextData{
		Date:     now.Format("Monday, 2 January"),
		Greeting: greeting(now.Hour()),
		Lead:     u.IsLead(),
		Team:     team,
	}
	if words := strings.Fields(u.Name); len(words) > 0 {
		d.FirstName = words[0]
	}
	if d.Notices, err = h.noticeList(ctx, false, nextNotices+1, 0); err != nil {
		return d, false, err
	}
	if len(d.Notices) > nextNotices {
		d.Notices, d.MoreNotices = d.Notices[:nextNotices], true
	}
	if d.Links, err = h.linkList(ctx); err != nil {
		return d, false, err
	}
	if team {
		d.Desk, more, err = h.teamToday(ctx, u, now, page)
	} else {
		d.Day, more, err = h.myDay(ctx, u, now, page)
	}
	return d, more, err
}

// week fills in u's own hours for the current week, Monday to Sunday.
func (h *handler) week(ctx context.Context, u *core.User, now time.Time, d *dayData) error {
	start := monday(now)
	minutes := map[string]int{}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM time_entries
		WHERE user_id = ? AND day BETWEEN ? AND ? GROUP BY day`,
		u.ID, core.Day(start), core.Day(start.AddDate(0, 0, 6)))
	if err != nil {
		return err
	}
	defer rows.Close()
	tallest := fullDay
	for rows.Next() {
		var day string
		var m int
		if err := rows.Scan(&day, &m); err != nil {
			return err
		}
		minutes[day] = m
		d.Minutes += m
		tallest = max(tallest, m)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	today := core.Day(now)
	for i := range 7 {
		day := start.AddDate(0, 0, i)
		key := core.Day(day)
		d.Week = append(d.Week, weekDay{
			Label: day.Format("Mon"), Minutes: minutes[key],
			Height: minutes[key] * 100 / tallest, Today: key == today,
		})
	}
	err = h.app.RDB.QueryRowContext(ctx, `SELECT status FROM timesheets WHERE user_id = ? AND week_start = ?`,
		u.ID, core.Day(start)).Scan(&d.Submission)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return err
}

// away lists approved leave from today to a week ahead. Everyone sees it, so it
// reads names and dates only: never the kind or the reason.
func (h *handler) away(ctx context.Context, now time.Time) ([]away, error) {
	today := core.Day(now)
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT p.id, p.name, l.start_date, l.end_date, l.half_day
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'approved' AND p.active = 1 AND l.end_date >= ? AND l.start_date <= ?
		ORDER BY l.start_date, p.name COLLATE NOCASE, l.id LIMIT 50`,
		today, core.Day(now.AddDate(0, 0, awayDays)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []away
	for rows.Next() {
		var a away
		if err := rows.Scan(&a.UserID, &a.Name, &a.Start, &a.End, &a.Half); err != nil {
			return nil, err
		}
		a.Today = a.Start <= today
		out = append(out, a)
	}
	return out, rows.Err()
}
