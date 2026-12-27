package home

// Start and "I'm stuck" on My day, and the weekly pick.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

const weekURL = "/week"

func (h *handler) start(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.onTask(w, r, u, func(id int64) error { return h.store.Start(r.Context(), u, id) })
}

func (h *handler) stuck(w http.ResponseWriter, r *http.Request, u *core.User) {
	h.onTask(w, r, u, func(id int64) error { return h.store.Stuck(r.Context(), u, id, r.PostFormValue("reason")) })
}

// onTask runs a change to the task in the address and goes back where it was.
func (h *handler) onTask(w http.ResponseWriter, r *http.Request, u *core.User, change func(int64) error) {
	id, ok := pathID(r)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	back := core.SafeNext(r.PostFormValue("next"))
	if err := change(id); err != nil {
		h.failed(w, r, u, back, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (h *handler) failed(w http.ResponseWriter, r *http.Request, u *core.User, back string, err error) {
	var in store.InputError
	switch {
	case errors.As(err, &in):
		h.redirect(w, r, back, "error", string(in))
	case errors.Is(err, store.ErrNotFound):
		h.app.NotFound(w, r, u)
	case errors.Is(err, store.ErrForbidden):
		h.app.Forbidden(w, r, u)
	default:
		h.app.ServerError(w, r, err)
	}
}

type weekPerson struct {
	ID            int64
	Name          string
	Tasks         []store.WeekTask
	Picked, Later int
	Suggested     bool // nothing saved: the ticks are a proposal
	Open, IsYou   bool
}

type weekData struct {
	Lead   bool
	People []weekPerson
}

// week shows a lead everyone's list, one person open at a time, and anyone else
// their own.
func (h *handler) weekPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	d := weekData{Lead: u.IsLead()}
	people, err := h.weekPeople(r.Context(), u)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	now := h.app.Now().In(h.app.IST)
	open, _ := strconv.ParseInt(r.URL.Query().Get("person"), 10, 64)
	if !slices.ContainsFunc(people, func(p core.User) bool { return p.ID == open }) {
		open = 0
	}
	for _, p := range people {
		tasks, suggested, err := h.store.WeekList(r.Context(), u, p.ID, now)
		if err != nil {
			h.app.ServerError(w, r, err)
			return
		}
		row := weekPerson{ID: p.ID, Name: p.Name, Tasks: tasks, Suggested: suggested, IsYou: p.ID == u.ID}
		for _, t := range tasks {
			if t.Picked || t.ByDate {
				row.Picked++
			} else {
				row.Later++
			}
		}
		if open == 0 && len(tasks) > 0 {
			open = p.ID
		}
		d.People = append(d.People, row)
	}
	for i := range d.People {
		d.People[i].Open = d.People[i].ID == open
	}
	h.views.Render(w, r, u, "week.html", core.Page{Title: "Weekly pick", Nav: "next", Data: d})
}

// weekPeople is whose weeks u picks.
func (h *handler) weekPeople(ctx context.Context, u *core.User) ([]core.User, error) {
	if !u.IsLead() {
		return []core.User{*u}, nil
	}
	people, err := h.store.ActiveUsers(ctx)
	if len(people) > core.PageSize {
		people = people[:core.PageSize]
	}
	return people, err
}

// saveWeek saves one person's ticks, and a lead goes on to the next person.
func (h *handler) saveWeek(w http.ResponseWriter, r *http.Request, u *core.User) {
	if err := r.ParseForm(); err != nil {
		h.app.BadRequest(w, r, u, "That form could not be read.")
		return
	}
	person, err := strconv.ParseInt(r.PostFormValue("person"), 10, 64)
	if err != nil || person <= 0 {
		h.app.NotFound(w, r, u)
		return
	}
	if err := h.store.SetPicks(r.Context(), u, person, formIDs(r.PostForm["shown"]), formIDs(r.PostForm["pick"])); err != nil {
		h.failed(w, r, u, weekURL, err)
		return
	}
	people, err := h.weekPeople(r.Context(), u)
	if err != nil {
		h.app.ServerError(w, r, err)
		return
	}
	next := person
	if i := slices.IndexFunc(people, func(p core.User) bool { return p.ID == person }); i >= 0 && i+1 < len(people) {
		next = people[i+1].ID
	}
	h.redirect(w, r, weekURL+"?person="+strconv.FormatInt(next, 10), "ok", "Week saved.")
}

func formIDs(raw []string) []int64 {
	var out []int64
	for _, s := range raw {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil && id > 0 {
			out = append(out, id)
		}
	}
	return out
}

// sinceLabel says when a task was started: the time today, else the day.
func sinceLabel(stamp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	t = t.In(now.Location())
	if core.Day(t) == core.Day(now) {
		return t.Format("15:04")
	}
	return core.FormatDate(core.Day(t), now)
}
