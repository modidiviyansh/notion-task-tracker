package home

import (
	"context"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

type weekDay struct {
	Label   string
	Minutes int
	Height  int // percent of the tallest bar
	Today   bool
}

type dayData struct {
	Lanes             []store.TimeLane
	Open, Late, Today int // over every page

	Week       []weekDay
	Minutes    int
	Submission string // this week's timesheet: "", submitted, approved or rejected
	Away       []away
}

func (h *handler) myDay(ctx context.Context, u *core.User, now time.Time, page int) (d dayData, more bool, err error) {
	home, err := h.store.MyHome(ctx, u, now, page)
	if err != nil {
		return d, false, err
	}
	d.Lanes = home.Lanes
	d.Open = home.Open
	d.Late = home.Late
	d.Today = home.Today
	more = home.More
	if err = h.week(ctx, u, now, &d); err != nil {
		return d, false, err
	}
	d.Away, err = h.away(ctx, now)
	return d, more, err
}
