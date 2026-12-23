package dates

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Tuesday 22 December 2026, 10:00 in India.
var now = time.Date(2026, 12, 22, 10, 0, 0, 0, ist)

func TestParse(t *testing.T) {
	type c struct {
		in, title, due string
		priority       int
		people         string // space separated
		project        string
	}
	// plain: the line must come through untouched.
	plain := func(s string) c { return c{in: s, title: s} }

	cases := []c{
		// Relative words.
		{in: "Call the bank today", title: "Call the bank", due: "2026-12-22"},
		{in: "Call the bank tonight", title: "Call the bank", due: "2026-12-22"},
		{in: "Tomorrow call the bank", title: "call the bank", due: "2026-12-23"},
		{in: "Call the bank tmrw", title: "Call the bank", due: "2026-12-23"},
		{in: "Call the bank TOMORROW!", title: "Call the bank", due: "2026-12-23"},
		{in: "Send it the day after tomorrow", title: "Send it", due: "2026-12-24"},
		{in: "Send it day after tomorrow", title: "Send it", due: "2026-12-24"},
		{in: "Send report in 3 days", title: "Send report", due: "2026-12-25"},
		{in: "Send report in 1 day", title: "Send report", due: "2026-12-23"},
		{in: "Renew domain in 2 weeks", title: "Renew domain", due: "2027-01-05"},
		{in: "Close books eow", title: "Close books", due: "2026-12-25"},
		{in: "Close books EOM", title: "Close books", due: "2026-12-31"},

		// Weekdays. Today is a Tuesday.
		{in: "Demo friday", title: "Demo", due: "2026-12-25"},
		{in: "Demo tuesday", title: "Demo", due: "2026-12-29"},
		{in: "Demo this tuesday", title: "Demo", due: "2026-12-22"},
		{in: "Demo this fri", title: "Demo", due: "2026-12-25"},
		{in: "Demo next fri", title: "Demo", due: "2027-01-01"},
		{in: "Demo next friday", title: "Demo", due: "2027-01-01"},
		{in: "Demo next monday", title: "Demo", due: "2026-12-28"},
		{in: "Demo next sun", title: "Demo", due: "2027-01-03"},
		{in: "Submit by fri", title: "Submit", due: "2026-12-25"},
		{in: "Submit on wed", title: "Submit", due: "2026-12-23"},
		{in: "Submit due thu", title: "Submit", due: "2026-12-24"},
		{in: "Submit by sat", title: "Submit", due: "2026-12-26"},
		{in: "Submit on Friday to Mira", title: "Submit to Mira", due: "2026-12-25"},
		{in: "Demo friday p2 @mira #website", title: "Demo", due: "2026-12-25", priority: 2, people: "mira", project: "website"},

		// Day and month names.
		{in: "File return 5 jan", title: "File return", due: "2027-01-05"},
		{in: "File return 5th January", title: "File return", due: "2027-01-05"},
		{in: "File return 5th of january", title: "File return", due: "2027-01-05"},
		{in: "File return jan 5", title: "File return", due: "2027-01-05"},
		{in: "File return January 5th, 2028", title: "File return", due: "2028-01-05"},
		{in: "File return 5 jan 2028", title: "File return", due: "2028-01-05"},
		{in: "File return by 30 dec", title: "File return", due: "2026-12-30"},
		{in: "File return by the 5th of jan", title: "File return", due: "2027-01-05"},
		{in: "File return 22 dec", title: "File return", due: "2026-12-22"},
		{in: "File return 21 dec", title: "File return", due: "2027-12-21"},
		{in: "Plan offsite 5th march", title: "Plan offsite", due: "2027-03-05"},
		{in: "Plan offsite by 5 may", title: "Plan offsite", due: "2027-05-05"},
		{in: "Plan offsite 5 may", title: "Plan offsite", due: "2027-05-05"},
		{in: "Plan offsite march 5th", title: "Plan offsite", due: "2027-03-05"},
		{in: "Leap check 29 feb 2028", title: "Leap check", due: "2028-02-29"},

		// Numeric, day first.
		{in: "Pay vendor 05/01", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor 5/01", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor 25/12", title: "Pay vendor", due: "2026-12-25"},
		{in: "Pay vendor by 5/1", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor 1/2/2027", title: "Pay vendor", due: "2027-02-01"},
		{in: "Pay vendor 5/1/27", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor 05-01-2027", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor 2027-01-05", title: "Pay vendor", due: "2027-01-05"},
		{in: "Pay vendor due: 05/01.", title: "Pay vendor", due: "2027-01-05"},

		// Leading by/on/due is removed with the date, and nothing else.
		{in: "Ship site due tomorrow", title: "Ship site", due: "2026-12-23"},
		{in: "Ship site due on 5 jan", title: "Ship site", due: "2027-01-05"},
		{in: "Ship site due by friday", title: "Ship site", due: "2026-12-25"},
		{in: "Stand by the door", title: "Stand by the door"},
		{in: "Follow up on invoices tomorrow", title: "Follow up on invoices", due: "2026-12-23"},
		{in: "Call Mira tomorrow, then email", title: "Call Mira then email", due: "2026-12-23"},
		{in: "Call Mira - tomorrow", title: "Call Mira", due: "2026-12-23"},

		// Several dates: the one with by/on/due wins, else the last.
		{in: "Move monday sync to next friday", title: "Move monday sync to", due: "2027-01-01"},
		{in: "Send today report by 5 jan", title: "Send today report", due: "2027-01-05"},
		{in: "Pay by friday the rent for today", title: "Pay the rent for today", due: "2026-12-25"},

		// Priority, people, project.
		{in: "Fix login p1", title: "Fix login", priority: 1},
		{in: "P4 tidy shelves", title: "tidy shelves", priority: 4},
		{in: "Fix login !urgent", title: "Fix login", priority: 1},
		{in: "Fix login !high", title: "Fix login", priority: 2},
		{in: "Fix login !Medium", title: "Fix login", priority: 3},
		{in: "Fix login !low", title: "Fix login", priority: 4},
		{in: "Fix p3 pipeline bug p1", title: "Fix p3 pipeline bug", priority: 1},
		{in: "Review deck @mira @Omar @MIRA", title: "Review deck", people: "mira Omar"},
		{in: "@mira, please review", title: "please review", people: "mira"},
		{in: "Mail hello@example.com", title: "Mail hello@example.com"},
		{in: "New banner #website", title: "New banner", project: "website"},
		{in: "Fix issue #12 #school-site", title: "Fix issue #12", project: "school-site"},
		{in: "tomorrow p1", title: "", due: "2026-12-23", priority: 1},
		{in: "  Spaced    out   tomorrow ", title: "Spaced out", due: "2026-12-23"},
		{in: "", title: ""},

		// False positives: these are ordinary words and stay as typed.
		plain("Offer 24/7 support"),
		plain("Keep the line open 24/7"),
		plain("Answer by 24/7"),
		plain("Sell at 1/2 price"),
		plain("Flat discount on 1/2 price items"),
		plain("Cut 3/4 inch pipe"),
		plain("Rated 10/10"),
		plain("Print class 11/12 timetable"),
		plain("Classes 11/12 results"),
		plain("Set up the 16/9 screen"),
		plain("Do the 5/1 split"),
		plain("Check 31/02"),
		plain("Check 45/13/2027"),
		plain("He sat on the file"),
		plain("Protect from sun damage"),
		plain("Report on SAT scores"),
		plain("Interview Sun Microsystems alumni"),
		plain("Wed planning checklist"),
		plain("We may need more chairs"),
		plain("These 5 may break"),
		plain("The school march is planned"),
		plain("They march 5 km"),
		plain("Ask may 5 be enough"),
		plain("Friday demo prep"),
		plain("Write Monday morning briefing"),
		plain("Review friday's notes"),
		plain("Read today's paper"),
		plain("Numbers since monday"),
		plain("Numbers from last friday"),
		plain("Post every friday"),
		plain("Minutes of 5 jan"),
		plain("Agenda for tomorrow"),
		plain("Finish before friday"),
		plain("Explain the in 3 days of training"),
		plain("Check in 3 rooms"),
		plain("Reply in 9999 days"),
		plain("Discuss next steps"),
		plain("Order 12 marigolds"),
		plain("Upgrade to version 2.5"),
		plain("Open example.com/2027/01/05"),
		plain("Say \"tomorrow\" less"),

		// "by" and "due" make a small day/month a date.
		{in: "Pay vendor by 1/2", title: "Pay vendor", due: "2027-02-01"},
		{in: "Pay vendor by 1/2 @mira p2", title: "Pay vendor", due: "2027-02-01", people: "mira", priority: 2},
		{in: "Submit report due 2/3", title: "Submit report", due: "2027-03-02"},
		{in: "Pay vendor due on 1/2", title: "Pay vendor", due: "2027-02-01"},
		{in: "Pay vendor due by 3/4 in cash", title: "Pay vendor in cash", due: "2027-04-03"},
		plain("Cut costs by 1/2 this quarter"),
		{in: "Submit due on sat", title: "Submit", due: "2026-12-26"},
		{in: "Submit due on sun", title: "Submit", due: "2026-12-27"},
		{in: "Submit due this sat", title: "Submit", due: "2026-12-26"},

		// Counts, scores and ratios.
		plain("Finished 10/12 tasks"),
		plain("Update on 10/12 tasks"),
		plain("Close by 10/12 tickets"),
		plain("Reviewed 11/12 PRs"),
		plain("Scored 12/12"),
		plain("Fix 16/10 layout"),
		plain("Discount on 2/2 items"),
		{in: "Review on 10/12", title: "Review", due: "2027-12-10"},

		// A year we do not read must not be swapped for one we made up.
		plain("Archive event 5 jan 1999"),
		plain("Centennial jan 5, 2100"),
		plain("Pay vendor 5 jan 28"),
		plain("Pay vendor 5 jan '28"),
		plain("Leap check 29 feb"),

		// "next sun", "march", "may" and "in N days" inside a sentence.
		plain("Buy next sun screen"),
		plain("Check next sat scores"),
		plain("Report on next SAT prep"),
		{in: "Demo by next sat at school", title: "Demo at school", due: "2027-01-02"},
		plain("Walk on march 5 km"),
		plain("We depend on 5 may break"),
		{in: "Plan offsite on 5 march", title: "Plan offsite", due: "2027-03-05"},
		{in: "Plan offsite on march 5", title: "Plan offsite", due: "2027-03-05"},
		plain("Fill in 2 days leave"),
		plain("Put in 3 days work"),
		{in: "Send report in 3 days @mira", title: "Send report", due: "2026-12-25", people: "mira"},
		{in: "Send report due in 3 days to Mira", title: "Send report to Mira", due: "2026-12-25"},

		// Wrong ordinals.
		plain("Check 13rd jan"),
		plain("Check jan 11st"),
		plain("Check 1th jan"),
		{in: "Check 23rd jan", title: "Check", due: "2027-01-23"},
		{in: "Check 12th jan", title: "Check", due: "2027-01-12"},

		// A hyphen attached to a word is part of the title.
		{in: "-5 degrees tomorrow", title: "-5 degrees", due: "2026-12-23"},
		plain("--verbose mode"),
		{in: "tomorrow - call Mira", title: "call Mira", due: "2026-12-23"},

		// No dangling "for" before "@name" even when a date follows.
		{in: "Prepare deck for @mira tomorrow", title: "Prepare deck", due: "2026-12-23", people: "mira"},
	}
	if len(cases) < 60 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, tc := range cases {
		got := Parse(tc.in, now)
		if got.Title != tc.title || got.Due != tc.due || got.Priority != tc.priority || got.Project != tc.project ||
			!slices.Equal(got.Assignees, strings.Fields(tc.people)) {
			t.Errorf("Parse(%q)\n got  %+v\n want title=%q due=%q priority=%d people=%q project=%q",
				tc.in, got, tc.title, tc.due, tc.priority, tc.people, tc.project)
		}
	}
}

// "today" is India's, whatever zone the clock is in.
func TestParseUsesIndiaTime(t *testing.T) {
	late := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC) // already 1 Jan in India
	if got := Parse("x today", late).Due; got != "2027-01-01" {
		t.Errorf("today = %s", got)
	}
}

func TestEndOfWeekOnWeekend(t *testing.T) {
	saturday := time.Date(2026, 12, 26, 9, 0, 0, 0, ist)
	if got := Parse("x eow", saturday).Due; got != "2027-01-01" {
		t.Errorf("eow = %s", got)
	}
	friday := time.Date(2026, 12, 25, 9, 0, 0, 0, ist)
	if got := Parse("x eow", friday).Due; got != "2026-12-25" {
		t.Errorf("eow = %s", got)
	}
}

func TestParseWave2(t *testing.T) {
	// Wednesday 23 December 2026, 10:00 in India.
	wed := time.Date(2026, 12, 23, 10, 0, 0, 0, ist)

	type c struct {
		in, title, due string
		priority       int
		people         string
		project        string
	}
	plain := func(s string) c { return c{in: s, title: s} }

	cases := []c{
		// Section 3 table (today = Wednesday 2026-12-23).
		{in: "Ship site next week", title: "Ship site", due: "2026-12-28"},
		{in: "Ship site by next week", title: "Ship site", due: "2026-12-28"},
		{in: "Ship site due next week", title: "Ship site", due: "2026-12-28"},
		{in: "next week", title: "", due: "2026-12-28"},
		{in: "Ship site this week", title: "Ship site", due: "2026-12-25"},
		{in: "Ship site by this week", title: "Ship site", due: "2026-12-25"},
		{in: "Close books end of week", title: "Close books", due: "2026-12-25"},
		{in: "Close books by end of week", title: "Close books", due: "2026-12-25"},
		{in: "Close books by the end of the week", title: "Close books", due: "2026-12-25"},
		{in: "Close books eow", title: "Close books", due: "2026-12-25"},
		{in: "Close books end of month", title: "Close books", due: "2026-12-31"},
		{in: "Close books by end of month", title: "Close books", due: "2026-12-31"},
		{in: "Close books by the end of the month", title: "Close books", due: "2026-12-31"},
		{in: "Launch next month", title: "Launch", due: "2027-01-01"},
		{in: "Launch by next month", title: "Launch", due: "2027-01-01"},
		{in: "Deploy this weekend", title: "Deploy", due: "2026-12-26"},
		{in: "Deploy by this weekend", title: "Deploy", due: "2026-12-26"},
		{in: "Pay rent on the 30th", title: "Pay rent", due: "2026-12-30"},
		{in: "Pay rent by the 30th", title: "Pay rent", due: "2026-12-30"},
		{in: "Pay rent due on the 30th", title: "Pay rent", due: "2026-12-30"},
		{in: "Pay rent on the 5th", title: "Pay rent", due: "2027-01-05"},
		{in: "Pay rent on the 23rd", title: "Pay rent", due: "2026-12-23"},
		{in: "Demo fri", title: "Demo", due: "2026-12-25"},
		{in: "Demo mon", title: "Demo", due: "2026-12-28"},
		{in: "Demo tue", title: "Demo", due: "2026-12-29"},
		{in: "Demo thu", title: "Demo", due: "2026-12-24"},
		{in: "Demo fri @mira p2", title: "Demo", due: "2026-12-25", people: "mira", priority: 2},
		{in: "Send report eod", title: "Send report", due: "2026-12-23"},
		{in: "Send report by EOD", title: "Send report", due: "2026-12-23"},

		// Time or part of day next to a date leaves the title along with the date.
		{in: "Demo friday 5pm", title: "Demo", due: "2026-12-25"},
		{in: "Demo fri 5pm", title: "Demo", due: "2026-12-25"},
		{in: "Demo friday at 5pm", title: "Demo", due: "2026-12-25"},
		{in: "Demo friday at 5:30 pm", title: "Demo", due: "2026-12-25"},
		{in: "Demo friday 17:00", title: "Demo", due: "2026-12-25"},
		{in: "Call tomorrow morning", title: "Call", due: "2026-12-24"},
		{in: "Call tomorrow evening", title: "Call", due: "2026-12-24"},
		{in: "Call tomorrow in the morning", title: "Call", due: "2026-12-24"},
		{in: "Call Mira at 3pm tomorrow", title: "Call Mira", due: "2026-12-24"},
		{in: "Call Mira at 5:30 pm tomorrow", title: "Call Mira", due: "2026-12-24"},
		{in: "Call Mira at 3pm on friday", title: "Call Mira", due: "2026-12-25"},
		{in: "Call Mira on the 30th at 3pm", title: "Call Mira", due: "2026-12-30"},
		{in: "Submit by 5pm tomorrow", title: "Submit", due: "2026-12-24"},
		{in: "Call Mira from 3pm to 5pm tomorrow", title: "Call Mira from 3pm to 5pm", due: "2026-12-24"},

		// "urgent" or "asap" as the last word sets priority 1; elsewhere stays in title.
		{in: "Fix login urgent", title: "Fix login", priority: 1},
		{in: "Fix login asap", title: "Fix login", priority: 1},
		{in: "Fix login ASAP!", title: "Fix login", priority: 1},
		{in: "Fix login asap @mira", title: "Fix login", priority: 1, people: "mira"},
		{in: "Fix login tomorrow urgent", title: "Fix login", due: "2026-12-24", priority: 1},
		{in: "Report next week urgent", title: "Report", due: "2026-12-28", priority: 1},
		{in: "fri asap", title: "", due: "2026-12-25", priority: 1},
		{in: "monday urgent", title: "", due: "2026-12-28", priority: 1},
		{in: "end of month urgent", title: "", due: "2026-12-31", priority: 1},
		{in: "this weekend asap", title: "", due: "2026-12-26", priority: 1},
		{in: "Fix bug urgent p2", title: "Fix bug urgent", priority: 2},

		// "for @name" leaves no dangling "for".
		{in: "Prepare deck for @mira", title: "Prepare deck", people: "mira"},
		{in: "Prepare deck for @mira #website p1", title: "Prepare deck", people: "mira", project: "website", priority: 1},
		{in: "Prepare deck for @mira @omar", title: "Prepare deck", people: "mira omar"},
		{in: "Prepare deck tomorrow for @mira", title: "Prepare deck", due: "2026-12-24", people: "mira"},
		{in: "Buy chairs for @name by friday", title: "Buy chairs", due: "2026-12-25", people: "name"},
		{in: "Account for @mira expenses", title: "Account for expenses", people: "mira"},

		// Ordinary titles that must not be changed (false positives).
		plain("Sun protection poster"),
		plain("Fix the next week view bug"),
		plain("Fix next week view bug"),
		plain("Prepare end of month report"),
		plain("End of week checklist"),
		plain("Plan this weekend trip"),
		plain("Review next month budget"),
		plain("Finish this week summary"),
		plain("Meet on the 2nd floor"),
		plain("Pass on the 3rd attempt"),
		plain("Win by the 4th quarter"),
		plain("Fix urgent bug in checkout"),
		plain("Reply asap to client email"),
		plain("Meet at 3pm in conference room"),
		plain("Call morning standup"),
		plain("Cut budget by 1/2"),
		plain("Reduce costs by 1/3"),
		plain("Mon ami cafe menu"),
		plain("Fri night lights poster"),
		plain("Thu Minh interview notes"),
		plain("Plan to wed in June"),
		plain("Look at the sun"),
		plain("Check the EOD"),
		plain("Demo wed"),
		plain("Exam sat"),
	}
	for _, tc := range cases {
		got := Parse(tc.in, wed)
		if got.Title != tc.title || got.Due != tc.due || got.Priority != tc.priority || got.Project != tc.project ||
			!slices.Equal(got.Assignees, strings.Fields(tc.people)) {
			t.Errorf("Parse(%q)\n got  %+v\n want title=%q due=%q priority=%d people=%q project=%q",
				tc.in, got, tc.title, tc.due, tc.priority, tc.people, tc.project)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"x by the 5th of jan 2027 p1 @a #b", "in 3 days", "may 5,", "due: on 05/01", "next", "5 of"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		q := Parse(s, now)
		if q.Due != "" {
			if _, err := time.Parse(time.DateOnly, q.Due); err != nil {
				t.Fatalf("bad date %q from %q", q.Due, s)
			}
		}
	})
}
