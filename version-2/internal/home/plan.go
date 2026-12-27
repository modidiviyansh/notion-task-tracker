package home

// A task with a date and open subtasks, shared out over the working days left.

import (
	"time"

	"updesk/internal/store"
)

type planDay struct {
	Label   string
	Minutes int // of the steps with an estimate
	Steps   []store.Step
	Fixes   bool // the last day is kept for fixes
}

type deadline struct {
	store.Dated
	DueLabel string
	Left     int // minutes
	Days     []planDay
}

// planDays spreads the open steps, in order and by their estimates, over the
// working days (Monday to Friday) from now to the due date. With two days or
// more the last is kept free for fixes. A step without an estimate weighs as
// much as the average one.
func planDays(steps []store.Step, due, now time.Time) []planDay {
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, due.Location())
	var days []planDay
	for ; !day.After(due) && len(days) < 8; day = day.AddDate(0, 0, 1) {
		if wd := day.Weekday(); wd != time.Saturday && wd != time.Sunday {
			days = append(days, planDay{Label: day.Format("Mon 2")})
		}
	}
	if len(days) == 0 {
		days = []planDay{{Label: due.Format("Mon 2")}}
	}
	work := len(days)
	if work > 1 {
		work--
		days[work].Fixes = true
	}

	total, estimated := 0, 0
	for _, s := range steps {
		if s.Minutes > 0 {
			total += s.Minutes
			estimated++
		}
	}
	average := 60
	if estimated > 0 {
		average = total / estimated
	}
	weight := func(s store.Step) int {
		if s.Minutes > 0 {
			return s.Minutes
		}
		return average
	}
	all := 0
	for _, s := range steps {
		all += weight(s)
	}
	before := 0
	for _, s := range steps {
		// The day that holds the middle of the step.
		i := min((2*before+weight(s))*work/(2*max(all, 1)), work-1)
		days[i].Steps = append(days[i].Steps, s)
		days[i].Minutes += s.Minutes
		before += weight(s)
	}
	return days
}
