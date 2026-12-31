package hours_test

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core"
)

// newMeeting is the diary form with one new meeting that others were in.
func newMeeting(actionables string, others ...*core.User) url.Values {
	f := url.Values{"day": {today}, "do": {"save"}, "row": {"n1"}, "kind_n1": {"meeting"},
		"hours_n1": {"1"}, "note_n1": {"Planning call"},
		"people_n1": {"1"}, "act_n1": {actionables}, "learn_n1": {""}}
	for _, o := range others {
		f.Add("with_n1", strconv.FormatInt(o.ID, 10))
	}
	return f
}

func TestSharedMeeting(t *testing.T) {
	e := setup(t)
	e.post(e.Member, "/hours/day", newMeeting("Book the venue.", e.Other), "ok")
	meeting := strconv.Itoa(e.count(`SELECT id FROM meetings`))
	if n := e.count(`SELECT count(*) FROM meeting_people`); n != 2 {
		t.Fatalf("people: %d, want 2", n)
	}
	// Nothing is written into the other person's hours until they say.
	if n := e.count(`SELECT count(*) FROM other_time WHERE user_id = ?`, e.Other.ID); n != 0 {
		t.Fatalf("other's hours written for them: %d", n)
	}

	page := e.page(e.Other, "/hours")
	for _, want := range []string{"meeting: Planning call", "Add to my hours", "Add meeting", "Actionables: Book the venue.", `class="bell-count">1<`} {
		if !strings.Contains(page, want) {
			t.Errorf("tagged person's day lacks %q", want)
		}
	}

	// A day with a meeting still waiting cannot be submitted.
	f := url.Values{"day": {today}, "do": {"submit"}, "row": {"n1"}, "kind_n1": {"other"}, "hours_n1": {"2"}, "note_n1": {"Email"}}
	if res := e.Post(e.Other, "/hours/day", f); res.Code != 400 || !strings.Contains(res.Body.String(), "Add it to your hours or leave it out") {
		t.Fatalf("submit past an invite: %d", res.Code)
	}

	join := url.Values{"day": {today}, "join": {meeting}}
	e.post(e.Other, "/hours/day", join, "ok")
	e.post(e.Other, "/hours/day", join, "ok") // a second click adds nothing
	if n := e.count(`SELECT COALESCE(sum(minutes),0) FROM other_time WHERE user_id = ? AND meeting_id = ?`, e.Other.ID, meeting); n != 60 {
		t.Fatalf("other's minutes: %d, want 60", n)
	}
	page = e.page(e.Other, "/hours")
	if strings.Contains(page, "You were in") || strings.Contains(page, "bell-count") {
		t.Error("the sign stayed after the meeting was added")
	}
	for _, want := range []string{"Logged by " + e.Member.Name, "Book the venue.", "Key learnings", "Participants", "readonly"} {
		if !strings.Contains(page, want) {
			t.Errorf("added row lacks %q", want)
		}
	}

	// Both write the minutes; the second started from an older copy. The hours
	// sent by someone who did not log it are ignored: the length is the meeting's.
	row := strconv.Itoa(e.count(`SELECT id FROM other_time WHERE user_id = ?`, e.Other.ID))
	mine := url.Values{"day": {today}, "do": {"save"}, "row": {"o" + row},
		"hours_o" + row: {"5"}, "was_hours_o" + row: {"1"}, "note_o" + row: {"Planning call"}, "was_note_o" + row: {"Planning call"},
		"was_act_o" + row: {"Book the venue."}, "act_o" + row: {"Book the venue.\nBudget by Monday."},
		"was_learn_o" + row: {""}, "learn_o" + row: {"Start earlier."},
		"people_o" + row: {"1"}, "with_o" + row: {num(e.Admin.ID)}}
	e.post(e.Member, "/hours/meetings/"+meeting, url.Values{"was_act": {"Book the venue."}, "act": {"Book the venue.\nFour videos."}}, "ok")
	e.post(e.Other, "/hours/day", mine, "ok")
	if got, want := e.str(`SELECT actionables FROM meetings`), "Book the venue.\nFour videos.\nBudget by Monday."; got != want {
		t.Errorf("actionables = %q, want %q", got, want)
	}
	if got := e.str(`SELECT learnings FROM meetings`); got != "Start earlier." {
		t.Errorf("learnings = %q", got)
	}
	if n := e.count(`SELECT minutes FROM other_time WHERE user_id = ?`, e.Other.ID); n != 60 {
		t.Errorf("a participant set their own length: %d", n)
	}
	// Any participant can add another.
	if n := e.count(`SELECT count(*) FROM meeting_people WHERE user_id = ?`, e.Admin.ID); n != 1 {
		t.Errorf("participant added by a participant: %d", n)
	}
	e.post(e.Admin, "/hours/day", url.Values{"day": {today}, "skip": {meeting}}, "ok")

	// Minutes and participants stay open after the day is locked; strangers
	// cannot touch them.
	e.post(e.Other, "/hours/day", url.Values{"day": {today}, "do": {"submit"}}, "ok")
	if page = e.page(e.Other, "/hours"); !strings.Contains(page, "Save minutes") || !strings.Contains(page, "1h long") {
		t.Error("locked day lacks the minutes or the length")
	}
	e.post(e.Other, "/hours/meetings/"+meeting, url.Values{"was_learn": {"Start earlier."}, "learn": {"Done."}}, "ok")
	stranger := e.AddManager("Sam Stranger", "sam@example.com")
	if res := e.Post(stranger, "/hours/meetings/"+meeting, url.Values{"act": {"x"}}); res.Code != 404 {
		t.Errorf("a person not in the meeting: %d, want 404", res.Code)
	}
	if res := e.Post(stranger, "/hours/day", join); res.Code != 404 {
		t.Errorf("joining a meeting one was not tagged in: %d, want 404", res.Code)
	}
}

// The length is set once, by whoever logged the meeting, and reaches every open
// day. A locked day keeps what it was locked with.
func TestMeetingLengthSetsEveryonesHours(t *testing.T) {
	e := setup(t)
	e.post(e.Member, "/hours/day", newMeeting("", e.Other, e.Admin), "ok")
	meeting := num(int64(e.count(`SELECT id FROM meetings`)))
	row := num(int64(e.count(`SELECT id FROM other_time`)))
	join := url.Values{"day": {today}, "join": {meeting}}
	e.post(e.Other, "/hours/day", join, "ok")
	e.post(e.Admin, "/hours/day", join, "ok")
	e.post(e.Admin, "/hours/day", url.Values{"day": {today}, "do": {"submit"}}, "ok")

	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "do": {"save"}, "row": {"o" + row},
		"hours_o" + row: {"1:30"}, "was_hours_o" + row: {"1"}, "note_o" + row: {"Planning call"}, "was_note_o" + row: {"Planning call"}}, "ok")
	for _, c := range []struct {
		who  *core.User
		want int
	}{{e.Member, 90}, {e.Other, 90}, {e.Admin, 60}} {
		if got := e.minutes(c.who); got != c.want {
			t.Errorf("%s: %d minutes, want %d", c.who.Name, got, c.want)
		}
	}

	// Reopened, the locked day shows the corrected length before it is submitted.
	e.post(e.Admin, "/hours/reopen", url.Values{"day": {today}}, "ok")
	page := e.page(e.Admin, "/hours")
	if !strings.Contains(page, `value="1h 30m"`) && !strings.Contains(page, `value="1:30"`) {
		t.Error("reopened day does not show the corrected length")
	}
}

// Participants filled in with no length is said so, not dropped.
func TestMeetingNeedsItsLength(t *testing.T) {
	e := setup(t)
	f := newMeeting("Book the venue.", e.Other)
	f.Set("hours_n1", "")
	f.Set("note_n1", "")
	if res := e.Post(e.Member, "/hours/day", f); res.Code != 400 || !strings.Contains(res.Body.String(), "Say how long the meeting was") {
		t.Errorf("meeting with no length: %d", res.Code)
	}
}

func TestMeetingLeftOutRemovedAndUntagged(t *testing.T) {
	e := setup(t)
	e.post(e.Member, "/hours/day", newMeeting("", e.Other, e.Admin), "ok")
	meeting := strconv.Itoa(e.count(`SELECT id FROM meetings`))
	row := strconv.Itoa(e.count(`SELECT id FROM other_time`))

	e.post(e.Other, "/hours/day", url.Values{"day": {today}, "skip": {meeting}}, "ok")
	if page := e.page(e.Other, "/hours"); strings.Contains(page, "You were in") {
		t.Error("a meeting left out still asks")
	}

	// Whoever logged it can take a person off before they add it.
	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "do": {"save"}, "row": {"o" + row},
		"hours_o" + row: {"1"}, "was_hours_o" + row: {"1"}, "note_o" + row: {"Planning call"}, "was_note_o" + row: {"Planning call"},
		"people_o" + row: {"1"}, "was_with_o" + row: {strconv.FormatInt(e.Other.ID, 10), strconv.FormatInt(e.Admin.ID, 10)},
		"with_o" + row: {strconv.FormatInt(e.Other.ID, 10)}}, "ok")
	if page := e.page(e.Admin, "/hours"); strings.Contains(page, "You were in") {
		t.Error("an untagged person is still asked")
	}

	// Removing the only hours on it removes the meeting.
	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "row": {"o" + row}, "remove": {"o" + row}}, "ok")
	if n := e.count(`SELECT (SELECT count(*) FROM meetings) + (SELECT count(*) FROM meeting_people)`); n != 0 {
		t.Errorf("left behind: %d", n)
	}
}

// A meeting nobody else is in stays an ordinary row.
func TestMeetingAlone(t *testing.T) {
	e := setup(t)
	e.post(e.Member, "/hours/day", newMeeting(""), "ok")
	if n := e.count(`SELECT count(*) FROM meetings`); n != 0 {
		t.Errorf("meetings: %d, want 0", n)
	}
}
