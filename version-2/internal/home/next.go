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
	awayDays    = 7      // how far ahead "who is away" looks
	fullDay     = 8 * 60 // the height of the week's bars, unless a day is longer
)

type away struct {
	UserID           int64
	Name, Start, End string
	Half, Today      bool
}

// nextData is UpNext: Team lanes for a lead, My day for everyone.
type nextData struct {
	Date, Greeting, FirstName string

	Lead bool   // may switch to Team
	Team bool   // Team lanes are shown, not My day
	Here string // where the forms on this page come back to

	Notices     []notice
	MoreNotices bool
	Links       []link

	Desk  teamData // Team lanes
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
	if page > 1 && len(d.Desk.Lanes) == 0 && len(d.Day.Lanes) == 0 {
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
		if err != nil {
			return d, false, err
		}
		// A lead lands here, so what they have not submitted is said here too.
		d.Day.Due, err = h.diaryDue(ctx, u, now)
	} else {
		d.Day, more, err = h.myDay(ctx, u, now, page)
	}
	return d, more, err
}

// week fills in u's own hours for the current week, Monday to Sunday.
func (h *handler) week(ctx context.Context, u *core.User, now time.Time, d *dayData) error {
	start := monday(now)
	minutes := map[string]int{}
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT day, sum(minutes) FROM all_time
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
	// The week's pill names the state that most needs a look, and its days.
	err = h.app.RDB.QueryRowContext(ctx, `SELECT status, count(*) FROM diary_days
		WHERE user_id = ? AND day BETWEEN ? AND ? AND status <> 'draft' GROUP BY status
		ORDER BY CASE status WHEN 'sent_back' THEN 0 WHEN 'submitted' THEN 1 ELSE 2 END LIMIT 1`,
		u.ID, core.Day(start), core.Day(start.AddDate(0, 0, 6))).Scan(&d.Submission, &d.SubmissionDays)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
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
