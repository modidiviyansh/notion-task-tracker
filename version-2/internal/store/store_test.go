package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
)

func TestCreateDefaults(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "  Write\n the\x07 brief  "})
	got := f.get(f.Member, id)
	if got.Title != "Write the brief" || got.Status != "todo" || got.Priority != 0 || got.DueDate != "" ||
		got.Body != BodyTemplate || got.Source != "web" || got.Delivery != "No due date" ||
		!got.AssignedTo(f.Member.ID) || len(got.Assignees) != 1 || got.CreatorName != "Mira Member" || got.Key() != core.Key(id) {
		t.Errorf("got %+v", got)
	}
	if got := f.get(f.Member, f.create(f.Member, NewTask{Title: "nobody", Assignees: []int64{}})); len(got.Assignees) != 0 {
		t.Errorf("assignees = %v", got.Assignees)
	}
}

func TestValidation(t *testing.T) {
	f := setup(t)
	old := f.AddProject("Old")
	f.exec(`UPDATE projects SET archived = 1 WHERE id = ?`, old)
	gone := f.AddUser("Gone Person", "gone@example.com", core.RoleMember)
	f.exec(`UPDATE users SET active = 0 WHERE id = ?`, gone.ID)

	id := f.create(f.Member, NewTask{Title: "ok"})
	var bad InputError
	for name, n := range map[string]NewTask{
		"blank":    {Title: " \n "},
		"long":     {Title: strings.Repeat("x", 1001)},
		"body":     {Title: "x", Body: strings.Repeat("x", maxBody+1)},
		"status":   {Title: "x", Status: "someday"},
		"priority": {Title: "x", Priority: 5},
		"date":     {Title: "x", DueDate: "2026-02-30"},
		"short":    {Title: "x", DueDate: "2026-2-3"},
		"year":     {Title: "x", DueDate: "0001-01-01"},
		"source":   {Title: "x", Source: "import"},
		"project":  {Title: "x", ProjectID: 999},
		"archived": {Title: "x", ProjectID: old},
		"person":   {Title: "x", Assignees: []int64{999}},
		"inactive": {Title: "x", Assignees: []int64{gone.ID}},
	} {
		if _, err := f.s.Create(ctx, f.Member, n); !errors.As(err, &bad) {
			t.Errorf("create %s: %v", name, err)
		}
	}
	for name, p := range map[string]Patch{
		"blank": {Title: new("")}, "status": {Status: new("x")}, "priority": {Priority: new(-1)},
		"date": {DueDate: new("tomorrow")}, "project": {ProjectID: new(int64(999))},
		"archived": {ProjectID: &old}, "person": {Assignees: &[]int64{f.Member.ID, 999}},
		"inactive": {Assignees: &[]int64{gone.ID}}, "self": {ParentID: &id},
		// One bad field saves none of the others.
		"partial": {Title: new("changed"), Priority: new(9)},
	} {
		if err := f.s.Update(ctx, f.Member, id, p); !errors.As(err, &bad) {
			t.Errorf("update %s: %v", name, err)
		}
	}
	if got := f.get(f.Member, id); got.Title != "ok" || len(got.Assignees) != 1 {
		t.Errorf("changed by a refused patch: %+v", got)
	}
	if got := f.list(f.Admin, Filter{}); len(got) != 1 {
		t.Errorf("refused creates left tasks: %v", got)
	}
	for _, filter := range []Filter{{Tab: "nope"}, {Status: "nope"}, {DueFrom: "soon"}} {
		if _, _, err := f.s.List(ctx, f.Member, filter); !errors.As(err, &bad) {
			t.Errorf("list %+v: %v", filter, err)
		}
	}
	// Someone who has left stays on their old tasks through later edits.
	f.exec(`INSERT INTO task_assignees (task_id, user_id) VALUES (?,?)`, id, gone.ID)
	if err := f.s.Update(ctx, f.Member, id, Patch{Assignees: &[]int64{gone.ID, f.Other.ID}}); err != nil {
		t.Errorf("keeping a former colleague: %v", err)
	}
}

func TestPatchChangesOnlyWhatIsGiven(t *testing.T) {
	f := setup(t)
	project := f.AddProject("Website")
	id := f.create(f.Member, NewTask{Title: "a", Body: "body", Priority: 2, DueDate: "2026-12-30", ProjectID: project})
	f.SetNow(now.Add(time.Hour))
	if err := f.s.Update(ctx, f.Member, id, Patch{}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Update(ctx, f.Member, id, Patch{Title: new("a"), Priority: new(2), Assignees: &[]int64{f.Member.ID}}); err != nil {
		t.Fatal(err)
	}
	if got := f.get(f.Member, id); got.UpdatedAt != core.Stamp(now) {
		t.Errorf("a no-op touched updated_at: %s", got.UpdatedAt)
	}
	if err := f.s.Update(ctx, f.Admin, id, Patch{Title: new("renamed narwhal")}); err != nil {
		t.Fatal(err)
	}
	got := f.get(f.Member, id)
	if got.Body != "body" || got.Priority != 2 || got.DueDate != "2026-12-30" || got.ProjectSlug != "website" ||
		got.UpdatedBy != f.Admin.ID || got.UpdaterName != "Asha Admin" || got.UpdatedAt != core.Stamp(now.Add(time.Hour)) {
		t.Errorf("got %+v", got)
	}
	if ids := f.list(f.Member, Filter{Search: "narwhal"}); len(ids) != 1 {
		t.Errorf("search index not updated: %v", ids)
	}
	if err := f.s.Update(ctx, f.Member, id, Patch{DueDate: new(""), ProjectID: new(int64(0)), Priority: new(0)}); err != nil {
		t.Fatal(err)
	}
	if got := f.get(f.Member, id); got.DueDate != "" || got.ProjectID != 0 || got.Priority != 0 {
		t.Errorf("not cleared: %+v", got)
	}
}

func TestCompletedAt(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "a"})
	step := func(status string, at time.Time, want string) {
		t.Helper()
		f.SetNow(at)
		if err := f.s.SetStatus(ctx, f.Member, id, status); err != nil {
			t.Fatal(err)
		}
		if got := f.get(f.Member, id).CompletedAt; got != want {
			t.Errorf("after %s: completed_at = %q, want %q", status, got, want)
		}
	}
	f.LogHour(f.Member, id)
	later := now.Add(48 * time.Hour)
	step("done", now, core.Stamp(now))
	step("done", later, core.Stamp(now))
	step("archived", later, core.Stamp(now))
	step("done", later, core.Stamp(now))
	step("review", later, "")
	step("done", later, core.Stamp(later))
	step("backlog", later, "")
	step("archived", later, "")
	if got := f.get(f.Member, f.create(f.Member, NewTask{Title: "b", Status: "done"})); got.CompletedAt == "" {
		t.Error("created done without completed_at")
	}
}

func TestDelivery(t *testing.T) {
	const today = "2026-12-22"
	for _, c := range []struct {
		status, due, completed, label string
		overdue                       bool
		days                          int
	}{
		{"todo", "", "", "No due date", false, 0},
		{"done", "", "2026-12-22T05:00:00Z", "No due date", false, 0},
		{"todo", "2026-12-22", "", "On track", false, 0},
		{"doing", "2026-12-25", "", "On track", false, 0},
		{"backlog", "2026-12-21", "", "1 day overdue", true, 1},
		{"review", "2026-12-19", "", "3 days overdue", true, 3},
		{"done", "2026-12-20", "2026-12-20T05:00:00Z", "On time", false, 0},
		{"done", "2026-12-20", "2026-12-10T05:00:00Z", "On time", false, 0},
		// 20:00 UTC is already the next day in India.
		{"done", "2026-12-20", "2026-12-20T20:00:00Z", "1 day late", false, 1},
		{"done", "2026-12-20", "2026-12-22T05:00:00Z", "2 days late", false, 2},
		{"archived", "2026-12-20", "2026-12-22T05:00:00Z", "2 days late", false, 2},
		{"archived", "2026-12-20", "", "", false, 0},
	} {
		label, overdue, days := DeliveryOf(c.status, c.due, c.completed, today)
		if label != c.label || overdue != c.overdue || days != c.days {
			t.Errorf("DeliveryOf(%s,%s,%s) = %q %v %d, want %q %v %d",
				c.status, c.due, c.completed, label, overdue, days, c.label, c.overdue, c.days)
		}
	}
}

func TestSubtasksAndProgress(t *testing.T) {
	f := setup(t)
	project := f.AddProject("Website")
	parent := f.create(f.Member, NewTask{Title: "parent", ProjectID: project})
	a := f.create(f.Member, NewTask{Title: "a", ParentID: parent, Status: "done"})
	b := f.create(f.Member, NewTask{Title: "b", ParentID: parent})
	f.create(f.Member, NewTask{Title: "dropped", ParentID: parent, Status: "archived"})
	got := f.get(f.Member, parent)
	if got.Subtasks != 2 || got.SubtasksDone != 1 {
		t.Errorf("progress = %d/%d", got.SubtasksDone, got.Subtasks)
	}
	if sub := f.get(f.Member, a); sub.ProjectID != project || sub.ParentTitle != "parent" || !sub.ParentVisible {
		t.Errorf("sub = %+v", sub)
	}
	subs, err := f.s.Subtasks(ctx, f.Member, parent)
	if err != nil || len(subs) != 3 || subs[0].ID != a || subs[1].ID != b {
		t.Errorf("subtasks = %v %v", idsOf(subs), err)
	}

	// One level: a parent cannot become a subtask; detach and re-attach work.
	other := f.create(f.Member, NewTask{Title: "other"})
	var bad InputError
	if err := f.s.Update(ctx, f.Member, parent, Patch{ParentID: &other}); !errors.As(err, &bad) {
		t.Errorf("parent became a subtask: %v", err)
	}
	for _, to := range []int64{0, other} {
		if err := f.s.Update(ctx, f.Member, b, Patch{ParentID: &to}); err != nil {
			t.Fatal(err)
		}
		if got := f.get(f.Member, b).ParentID; got != to {
			t.Errorf("parent = %d, want %d", got, to)
		}
	}

	// Deleting takes the subtasks, and the search index stays right.
	if err := f.s.Delete(ctx, f.Admin, parent); err != nil {
		t.Fatal(err)
	}
	if got := f.list(f.Admin, Filter{}); !slices.Equal(sorted(got...), sorted(b, other)) {
		t.Errorf("left = %v", got)
	}
	f.exec(`INSERT INTO tasks_fts(tasks_fts, rank) VALUES ('integrity-check', 1)`)
	if err := f.s.Delete(ctx, f.Admin, parent); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestTabsAndOrder(t *testing.T) {
	f := setup(t)
	mk := func(title string, priority int, due, status string, who []int64) int64 {
		return f.create(f.Admin, NewTask{Title: title, Priority: priority, DueDate: due, Status: status, Assignees: who})
	}
	me := []int64{f.Admin.ID}
	late := mk("late", 3, "2026-12-01", "todo", me)
	urgent := mk("urgent", 1, "", "backlog", []int64{f.Member.ID})
	urgentSoon := mk("urgent soon", 1, "2026-12-30", "doing", me)
	plain := mk("plain", 0, "2026-12-22", "todo", []int64{})
	done := mk("done", 1, "2026-12-10", "done", me)
	dropped := mk("dropped", 1, "2026-12-10", "archived", me)

	for _, c := range []struct {
		filter Filter
		want   []int64
	}{
		{Filter{Tab: TabFocus}, []int64{urgentSoon, urgent, late, plain}},
		{Filter{Tab: TabMine}, []int64{urgentSoon, late}},
		{Filter{Tab: TabUpcoming}, []int64{plain, urgentSoon}},
		{Filter{Tab: TabUpcoming, DueFrom: "2026-12-01", DueTo: "2026-12-22"}, []int64{late, done, plain}},
		{Filter{Tab: TabSlipping}, []int64{late}},
		{Filter{Tab: TabUnowned}, []int64{plain}},
		{Filter{Tab: TabShipped}, []int64{done}},
		{Filter{}, []int64{dropped, done, plain, urgentSoon, urgent, late}},
		{Filter{AssigneeID: f.Member.ID}, []int64{urgent}},
		{Filter{Status: "doing"}, []int64{urgentSoon}},
	} {
		if got := f.list(f.Admin, c.filter); !slices.Equal(got, c.want) {
			t.Errorf("%+v = %v, want %v", c.filter, got, c.want)
		}
	}

	c, err := f.s.Counts(ctx, f.Admin, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := Counts{Open: 4, Slipping: 1, Unowned: 1, Urgent: 2, DueToday: 1, ShippedThisWeek: 1,
		ByPriority: [5]int{1, 2, 0, 1, 0}, Late: 1}
	if c != want {
		t.Errorf("counts = %+v, want %+v", c, want)
	}
}

func TestBoard(t *testing.T) {
	f := setup(t)
	f.SetNow(now.AddDate(0, 0, -20))
	f.create(f.Member, NewTask{Title: "long ago", Status: "done"})
	f.SetNow(now)
	recent := f.create(f.Member, NewTask{Title: "recent", Status: "done"})
	doing := f.create(f.Member, NewTask{Title: "doing", Status: "doing"})
	f.create(f.Member, NewTask{Title: "dropped", Status: "archived"})
	for i := range 3 {
		f.create(f.Member, NewTask{Title: fmt.Sprint("todo ", i)})
	}
	columns, err := f.s.Board(ctx, f.Member, Filter{PerPage: 2})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range columns {
		order = append(order, c.Status)
	}
	if !slices.Equal(order, []string{"backlog", "todo", "doing", "review", "done"}) {
		t.Fatalf("columns = %v", order)
	}
	if len(columns[1].Tasks) != 2 || !columns[1].More || columns[2].More ||
		!slices.Equal(idsOf(columns[2].Tasks), []int64{doing}) || !slices.Equal(idsOf(columns[4].Tasks), []int64{recent}) {
		t.Errorf("board = %+v", columns)
	}
}

func TestPagination(t *testing.T) {
	f := setup(t)
	for i := range core.PageSize + 3 {
		f.create(f.Member, NewTask{Title: fmt.Sprint("task ", i)})
	}
	first, more, err := f.s.List(ctx, f.Member, Filter{Tab: TabFocus})
	if err != nil || len(first) != core.PageSize || !more {
		t.Fatalf("page 1: %d %v %v", len(first), more, err)
	}
	second, more, err := f.s.List(ctx, f.Member, Filter{Tab: TabFocus, Page: 2})
	if err != nil || len(second) != 3 || more || second[0].ID <= first[len(first)-1].ID {
		t.Errorf("page 2: %v %v %v", idsOf(second), more, err)
	}
	if first[0].Body != "" {
		t.Error("lists must not load bodies unasked")
	}
}

func TestCommentsAndLinks(t *testing.T) {
	f := setup(t)
	id := f.create(f.Member, NewTask{Title: "a"})
	f.SetNow(now.Add(time.Hour))
	var bad InputError
	if _, err := f.s.AddComment(ctx, f.Member, id, " \r\n "); !errors.As(err, &bad) {
		t.Errorf("blank comment: %v", err)
	}
	for i := range core.PageSize + 1 {
		if _, err := f.s.AddComment(ctx, f.Admin, id, fmt.Sprint("c", i)); err != nil {
			t.Fatal(err)
		}
	}
	page, older, err := f.s.Comments(ctx, f.Member, id, 1)
	if err != nil || !older || len(page) != core.PageSize || page[0].Body != "c1" || page[len(page)-1].Body != "c50" ||
		page[0].Author != "Asha Admin" {
		t.Errorf("page 1: %d %v %v", len(page), older, err)
	}
	page, older, err = f.s.Comments(ctx, f.Member, id, 2)
	if err != nil || older || len(page) != 1 || page[0].Body != "c0" {
		t.Errorf("page 2: %v %v %v", page, older, err)
	}
	if got := f.get(f.Member, id); got.UpdatedBy != f.Admin.ID || got.UpdatedAt != core.Stamp(now.Add(time.Hour)) {
		t.Errorf("a comment did not touch the task: %+v", got)
	}

	url := "https://github.com/example/repo/pull/7"
	for i, want := range []bool{true, false} {
		added, err := f.s.AddLink(ctx, id, "pr", url, "Fix it")
		if err != nil || added != want {
			t.Errorf("AddLink #%d = %v %v", i, added, err)
		}
	}
	if links, err := f.s.Links(ctx, f.Member, id); err != nil || len(links) != 1 || links[0].URL != url {
		t.Errorf("links = %v %v", links, err)
	}
	if _, err := f.s.AddLink(ctx, 999, "pr", url, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown task: %v", err)
	}
	for _, link := range []string{
		"http://github.com/x", "https://github.com.example.com/x", "https://example.com/https://github.com/",
		"https://user@github.com/x", "javascript:alert(1)", "",
	} {
		if _, err := f.s.AddLink(ctx, id, "pr", link, ""); !errors.As(err, &bad) {
			t.Errorf("link %q: %v", link, err)
		}
	}
}

func TestDedupe(t *testing.T) {
	f := setup(t)
	n := NewTask{Title: "Same thing", Source: "claude", DedupeWithin: time.Minute}
	first := f.create(f.Member, n)
	f.SetNow(now.Add(30 * time.Second))
	if again := f.create(f.Member, n); again != first {
		t.Errorf("duplicate made: %d and %d", first, again)
	}
	if theirs := f.create(f.Other, n); theirs == first {
		t.Error("another person was given my task")
	}
	sub := n
	sub.ParentID = first
	if id := f.create(f.Member, sub); id == first {
		t.Error("a subtask was taken for its parent")
	}
	f.SetNow(now.Add(2 * time.Minute))
	if later := f.create(f.Member, n); later == first {
		t.Error("still deduplicated after a minute")
	}
}

func TestPeople(t *testing.T) {
	f := setup(t)
	f.AddUser("Mira Second", "mira2@example.com", core.RoleMember)
	zed := f.AddUser("Zed Émile", "zed@example.com", core.RoleMember)
	for name, want := range map[string]int64{
		"mira.member": f.Member.ID, "Mira Member": f.Member.ID, "OMAR": f.Other.ID, "om": f.Other.ID,
		"zedémile": zed.ID, "miras": 0,
	} {
		u, err := f.s.UserByName(ctx, name)
		if want == 0 {
			want = u.ID // unique prefix of "Mira Second"
		}
		if err != nil || u.ID != want {
			t.Errorf("UserByName(%q) = %+v %v", name, u, err)
		}
	}
	var bad InputError
	if _, err := f.s.UserByName(ctx, "mira"); !errors.As(err, &bad) {
		t.Errorf("ambiguous name: %v", err)
	}
	f.exec(`UPDATE users SET active = 0 WHERE id = ?`, zed.ID)
	for _, name := range []string{"zed", "nobody", "", "..."} {
		if _, err := f.s.UserByName(ctx, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("UserByName(%q): %v", name, err)
		}
	}
	if u, err := f.s.UserByID(ctx, zed.ID); err != nil || u.Active {
		t.Errorf("UserByID = %+v %v", u, err)
	}
	if users, err := f.s.ActiveUsers(ctx); err != nil || len(users) != 4 {
		t.Errorf("active = %v %v", users, err)
	}
}

func TestProjects(t *testing.T) {
	f := setup(t)
	site, old := f.AddProject("School Site"), f.AddProject("Annual Day")
	f.exec(`UPDATE projects SET archived = 1 WHERE id = ?`, old)
	for _, typed := range []string{"school-site", "School Site", "SCHOOL-SITE"} {
		if got, err := f.s.ProjectBySlug(ctx, typed); err != nil || got.ID != site {
			t.Errorf("slug %q: %+v %v", typed, got, err)
		}
	}
	if _, err := f.s.ProjectBySlug(ctx, "nowhere"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing slug: %v", err)
	}
	open, err1 := f.s.Projects(ctx, false)
	all, err2 := f.s.Projects(ctx, true)
	if err1 != nil || err2 != nil || len(open) != 1 || open[0].ID != site || len(all) != 2 || all[1].ID != old || !all[1].Archived {
		t.Errorf("open=%v all=%v", open, all)
	}
}

func TestImport(t *testing.T) {
	f := setup(t)
	rows := []ImportTask{
		{ExternalID: "n2", ParentExternalID: "n1", Title: "child", Assignees: []int64{f.Member.ID}},
		{ExternalID: "n1", Title: "parent", Status: "done", DueDate: "2026-12-01", CompletedAt: "2026-12-01", Priority: 1},
		{ExternalID: "n3", ParentExternalID: "n2", Title: "grandchild"},
		{ExternalID: "n4", ParentExternalID: "missing", Title: "orphan"},
	}
	if _, err := f.s.Import(ctx, f.Member, rows, true); !errors.Is(err, ErrForbidden) {
		t.Errorf("member imported: %v", err)
	}
	preview, err := f.s.Import(ctx, f.Admin, rows, false)
	if err != nil || preview.Created != 4 || len(f.list(f.Admin, Filter{})) != 0 {
		t.Fatalf("preview = %+v %v", preview, err)
	}
	check := func(created, updated int) {
		t.Helper()
		res, err := f.s.Import(ctx, f.Admin, rows, true)
		if err != nil || res.Created != created || res.Updated != updated || !slices.Equal(res.Unlinked, []string{"n3", "n4"}) {
			t.Fatalf("import = %+v %v", res, err)
		}
	}
	check(4, 0)
	rows[0].Title = "child renamed"
	check(0, 4)
	all, _, err := f.s.List(ctx, f.Admin, Filter{WithBody: true})
	if err != nil || len(all) != 4 {
		t.Fatalf("%d tasks %v", len(all), err)
	}
	byExternal := map[string]Task{}
	for _, task := range all {
		byExternal[task.ExternalID] = task
	}
	p, c := byExternal["n1"], byExternal["n2"]
	if p.Delivery != "On time" || p.Source != "import" || p.Body != "" || c.ParentID != p.ID || c.Title != "child renamed" ||
		!c.AssignedTo(f.Member.ID) || byExternal["n3"].ParentID != 0 {
		t.Errorf("p=%+v c=%+v", p, c)
	}

	var bad InputError
	for _, broken := range [][]ImportTask{
		{{ExternalID: "ok", Title: "fine"}, {ExternalID: "x", Title: ""}},
		{{ExternalID: "", Title: "no id"}},
		{{ExternalID: "d", Title: "one"}, {ExternalID: "d", Title: "two"}},
	} {
		if _, err := f.s.Import(ctx, f.Admin, broken, true); !errors.As(err, &bad) {
			t.Errorf("%+v: %v", broken, err)
		}
	}
	if got := f.list(f.Admin, Filter{}); len(got) != 4 {
		t.Errorf("a failed import left something behind: %v", got)
	}
}

func TestCreateManyAndIfStillFields(t *testing.T) {
	f := setup(t)
	parent := f.create(f.Member, NewTask{Title: "Parent"})
	ids, err := f.s.CreateMany(ctx, f.Member, []NewTask{
		{Title: "First", ParentID: parent},
		{Title: "Second", ParentID: parent},
	})
	if err != nil || len(ids) != 2 {
		t.Fatalf("CreateMany = %v %v", ids, err)
	}
	subs, err := f.s.Subtasks(ctx, f.Member, parent)
	if err != nil || len(subs) != 2 {
		t.Fatalf("subtasks = %v %v", subs, err)
	}

	// Failure in any item rolls back the entire batch.
	var bad InputError
	if _, err := f.s.CreateMany(ctx, f.Member, []NewTask{
		{Title: "Third", ParentID: parent},
		{Title: "Fourth", ParentID: parent, Assignees: []int64{999}},
	}); !errors.As(err, &bad) {
		t.Fatalf("expected InputError, got %v", err)
	}
	if subs, _ := f.s.Subtasks(ctx, f.Member, parent); len(subs) != 2 {
		t.Errorf("partial batch saved: %d", len(subs))
	}

	// IfStill guards Title, Body, ProjectID and Assignees.
	p1 := f.AddProject("One")
	if err := f.s.Update(ctx, f.Member, parent, Patch{
		Title: new("Parent 2"), Body: new("New body"), ProjectID: &p1, Assignees: &[]int64{f.Member.ID, f.Other.ID},
	}); err != nil {
		t.Fatal(err)
	}
	for name, still := range map[string]Patch{
		"title":     {Title: new("Stale")},
		"body":      {Body: new("Stale")},
		"project":   {ProjectID: new(int64(0))},
		"assignees": {Assignees: &[]int64{f.Member.ID}},
	} {
		err := f.s.Update(ctx, f.Member, parent, Patch{Title: new("Reverted"), IfStill: &still})
		if !errors.Is(err, ErrChanged) {
			t.Errorf("%s IfStill: got %v, want ErrChanged", name, err)
		}
	}
	if err := f.s.Update(ctx, f.Member, parent, Patch{
		Title: new("Parent"),
		IfStill: &Patch{
			Title: new("Parent 2"), Body: new("New body"), ProjectID: &p1,
			Assignees: &[]int64{f.Other.ID, f.Member.ID},
		},
	}); err != nil {
		t.Errorf("matching IfStill failed: %v", err)
	}
}
