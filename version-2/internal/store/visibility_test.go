package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

var ctx = context.Background()

// Tuesday 22 December 2026, 10:00 in India.
var now = time.Date(2026, 12, 22, 4, 30, 0, 0, time.UTC)

type fixture struct {
	*coretest.Env
	t *testing.T
	s *Store
}

func setup(t *testing.T) *fixture {
	env := coretest.New(t)
	env.SetNow(now)
	return &fixture{env, t, New(env.App)}
}

func (f *fixture) create(u *core.User, n NewTask) int64 {
	f.t.Helper()
	// A main task cannot be created finished, so finish it afterwards.
	finish := n.Status == "done" && n.ParentID == 0
	if finish {
		n.Status = ""
	}
	id, err := f.s.Create(ctx, u, n)
	if err != nil {
		f.t.Fatalf("create %q: %v", n.Title, err)
	}
	if finish {
		f.Finish(id)
	}
	return id
}

func (f *fixture) get(u *core.User, id int64) Task {
	f.t.Helper()
	task, err := f.s.Get(ctx, u, id)
	if err != nil {
		f.t.Fatalf("get %d: %v", id, err)
	}
	return task
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.DB.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) list(u *core.User, filter Filter) []int64 {
	f.t.Helper()
	tasks, _, err := f.s.List(ctx, u, filter)
	if err != nil {
		f.t.Fatalf("list %+v: %v", filter, err)
	}
	return idsOf(tasks)
}

func idsOf(tasks []Task) []int64 {
	var ids []int64
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	return ids
}

func sorted(ids ...int64) []int64 {
	slices.Sort(ids)
	return ids
}

var allTabs = []Tab{"", TabAll, TabFocus, TabMine, TabUpcoming, TabSlipping, TabUnowned, TabShipped}

// Omar's parent task has one subtask for Mira and one for himself, and he has a
// private task. Mira must reach her subtask and nothing else, by any path.
func TestMemberCannotReachAnotherMembersWork(t *testing.T) {
	f := setup(t)
	omar, mira := f.Other, f.Member
	project := f.AddProject("Website")
	parent := f.create(omar, NewTask{Title: "zebra parent", Body: "quokka", ProjectID: project, DueDate: "2026-12-01", Priority: 1})
	mine := f.create(omar, NewTask{Title: "mira subtask", ParentID: parent, Assignees: []int64{mira.ID}})
	sibling := f.create(omar, NewTask{Title: "zebra sibling", Body: "quokka", ParentID: parent, DueDate: "2026-12-01", Priority: 1})
	private := f.create(omar, NewTask{Title: "zebra private", Body: "quokka", ProjectID: project, DueDate: "2026-12-01", Priority: 1})
	unowned := f.create(f.Admin, NewTask{Title: "zebra unowned", Assignees: []int64{}, DueDate: "2026-12-30"})
	shipped := f.create(omar, NewTask{Title: "zebra shipped", Status: "done", DueDate: "2026-12-30"})
	if _, err := f.s.AddComment(ctx, omar, private, "secret comment"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AddLink(ctx, private, "pr", "https://github.com/example/repo/pull/1", "secret"); err != nil {
		t.Fatal(err)
	}
	hidden := []int64{parent, sibling, private, unowned, shipped, 999999, 0, -1}
	before := map[int64]Task{}
	for _, id := range hidden[:5] {
		before[id] = f.get(f.Admin, id)
	}

	// Reading.
	for _, id := range hidden {
		if _, err := f.s.Get(ctx, mira, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%d) = %v", id, err)
		}
		if _, err := f.s.Subtasks(ctx, mira, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Subtasks(%d) = %v", id, err)
		}
		if _, _, err := f.s.Comments(ctx, mira, id, 1); !errors.Is(err, ErrNotFound) {
			t.Errorf("Comments(%d) = %v", id, err)
		}
		if _, err := f.s.Links(ctx, mira, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("Links(%d) = %v", id, err)
		}
		if ok, err := CanSee(ctx, f.RDB, mira, id); ok || err != nil {
			t.Errorf("CanSee(%d) = %v, %v", id, ok, err)
		}
	}
	refs, err := f.s.Refs(ctx, mira, append(hidden, mine))
	if err != nil || len(refs) != 1 || refs[0].ID != mine {
		t.Errorf("Refs = %+v, %v", refs, err)
	}

	// Lists, search, filters, calendar.
	filters := []Filter{
		{}, {Search: "zebra"}, {Search: "quokka"}, {Search: core.Key(private)}, {Search: " up-" + fmt.Sprint(parent) + " "},
		{ProjectID: project}, {AssigneeID: omar.ID}, {AssigneeID: f.Admin.ID},
		{DueFrom: "2026-01-01", DueTo: "2027-12-31"},
	}
	for _, filter := range filters {
		for _, tab := range allTabs {
			filter.Tab, filter.WithBody = tab, true
			for _, id := range f.list(mira, filter) {
				if id != mine {
					t.Errorf("list %+v shows task %d", filter, id)
				}
			}
		}
		columns, err := f.s.Board(ctx, mira, filter)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range columns {
			for _, task := range c.Tasks {
				if task.ID != mine {
					t.Errorf("board %+v shows task %d", filter, task.ID)
				}
			}
		}
		counts, err := f.s.Counts(ctx, mira, filter)
		if err != nil {
			t.Fatal(err)
		}
		if counts.Open > 1 || counts.Slipping+counts.Unowned+counts.Urgent+counts.ShippedThisWeek+counts.OnTime != 0 {
			t.Errorf("counts %+v = %+v", filter, counts)
		}
	}
	if got := f.list(mira, Filter{}); !slices.Equal(got, []int64{mine}) {
		t.Errorf("own work = %v", got)
	}

	// The subtask shows its parent's key and title, and no more.
	got := f.get(mira, mine)
	if got.ParentID != parent || got.ParentTitle != "zebra parent" || got.ParentVisible || got.Subtasks != 0 {
		t.Errorf("subtask = %+v", got)
	}

	// Writing.
	for _, id := range hidden {
		patches := []Patch{
			{}, {Title: new("taken")}, {Status: new("done")}, {Assignees: &[]int64{mira.ID}},
			{ParentID: new(mine)}, {ParentID: new(int64(0))}, {Priority: new(99)}, // not even a validation hint
		}
		for _, p := range patches {
			if err := f.s.Update(ctx, mira, id, p); !errors.Is(err, ErrNotFound) {
				t.Errorf("Update(%d, %+v) = %v", id, p, err)
			}
		}
		if err := f.s.SetStatus(ctx, mira, id, "done"); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetStatus(%d) = %v", id, err)
		}
		if _, err := f.s.AddComment(ctx, mira, id, "hello"); !errors.Is(err, ErrNotFound) {
			t.Errorf("AddComment(%d) = %v", id, err)
		}
		if err := f.s.Delete(ctx, mira, id); !errors.Is(err, ErrForbidden) {
			t.Errorf("Delete(%d) = %v", id, err)
		}
		if id > 0 {
			if _, err := f.s.Create(ctx, mira, NewTask{Title: "sneak", ParentID: id}); !errors.Is(err, ErrNotFound) {
				t.Errorf("Create under %d = %v", id, err)
			}
		}
	}
	if err := f.s.Delete(ctx, mira, mine); !errors.Is(err, ErrForbidden) {
		t.Errorf("member deleted own subtask: %v", err)
	}
	var bad InputError
	// She cannot pull the subtask away from a parent she cannot see...
	for _, to := range []int64{0, private} {
		if err := f.s.Update(ctx, mira, mine, Patch{ParentID: &to}); !errors.As(err, &bad) {
			t.Errorf("moved subtask to %d: %v", to, err)
		}
	}
	// ...nor hang her own task under something hidden, or under a subtask.
	own := f.create(mira, NewTask{Title: "mira top"})
	for _, to := range []int64{parent, private, sibling} {
		if err := f.s.Update(ctx, mira, own, Patch{ParentID: &to}); !errors.Is(err, ErrNotFound) {
			t.Errorf("moved under %d: %v", to, err)
		}
	}
	if err := f.s.Update(ctx, mira, own, Patch{ParentID: &mine}); !errors.As(err, &bad) {
		t.Errorf("two levels: %v", err)
	}
	if _, err := f.s.Create(ctx, mira, NewTask{Title: "deep", ParentID: mine}); !errors.As(err, &bad) {
		t.Errorf("two levels on create: %v", err)
	}
	// Saving the subtask with its parent unchanged is fine.
	if err := f.s.Update(ctx, mira, mine, Patch{ParentID: &parent, Title: new("mira subtask")}); err != nil {
		t.Errorf("unchanged parent: %v", err)
	}

	for id, was := range before {
		is := f.get(f.Admin, id)
		was.Subtasks, is.Subtasks = 0, 0
		if fmt.Sprint(was) != fmt.Sprint(is) {
			t.Errorf("task %d changed:\n%+v\n%+v", id, was, is)
		}
	}
}

func TestAccessFollowsAssignment(t *testing.T) {
	f := setup(t)
	omar, mira := f.Other, f.Member
	parent := f.create(omar, NewTask{Title: "parent"})
	sub := f.create(omar, NewTask{Title: "sub", ParentID: parent})

	if _, err := f.s.Get(ctx, mira, parent); !errors.Is(err, ErrNotFound) {
		t.Fatal("saw before being assigned")
	}
	if err := f.s.Update(ctx, omar, parent, Patch{Assignees: &[]int64{omar.ID, mira.ID}}); err != nil {
		t.Fatal(err)
	}
	// Assigned to the parent: the parent and every subtask.
	if got := f.get(mira, sub); !got.ParentVisible {
		t.Errorf("sub = %+v", got)
	}
	if subs, err := f.s.Subtasks(ctx, mira, parent); err != nil || len(subs) != 1 {
		t.Errorf("subtasks = %v, %v", subs, err)
	}
	if err := f.s.SetStatus(ctx, mira, sub, "doing"); err != nil {
		t.Error(err)
	}
	f.create(mira, NewTask{Title: "another", ParentID: parent})

	// Taking herself off removes the access at once, except to what she made.
	if err := f.s.Update(ctx, mira, parent, Patch{Assignees: &[]int64{omar.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Get(ctx, mira, parent); !errors.Is(err, ErrNotFound) {
		t.Error("still sees the parent")
	}
	if _, err := f.s.Get(ctx, mira, sub); !errors.Is(err, ErrNotFound) {
		t.Error("still sees the subtask")
	}
	if got := f.list(mira, Filter{}); len(got) != 1 {
		t.Errorf("list = %v", got)
	}
	// The creator of the parent sees what others add under it.
	if subs, err := f.s.Subtasks(ctx, omar, parent); err != nil || len(subs) != 2 {
		t.Errorf("creator's subtasks = %v, %v", subs, err)
	}
}

func TestNobodyInParticular(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "a task"})
	gone := *f.Member
	gone.Active = false
	for name, u := range map[string]*core.User{"nil": nil, "inactive": &gone} {
		if _, err := f.s.Get(ctx, u, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Get = %v", name, err)
		}
		if got := f.list(u, Filter{}); len(got) != 0 {
			t.Errorf("%s: list = %v", name, got)
		}
		if c, err := f.s.Counts(ctx, u, Filter{}); err != nil || c.Open != 0 {
			t.Errorf("%s: counts = %+v %v", name, c, err)
		}
		if _, err := f.s.Create(ctx, u, NewTask{Title: "x"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: Create = %v", name, err)
		}
		if err := f.s.Update(ctx, u, id, Patch{Title: new("x")}); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: Update = %v", name, err)
		}
		if _, err := f.s.AddComment(ctx, u, id, "x"); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: AddComment = %v", name, err)
		}
	}
	// Scheduled jobs read everything and write nothing.
	if got := f.list(System(), Filter{}); len(got) != 1 {
		t.Errorf("system list = %v", got)
	}
	if err := f.s.Delete(ctx, System(), id); !errors.Is(err, ErrForbidden) {
		t.Errorf("system delete = %v", err)
	}
	if _, err := f.s.Create(ctx, System(), NewTask{Title: "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("system create = %v", err)
	}
}

// Random ownership and parents, checked against the rule written out again in Go.
func TestVisibilityMatchesTheRule(t *testing.T) {
	f := setup(t)
	people := []*core.User{f.Member, f.Other, f.AddUser("Third Person", "third@example.com", core.RoleMember)}
	r := rand.New(rand.NewPCG(1, 2))
	type spec struct {
		creator, parent int64
		assignees       []int64
	}
	specs := map[int64]spec{}
	var tops []int64
	for i := range 120 {
		creator := people[r.IntN(len(people))]
		n := NewTask{Title: fmt.Sprintf("random %d", i), Assignees: []int64{}}
		for _, p := range people {
			if r.IntN(5) == 0 {
				n.Assignees = append(n.Assignees, p.ID)
			}
		}
		if len(tops) > 0 && r.IntN(2) == 0 {
			n.ParentID = tops[r.IntN(len(tops))]
		}
		// The admin makes it, then it is attributed, so any parent can be used.
		id := f.create(f.Admin, n)
		f.exec(`UPDATE tasks SET created_by = ? WHERE id = ?`, creator.ID, id)
		specs[id] = spec{creator.ID, n.ParentID, n.Assignees}
		if n.ParentID == 0 {
			tops = append(tops, id)
		}
	}
	owns := func(u int64, s spec) bool { return s.creator == u || slices.Contains(s.assignees, u) }
	for _, u := range people {
		var want []int64
		for id, s := range specs {
			if owns(u.ID, s) || s.parent != 0 && owns(u.ID, specs[s.parent]) {
				want = append(want, id)
			}
		}
		got := f.list(u, Filter{PerPage: 500, Search: "random"})
		if !slices.Equal(sorted(got...), sorted(want...)) {
			t.Errorf("%s sees %v, want %v", u.Name, got, want)
		}
		if len(want) == 0 || len(want) == len(specs) {
			t.Fatalf("the sample does not test anything: %d of %d", len(want), len(specs))
		}
		for id, s := range specs {
			ok, err := CanSee(ctx, f.RDB, u, id)
			if err != nil || ok != slices.Contains(want, id) {
				t.Errorf("CanSee(%s, %d) = %v, %v", u.Name, id, ok, err)
			}
			if ok && s.parent != 0 {
				if got := f.get(u, id); got.ParentVisible != slices.Contains(want, s.parent) {
					t.Errorf("%s: ParentVisible of %d = %v", u.Name, id, got.ParentVisible)
				}
			}
		}
	}
}

func TestHoursAreThePersonsOwn(t *testing.T) {
	f := setup(t)
	parent := f.create(f.Member, NewTask{Title: "parent", Assignees: []int64{f.Member.ID, f.Other.ID}})
	sub := f.create(f.Member, NewTask{Title: "sub", ParentID: parent})
	for _, e := range []struct {
		user, task int64
		minutes    int
	}{{f.Member.ID, parent, 30}, {f.Member.ID, sub, 45}, {f.Other.ID, parent, 60}, {f.Other.ID, sub, 100}} {
		f.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, created_at) VALUES (?,?,'2026-12-22',?,?)`,
			e.user, e.task, e.minutes, core.Stamp(now))
	}
	for _, c := range []struct {
		u           *core.User
		parent, sub int
	}{{f.Admin, 235, 145}, {f.Member, 75, 45}, {f.Other, 160, 100}} {
		if got := f.get(c.u, parent).Minutes; got != c.parent {
			t.Errorf("%s parent minutes = %d, want %d", c.u.Name, got, c.parent)
		}
		if got := f.get(c.u, sub).Minutes; got != c.sub {
			t.Errorf("%s sub minutes = %d, want %d", c.u.Name, got, c.sub)
		}
	}
	for _, id := range []int64{sub, parent} {
		if err := f.s.Delete(ctx, f.Admin, id); !errors.Is(err, ErrHasHours) {
			t.Errorf("delete %d with hours = %v", id, err)
		}
	}
}

func TestSearchInputCannotBreakTheQuery(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "Café budget review", Body: "numbers for the board"})
	f.create(f.Other, NewTask{Title: "budget secret"})
	for _, q := range []string{
		`"`, `""`, `"budget`, `budget"`, `*`, `^budget`, `-budget`, `budget AND`, `AND`, `OR NOT`, `NEAR(budget`, `title:budget`,
		`{title body}: x`, `(`, `)`, `a+b`, `'; DROP TABLE tasks; --`, "\x00", "bud\x00get", "\u0301\u0301", "\xff\xfe", `%`, `_`,
		strings.Repeat("budget ", 5000), strings.Repeat("x", 100_000), "UP-99999999999999999999",
	} {
		tasks, _, err := f.s.List(ctx, f.Member, Filter{Search: q})
		if err != nil {
			t.Errorf("search %.40q: %v", q, err)
		}
		for _, task := range tasks {
			if task.ID != id {
				t.Errorf("search %.40q shows %d", q, task.ID)
			}
		}
		if _, err := f.s.Board(ctx, f.Member, Filter{Search: q}); err != nil {
			t.Errorf("board %.40q: %v", q, err)
		}
		if _, err := f.s.Counts(ctx, f.Member, Filter{Search: q}); err != nil {
			t.Errorf("counts %.40q: %v", q, err)
		}
	}
	for _, q := range []string{"cafe", "budg", "board budget", core.Key(id), "up-1"} {
		if got := f.list(f.Member, Filter{Search: q}); !slices.Equal(got, []int64{id}) {
			t.Errorf("search %q = %v", q, got)
		}
	}
	if got := f.list(f.Member, Filter{Search: "!!!"}); len(got) != 0 {
		t.Errorf("punctuation matched %v", got)
	}
}
