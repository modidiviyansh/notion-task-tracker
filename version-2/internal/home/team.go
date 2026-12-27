package home

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	deskRequests = 10 // leave and weeks shown in "Needs you"; the rest are in their queues
	deskUnowned  = 5
	laneCap      = 5
)

var kindLabels = map[string]string{"casual": "Casual", "sick": "Sick", "other": "Other"}

type askedLeave struct {
	ID           int64
	Name, Kind   string
	Start, End   string
	Half         bool
	Reason       string
	AlsoAwayThen string // names, or ""
}

// sentWeek is one person's submitted days in one week, decided together.
type sentWeek struct {
	UserID        int64
	Name, Week    string
	SubmittedAt   string // the latest of the days
	Days, Minutes int
}

type teamLane struct {
	store.PersonLane
	IsYou      bool
	Away       *away
	SinceLabel string
}

type teamData struct {
	Leave        []askedLeave
	LeaveCount   int
	Weeks        []sentWeek
	WeekCount    int
	Unowned      []store.LaneTask
	UnownedCount int
	UnownedLate  int
	Owners       []core.User // for the "Give to" pickers
	Lanes        []teamLane
	Deadlines    []deadline
}

// NeedsYou is how many things wait for this lead.
func (d teamData) NeedsYou() int { return d.LeaveCount + d.WeekCount + d.UnownedCount }

// NeedsSummary names what is waiting for the phone card.
func (d teamData) NeedsSummary() string {
	var parts []string
	if d.UnownedCount > 0 {
		parts = append(parts, "Owners")
	}
	if d.LeaveCount > 0 {
		parts = append(parts, "leave")
	}
	if d.WeekCount > 0 {
		parts = append(parts, "hours")
	}
	if len(parts) == 0 {
		return "Nothing waiting"
	}
	s := strings.Join(parts, ", ")
	return strings.ToUpper(s[:1]) + s[1:]
}

// SummaryLine describes what waits for the lead in one calm sentence.
func (d teamData) SummaryLine() string {
	switch needs := d.NeedsYou(); needs {
	case 0:
		if !slices.ContainsFunc(d.Lanes, func(l teamLane) bool { return l.Open > 0 }) {
			return "Nothing needs you. All caught up."
		}
		return "Nothing needs you."
	case 1:
		return "One thing needs you."
	default:
		return fmt.Sprintf("%d things need you.", needs)
	}
}

// deadlinesShown is how many dated tasks get a plan on the team view.
const deadlinesShown = 3

func (h *handler) deadlines(ctx context.Context, u *core.User, now time.Time) ([]deadline, error) {
	dated, err := h.store.Deadlines(ctx, u, now, deadlinesShown)
	if err != nil {
		return nil, err
	}
	out := make([]deadline, len(dated))
	for i, t := range dated {
		due, err := core.ParseDay(t.Due)
		if err != nil {
			return nil, err
		}
		out[i] = deadline{Dated: t, DueLabel: due.Format("Mon 2 Jan"), Days: planDays(t.Steps, due, now)}
		for _, s := range t.Steps {
			out[i].Left += s.Minutes
		}
	}
	return out, nil
}

// teamToday is for leads only; next decides that.
func (h *handler) teamToday(ctx context.Context, u *core.User, now time.Time, page int) (d teamData, more bool, err error) {
	if d.Leave, d.LeaveCount, err = h.askedLeave(ctx, u); err != nil {
		return d, false, err
	}
	if d.Weeks, d.WeekCount, err = h.sentWeeks(ctx, u); err != nil {
		return d, false, err
	}
	home, err := h.store.TeamHome(ctx, u, now, page, laneCap, deskUnowned)
	if err != nil {
		return d, false, err
	}
	d.Unowned = home.Unowned
	d.UnownedCount = home.UnownedCount
	d.UnownedLate = home.UnownedLate
	more = home.MorePeople
	if page == 1 {
		if d.Deadlines, err = h.deadlines(ctx, u, now); err != nil {
			return d, false, err
		}
	}

	if d.UnownedCount > 0 {
		if d.Owners, err = h.store.ActiveUsers(ctx); err != nil {
			return d, false, err
		}
	}

	leave, err := h.away(ctx, now)
	if err != nil {
		return d, false, err
	}
	first := map[int64]*away{} // the list starts with the earliest
	for i := range leave {
		if first[leave[i].UserID] == nil {
			first[leave[i].UserID] = &leave[i]
		}
	}
	d.Lanes = make([]teamLane, len(home.Lanes))
	for i, l := range home.Lanes {
		d.Lanes[i] = teamLane{
			PersonLane: l,
			IsYou:      l.UserID == u.ID,
			Away:       first[l.UserID],
			SinceLabel: sinceLabel(l.Since, now),
		}
	}
	return d, more, nil
}

// askedLeave is the pending leave u may decide, with who else is off then.
func (h *handler) askedLeave(ctx context.Context, u *core.User) (out []askedLeave, total int, err error) {
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT l.id, p.name, l.kind, l.start_date, l.end_date, l.half_day, l.reason,
			COALESCE((SELECT group_concat(o.name, ', ' ORDER BY o.name COLLATE NOCASE) FROM users o
				WHERE o.active = 1 AND o.id <> l.user_id AND EXISTS (SELECT 1 FROM leave_requests x
					WHERE x.user_id = o.id AND x.status = 'approved'
						AND x.start_date <= l.end_date AND x.end_date >= l.start_date)), ''),
			count(*) OVER ()
		FROM leave_requests l JOIN users p ON p.id = l.user_id
		WHERE l.status = 'pending' AND `+may+`
		ORDER BY l.start_date, l.id LIMIT ?`, append(args, deskRequests)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var l askedLeave
		if err := rows.Scan(&l.ID, &l.Name, &l.Kind, &l.Start, &l.End, &l.Half, &l.Reason,
			&l.AlsoAwayThen, &total); err != nil {
			return nil, 0, err
		}
		l.Kind = kindLabels[l.Kind]
		out = append(out, l)
	}
	return out, total, rows.Err()
}

// sentWeeks is the weeks with submitted days that u may decide.
func (h *handler) sentWeeks(ctx context.Context, u *core.User) (out []sentWeek, total int, err error) {
	may, args := core.Decides(u, "p")
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT w.user_id, p.name, w.week, w.submitted_at, w.days,
			(SELECT COALESCE(sum(t.minutes),0) FROM all_time t
				WHERE t.user_id = w.user_id AND t.day BETWEEN w.week AND date(w.week, '+6 days')
					AND EXISTS (SELECT 1 FROM diary_days d
						WHERE d.user_id = t.user_id AND d.day = t.day AND d.status = 'submitted')),
			count(*) OVER ()
		FROM (SELECT user_id, date(day, 'weekday 0', '-6 days') AS week,
				COALESCE(max(submitted_at), '') AS submitted_at, count(*) AS days
			FROM diary_days WHERE status = 'submitted' GROUP BY user_id, week) w
		JOIN users p ON p.id = w.user_id
		WHERE `+may+`
		ORDER BY w.week, p.name COLLATE NOCASE, w.user_id LIMIT ?`, append(args, deskRequests)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var s sentWeek
		if err := rows.Scan(&s.UserID, &s.Name, &s.Week, &s.SubmittedAt, &s.Days, &s.Minutes, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, s)
	}
	return out, total, rows.Err()
}
