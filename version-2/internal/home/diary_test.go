package home

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

// due reads u's reminder lines as "day", "day today" or "day back".
func due(t testing.TB, env *coretest.Env, u *core.User) []string {
	t.Helper()
	d, _, err := (&handler{app: env.App, store: store.New(env.App)}).nextData(ctx, u, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range d.Day.Due {
		s := l.Day
		if l.Today {
			s += " today"
		}
		if l.SentBack {
			s += " back"
		}
		out = append(out, s)
	}
	return out
}

func joinedOn(t testing.TB, env *coretest.Env, u *core.User, stamp string) {
	t.Helper()
	exec(t, env, `UPDATE users SET created_at = ? WHERE id = ?`, stamp, u.ID)
}

// at is a time of day in India in December 2026. The 21st is a Monday.
func at(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.FixedZone("IST", 5*3600+30*60))
}

func TestDiaryReminderDays(t *testing.T) {
	env := setup(t)
	mira := env.Member
	joinedOn(t, env, mira, "2026-12-01T04:00:00Z")
	expect := func(when time.Time, want ...string) {
		t.Helper()
		env.SetNow(when)
		if got := due(t, env, mira); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", when.Format("Mon 2 15:04"), got, want)
		}
	}
	expect(at(22, 10, 0), "2026-12-21")
	expect(at(22, 16, 59), "2026-12-21")
	expect(at(22, 17, 0), "2026-12-21", "2026-12-22 today")
	expect(at(28, 9, 0), "2026-12-25")  // Monday looks back to Friday
	expect(at(26, 18, 0), "2026-12-25") // nothing is asked of a Saturday
	expect(at(27, 18, 0), "2026-12-25")

	leave := func(from, to, status string, half int) {
		t.Helper()
		exec(t, env, `INSERT INTO leave_requests (user_id, kind, start_date, end_date, half_day, status, created_at)
			VALUES (?,'casual',?,?,?,?,'')`, mira.ID, from, to, half, status)
	}
	leave("2026-12-21", "2026-12-21", "pending", 0)
	leave("2026-12-21", "2026-12-21", "approved", 1) // half a day is still a working day
	expect(at(22, 17, 0), "2026-12-21", "2026-12-22 today")
	leave("2026-12-21", "2026-12-22", "approved", 0)
	expect(at(22, 17, 0), "2026-12-18")
	exec(t, env, `DELETE FROM leave_requests`)

	// Days before joining ask for nothing. 20:00 UTC on the 21st is the 22nd here.
	joinedOn(t, env, mira, "2026-12-21T20:00:00Z")
	expect(at(22, 10, 0))
	expect(at(22, 17, 0), "2026-12-22 today")
}

func TestDiaryReminderStates(t *testing.T) {
	env := setup(t)
	mira := env.Member
	joinedOn(t, env, mira, "2026-12-01T04:00:00Z")
	env.SetNow(at(22, 18, 0))
	mark := func(u *core.User, day, status, note string) {
		t.Helper()
		exec(t, env, `INSERT INTO diary_days (user_id, day, status, note) VALUES (?,?,?,?)
			ON CONFLICT (user_id, day) DO UPDATE SET status = excluded.status, note = excluded.note`, u.ID, day, status, note)
	}
	page := func() string { return body(t, env.Get(mira, "/"), http.StatusOK) }

	mark(env.Other, "2026-12-11", "sent_back", "not-miras")
	has(t, page(), "Monday 21 Dec is not submitted.", `href="/hours?day=2026-12-21"`,
		"Today is not submitted yet.", `href="/hours?day=2026-12-22"`)
	hasNot(t, page(), "not-miras", "sent back")

	mark(mira, "2026-12-21", "submitted", "")
	mark(mira, "2026-12-22", "draft", "")
	if got := due(t, env, mira); !slices.Equal(got, []string{"2026-12-22 today"}) {
		t.Errorf("draft today: %v", got)
	}
	mark(mira, "2026-12-22", "approved", "")
	if got := due(t, env, mira); len(got) != 0 {
		t.Errorf("all in: %v", got)
	}
	hasNot(t, page(), "diary-due")

	// A day sent back is named however old it is, and only once.
	mark(mira, "2026-12-21", "sent_back", "add the standup")
	mark(mira, "2026-12-11", "sent_back", "add the standup")
	if got := due(t, env, mira); !slices.Equal(got, []string{"2026-12-11 back"}) {
		t.Errorf("sent back: %v", got)
	}
	has(t, page(), "Friday 11 Dec was sent back, and 1 more day: add the standup", `href="/hours?day=2026-12-11"`)
	hasNot(t, page(), "is not submitted")
}

func TestDiaryReminderIsOnBothViews(t *testing.T) {
	env := setup(t)
	joinedOn(t, env, env.Admin, "2026-12-01T04:00:00Z")
	has(t, body(t, env.Get(env.Admin, "/?view=mine"), http.StatusOK), "is not submitted")
	// A lead lands on the team view, so it is said there too.
	has(t, body(t, env.Get(env.Admin, "/"), http.StatusOK), "is not submitted", "diary-due")
}

func TestNeedsYouGroupsSubmittedDaysByWeek(t *testing.T) {
	env := setup(t)
	day := func(d, status, submitted string) {
		t.Helper()
		exec(t, env, `INSERT INTO diary_days (user_id, day, status, submitted_at) VALUES (?,?,?,?)`,
			env.Member.ID, d, status, submitted)
	}
	meet := func(d string, minutes int) {
		t.Helper()
		exec(t, env, `INSERT INTO other_time (user_id, day, kind, minutes, note, created_at)
			VALUES (?,?,'meeting',?,'planning','')`, env.Member.ID, d, minutes)
	}
	work := task(t, env, env.Member, store.NewTask{Title: "work"})
	exec(t, env, `INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
		VALUES (?,?,'2026-12-14',120,'built','')`, env.Member.ID, work)
	meet("2026-12-14", 30)
	day("2026-12-14", "submitted", "2026-12-14T12:00:00Z") // Monday
	meet("2026-12-20", 60)
	day("2026-12-20", "submitted", "2026-12-20T09:00:00Z") // Sunday, same week
	meet("2026-12-15", 600)
	day("2026-12-15", "approved", "2026-12-21T09:00:00Z")
	meet("2026-12-16", 600)
	day("2026-12-16", "sent_back", "2026-12-21T09:00:00Z")
	meet("2026-12-17", 600) // still a draft
	meet("2026-12-21", 15)
	day("2026-12-21", "submitted", "2026-12-21T13:00:00Z") // the next week

	d := team(t, env, env.Admin)
	want := []sentWeek{
		{UserID: env.Member.ID, Name: "Mira Member", Week: "2026-12-14", SubmittedAt: "2026-12-20T09:00:00Z", Days: 2, Minutes: 210},
		{UserID: env.Member.ID, Name: "Mira Member", Week: "2026-12-21", SubmittedAt: "2026-12-21T13:00:00Z", Days: 1, Minutes: 15},
	}
	if d.WeekCount != 2 || !slices.Equal(d.Weeks, want) {
		t.Errorf("weeks: %d %+v", d.WeekCount, d.Weeks)
	}
	path := "/hours/approvals/" + strconv.FormatInt(env.Member.ID, 10) + "/2026-12-14"
	has(t, body(t, env.Get(env.Admin, "/"), http.StatusOK), `action="`+path+`/approve" data-quick`, `href="`+path+`"`,
		`name="submitted_at" value="2026-12-20T09:00:00Z"`, "week of 14 Dec, 2 days, 3h 30m", "week of 21 Dec, 1 day, 15m")
}
