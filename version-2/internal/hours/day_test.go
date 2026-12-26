package hours_test

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"

	"updesk/internal/core"
	"updesk/internal/store"
)

// lastID is the newest row of a table, as a diary key.
func (e env) lastID(table string) string {
	e.t.Helper()
	return strconv.Itoa(e.count(`SELECT max(id) FROM ` + table))
}

func TestDiaryListsWhatIsAlreadyKnown(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	picked := e.task("Picked task", 0, e.Member)
	if err := s.SetToday(ctx, e.Member, picked, true); err != nil {
		t.Fatal(err)
	}
	doing := e.task("My doing task", 0, e.Member)
	e.status(e.Member, doing, "doing")
	finished := e.task("Finished today", 0, e.Member)
	e.Finish(finished)
	old := e.task("Finished last week", 0, e.Member)
	e.exec(`UPDATE tasks SET status = 'done', completed_at = '2026-01-07T06:00:00Z' WHERE id = ?`, old)
	loggedYesterday := e.task("Logged yesterday only", 0, e.Member)
	e.log(e.Member, loggedYesterday, yesterday, "2", "prev")
	e.task("Plain todo task", 0, e.Member)
	omar := e.task("Omar doing", 0, e.Other)
	e.status(e.Other, omar, "doing")

	f := e.diary(e.Member, today)
	want := []string{"s" + num(picked), "s" + num(doing), "s" + num(finished)}
	if strings.Join(f["row"], " ") != strings.Join(want, " ") {
		t.Errorf("rows %v, want %v", f["row"], want)
	}
	if y := e.diary(e.Member, yesterday); y.Get("note_t"+e.lastID("time_entries")) != "prev" {
		t.Errorf("yesterday lacks its entry: %v", y)
	}
	// Leads see only their own on their diary.
	for _, u := range []*core.User{e.Admin, e.AddManager("Tara Lead", "tara@example.com")} {
		if rows := e.diary(u, today)["row"]; len(rows) != 0 {
			t.Errorf("%s diary has rows %v", u.Name, rows)
		}
	}
	// A form that leaves a saved row's boxes out does not remove it.
	entry := "t" + e.lastID("time_entries")
	e.post(e.Member, "/hours/day", url.Values{"day": {yesterday}, "row": {entry},
		"was_hours_" + entry: {"2"}, "was_note_" + entry: {"prev"}}, "ok")
	// A blank save writes nothing.
	e.post(e.Member, "/hours/day", f, "ok")
	if got := e.minutes(e.Member); got != 120 {
		t.Fatalf("minutes = %d", got)
	}
	// The picker offers only your own tasks, or the one asked for.
	body := e.page(e.Member, "/hours?task="+num(omar))
	if strings.Contains(body, "Omar doing") {
		t.Error("?task= reveals a hidden task")
	}
	if !strings.Contains(e.page(e.Member, "/hours?task="+num(old)), `value="`+num(old)+`" selected`) {
		t.Error("the task asked for is not preselected")
	}
}

func TestDiarySubtasksGroupedUnderParents(t *testing.T) {
	e := setup(t)
	p1 := e.task("Parent one", 0, e.Member)
	p2 := e.task("Parent two", 0, e.Member)
	c2 := e.task("Child doing", p2, e.Member)
	p3 := e.task("Hidden parent", 0, e.Other)
	c3 := e.task("Member child", p3, e.Member)
	for _, id := range []int64{p1, c2, c3} {
		e.status(e.Admin, id, "doing")
	}
	body := e.page(e.Member, "/hours")
	for _, want := range []string{`href="/tasks/` + num(p2) + `"`, "Parent two", "Hidden parent", `name="hours_s` + num(c3) + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, unwanted := range []string{`name="hours_s` + num(p2) + `"`, `href="/tasks/` + num(p3) + `"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page should not have %q", unwanted)
		}
	}
	if strings.Index(body, "Parent two") > strings.Index(body, "Child doing") {
		t.Error("the parent does not come first")
	}
}

// One form: rows of every kind, added without losing what is typed, saved and
// submitted together.
func TestDiaryOneFormAddSaveSubmit(t *testing.T) {
	e := setup(t)
	project := e.AddProject("Website")
	mine := e.task("Build page", 0, e.Member)
	e.status(e.Member, mine, "doing")
	extra := e.task("Second task", 0, e.Member)
	m, x := "s"+num(mine), "s"+num(extra)

	f := e.diary(e.Member, today)
	f.Set("hours_"+m, "2:30")
	f.Set("note_"+m, "built the header")
	f.Set("blockers", "need the logo")

	f, _ = e.press(e.Member, f, "add", "standup")
	if f.Get("hours_n1") != "0:15" || f.Get("note_n1") != "Daily standup" || f.Get("kind_n1") != "standup" {
		t.Fatalf("standup in one click: %v", f)
	}
	f, _ = e.press(e.Member, f, "add", "meeting")
	f.Set("hours_n2", "1h 15m")
	f.Set("note_n2", "planning <b>\"next\"</b>")
	f.Set("project_n2", num(project))
	f, _ = e.press(e.Member, f, "add", "other")
	f.Set("add_task", num(extra))
	f, _ = e.press(e.Member, f, "add", "task")
	f.Set("add_task", num(extra))
	f, body := e.press(e.Member, f, "add", "task")
	if !strings.Contains(body, "already listed") || len(f["row"]) != 5 {
		t.Fatalf("adding a task twice: rows %v", f["row"])
	}
	for key, want := range map[string]string{
		"hours_" + m: "2:30", "note_" + m: "built the header", "blockers": "need the logo",
		"note_n2": "planning <b>\"next\"</b>", "project_n2": num(project), "kind_n3": "other", "hours_" + x: "",
	} {
		if got := f.Get(key); got != want {
			t.Errorf("after adding rows, %s = %q, want %q", key, got, want)
		}
	}
	if e.minutes(e.Member) != 0 || e.count(`SELECT count(*) FROM diary_days`) != 0 {
		t.Fatal("adding a row saved something")
	}
	if !strings.Contains(body, "data-unsaved") {
		t.Error("the form does not say it is unsaved")
	}
	// Taking an unsaved row out again keeps the rest.
	f.Set("hours_"+x, "1")
	f, _ = e.press(e.Member, f, "remove", "n3")
	if len(f["row"]) != 4 || f.Get("hours_"+x) != "1" || f.Get("note_n2") == "" {
		t.Fatalf("after removing a new row: %v", f)
	}

	// The note is required on every new row, and a refusal saves nothing.
	f.Set("do", "submit")
	shows(t, e.Post(e.Member, "/hours/day", f), core.Key(extra)+": Say what you did.",
		`value="2:30"`, "need the logo", `value="1h 15m"`)
	f.Set("note_"+x, "tested it")
	f.Set("hours_"+x, "")
	shows(t, e.Post(e.Member, "/hours/day", f), "Enter hours for "+core.Key(extra), `value="tested it"`)
	f.Set("hours_"+x, "1")
	f.Set("note_n2", "")
	shows(t, e.Post(e.Member, "/hours/day", f), "Meeting: Say what you did.")
	f.Set("note_n2", "planning")
	f.Set("project_n2", "999")
	shows(t, e.Post(e.Member, "/hours/day", f), "Choose a project")
	f.Set("project_n2", num(project))
	if e.minutes(e.Member) != 0 || e.count(`SELECT count(*) FROM diary_days`) != 0 {
		t.Fatal("a refused submit saved something")
	}

	res := e.Post(e.Member, "/hours/day", f)
	kind, msg := flash(t, res)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/hours?day="+today || kind != "ok" || !strings.Contains(msg, "5h") {
		t.Fatalf("submit: %d %q %q %q", res.Code, res.Header().Get("Location"), kind, msg)
	}
	if got := e.minutes(e.Member); got != 150+15+75+60 {
		t.Fatalf("minutes = %d", got)
	}
	if e.dayStatus(e.Member, today) != store.DaySubmitted || e.str(`SELECT blockers FROM diary_days`) != "need the logo" {
		t.Fatal("submit did not lock the day with its blockers")
	}
	if got := e.str(`SELECT group_concat(kind || ':' || COALESCE(project_id, 0), ' ') FROM (SELECT * FROM other_time ORDER BY id)`); got != "standup:0 meeting:"+num(project) {
		t.Errorf("other time = %q", got)
	}
	// Done is written from the entries.
	body = e.page(e.Member, "/hours")
	for _, want := range []string{"built the header", "tested it", "Daily standup", "planning", "Website", "need the logo"} {
		if !strings.Contains(body, want) {
			t.Errorf("the submitted day lacks %q", want)
		}
	}
}

func TestDiaryEditsAndStalePages(t *testing.T) {
	e := setup(t)
	task := e.task("Task one", 0, e.Member)
	e.log(e.Member, task, today, "1", "one")
	a := "t" + e.lastID("time_entries")
	e.log(e.Member, task, today, "2", "two")
	b := "t" + e.lastID("time_entries")
	f, _ := e.press(e.Member, e.diary(e.Member, today), "add", "meeting")
	f.Set("hours_n1", "1")
	f.Set("note_n1", "sync")
	e.post(e.Member, "/hours/day", f, "ok")
	m := "o" + e.lastID("other_time")

	page := e.diary(e.Member, today) // left open
	// Changed elsewhere meanwhile.
	e.exec(`UPDATE time_entries SET minutes = 240, note = 'newer' WHERE 't' || id = ?`, a)

	// An untouched row is not written back over the newer one.
	page.Set("hours_"+b, "2:30")
	page.Set("hours_"+m, "0:30")
	page.Set("note_"+m, "short sync")
	f, _ = e.press(e.Member, page, "add", "standup")
	if f.Get("hours_"+a) != "4" || f.Get("hours_"+b) != "2:30" || f.Get("was_hours_"+b) != "2" {
		t.Fatalf("after a re-render: %v", f)
	}
	e.post(e.Member, "/hours/day", page, "ok")
	got := e.str(`SELECT group_concat(minutes || ' ' || note, ', ') FROM (SELECT * FROM all_time ORDER BY kind DESC, id)`)
	if got != "240 newer, 150 two, 30 short sync" {
		t.Fatalf("entries = %q", got)
	}
	// A touched row that changed elsewhere is refused.
	page.Set("hours_"+a, "3")
	shows(t, e.Post(e.Member, "/hours/day", page), "changed since you opened this page")
	page.Set("hours_"+a, "1")
	page.Set("hours_"+m, "3")
	shows(t, e.Post(e.Member, "/hours/day", page), "changed since you opened this page")

	// Clearing the hours removes the row; emptying the note is refused.
	f = e.diary(e.Member, today)
	f.Set("note_"+b, "")
	shows(t, e.Post(e.Member, "/hours/day", f), "Say what you did.")
	f = e.diary(e.Member, today)
	f.Set("hours_"+a, "")
	f.Set("hours_"+m, "")
	e.post(e.Member, "/hours/day", f, "ok")
	if got := e.minutes(e.Member); got != 150 {
		t.Fatalf("minutes = %d", got)
	}

	// A second entry from an old page for a task already logged is refused.
	other := e.task("Task two", 0, e.Member)
	e.status(e.Member, other, "doing")
	f = e.diary(e.Member, today)
	e.log(e.Member, other, today, "1", "from the task page")
	key := "s" + num(other)
	f.Set("hours_"+key, "1")
	f.Set("note_"+key, "again")
	shows(t, e.Post(e.Member, "/hours/day", f), "already logged on that day")

	// Over 24 hours in one save rolls back.
	f = e.diary(e.Member, today)
	f.Set("hours_"+b, "23:30")
	shows(t, e.Post(e.Member, "/hours/day", f), "24 hours", `value="23:30"`)

	// An entry cannot be moved between days.
	wrong := url.Values{"day": {yesterday}, "remove": {b}}
	if res := e.Post(e.Member, "/hours/day", wrong); res.Code != http.StatusNotFound {
		t.Errorf("cross-day removal: %d", res.Code)
	}
	wrong = url.Values{"day": {yesterday}, "row": {b}, "hours_" + b: {"4"}, "note_" + b: {"x"}}
	if res := e.Post(e.Member, "/hours/day", wrong); res.Code != http.StatusNotFound {
		t.Errorf("cross-day edit: %d", res.Code)
	}
	// Bad and future days.
	e.post(e.Member, "/hours/day", url.Values{"day": {"nonsense"}}, "error")
	e.post(e.Member, "/hours/day", url.Values{"day": {"2026-01-15"}, "do": {"submit"}}, "error")
	if fut := e.page(e.Member, "/hours?day=2026-01-22"); !strings.Contains(fut, "not happened yet") || strings.Contains(fut, `action="/hours/day`) {
		t.Error("a future day allows edits")
	}
	if res := e.Get(e.Member, "/hours/day?day="+yesterday); res.Code != http.StatusOK {
		t.Errorf("a reload of the form's address: %d", res.Code)
	}
}

func TestDiaryKeepsTheProofOfAFinishedTask(t *testing.T) {
	e := setup(t)
	task := e.task("Proven", 0, e.Member)
	sub := e.task("Step", task, e.Member)
	e.log(e.Member, sub, today, "1", "did the step")
	key := "t" + e.lastID("time_entries")
	e.status(e.Member, task, "done")

	remove := url.Values{"day": {today}, "remove": {key}}
	shows(t, e.Post(e.Member, "/hours/day", remove), core.Key(task)+" is finished and this is its only time")
	f := e.diary(e.Member, today)
	f.Set("hours_"+key, "")
	f.Set("blockers", "not saved either")
	shows(t, e.Post(e.Member, "/hours/day", f), "this is its only time", "not saved either")
	if e.minutes(e.Member) != 60 || e.count(`SELECT count(*) FROM diary_days`) != 0 {
		t.Fatal("the only entry of a finished task went")
	}

	// Without naming a task that is no longer shared.
	for _, id := range []int64{task, sub} {
		if err := store.New(e.App).Update(context.Background(), e.Admin, id, store.Patch{Assignees: new([]int64{e.Other.ID})}); err != nil {
			t.Fatal(err)
		}
	}
	res := e.Post(e.Member, "/hours/day", remove)
	shows(t, res, "only time on a finished task")
	if strings.Contains(res.Body.String(), core.Key(task)) || strings.Contains(res.Body.String(), "Proven") {
		t.Error("the refusal names a hidden task")
	}
	for _, id := range []int64{task, sub} {
		if err := store.New(e.App).Update(context.Background(), e.Admin, id, store.Patch{Assignees: new([]int64{e.Member.ID})}); err != nil {
			t.Fatal(err)
		}
	}

	// Clearing it while writing another on the same task is fine.
	f = e.diary(e.Member, today)
	f.Set("add_task", num(task))
	f, _ = e.press(e.Member, f, "add", "task")
	f.Set("hours_"+key, "")
	f.Set("hours_s"+num(task), "2")
	f.Set("note_s"+num(task), "the whole thing")
	e.post(e.Member, "/hours/day", f, "ok")
	if e.minutes(e.Member) != 120 {
		t.Fatalf("minutes = %d", e.minutes(e.Member))
	}
	// And with a second entry, one can go.
	e.log(e.Member, sub, today, "1", "more")
	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "remove": {"t" + e.lastID("time_entries")}}, "ok")
}

func TestDiaryRemovingKeepsWhatIsTyped(t *testing.T) {
	e := setup(t)
	task := e.task("Task", 0, e.Member)
	e.log(e.Member, task, today, "1", "gone")
	key := "t" + e.lastID("time_entries")
	f := e.diary(e.Member, today)
	f.Set("blockers", "typed")
	f, body := e.press(e.Member, f, "remove", key)
	if f.Get("blockers") != "typed" || !strings.Contains(body, "Entry removed") || e.minutes(e.Member) != 0 {
		t.Fatalf("remove with typing: %v", f)
	}
}

func TestDiaryTomorrowIsMyDaysPicks(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()
	a := e.task("Alpha", 0, e.Member)
	b := e.task("Beta", 0, e.Member)
	hidden := e.task("Hidden", 0, e.Other)
	picked := func(id int64) bool {
		t.Helper()
		ok, err := s.Picked(ctx, e.Member, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	f := e.diary(e.Member, today)
	f.Set("pick", num(a))
	e.post(e.Member, "/hours/day", f, "ok")
	if !picked(a) || picked(b) {
		t.Fatal("the tick did not pick")
	}
	stale := e.diary(e.Member, today)
	if err := s.SetToday(ctx, e.Member, b, true); err != nil {
		t.Fatal(err)
	}
	// An old page does not undo a pick made since.
	e.post(e.Member, "/hours/day", stale, "ok")
	if !picked(a) || !picked(b) {
		t.Fatal("an untouched page changed the picks")
	}
	f = e.diary(e.Member, today)
	f.Del("pick")
	f.Add("pick", num(b))
	e.post(e.Member, "/hours/day", f, "ok")
	if picked(a) || !picked(b) {
		t.Fatal("unticking did not remove the pick")
	}
	f = e.diary(e.Member, today)
	f.Add("pick", num(hidden))
	if res := e.Post(e.Member, "/hours/day", f); res.Code != http.StatusNotFound {
		t.Errorf("picking a hidden task: %d", res.Code)
	}
	if res := e.Post(e.Member, "/hours/day", url.Values{"day": {today}, "add": {"task"}, "add_task": {num(hidden)}}); res.Code != http.StatusNotFound {
		t.Errorf("adding a hidden task: %d", res.Code)
	}
	crafted := url.Values{"day": {today}, "row": {"s" + num(hidden)}, "hours_s" + num(hidden): {"1"}, "note_s" + num(hidden): {"x"}}
	if res := e.Post(e.Member, "/hours/day", crafted); res.Code != http.StatusNotFound {
		t.Errorf("logging on a hidden task: %d", res.Code)
	}
}

func TestDiaryConcurrentSavesDoNotDouble(t *testing.T) {
	e := setup(t)
	id := e.task("Rush", 0, e.Member)
	key := "s" + num(id)
	form := url.Values{"day": {today}, "row": {key}, "hours_" + key: {"1"}, "note_" + key: {"x"}}
	reqs := make([]*http.Request, 6)
	for i := range reqs {
		reqs[i] = e.Request(e.Member, http.MethodPost, "/hours/day", strings.NewReader(form.Encode()))
		reqs[i].Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	var wg sync.WaitGroup
	for _, r := range reqs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.Serve(r)
		}()
	}
	wg.Wait()
	if got := e.minutes(e.Member); got != 60 {
		t.Fatalf("minutes = %d, want one entry", got)
	}
}

func TestDiaryScript(t *testing.T) {
	e := setup(t)
	if res := e.Get(nil, "/static/hours/hours.js"); res.Code != http.StatusOK {
		t.Fatalf("/static/hours/hours.js: %d", res.Code)
	}
	if body := e.page(e.Member, "/hours"); !strings.Contains(body, "/static/hours/hours.js?v=") {
		t.Error("the diary lacks hours.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := `
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");
function target() {
  const on = {};
  return {
    addEventListener(type, f) { (on[type] = on[type] || []).push(f); },
    emit(type, e) { (on[type] || []).forEach((f) => f(e || {})); },
  };
}
const input = { type: "text", name: "note_s1", value: "", defaultValue: "" };
const picker = { type: "select-one", tagName: "SELECT", name: "add_task", options: [], selectedIndex: 2 };
let marked = false;
const form = {
  hasAttribute: () => marked,
  querySelectorAll: () => [input, picker],
  matches: (s) => s === "form.diary",
};
const doc = Object.assign(target(), { querySelector: (s) => (s === "form.diary" ? form : null) });
const win = target();
vm.runInNewContext(fs.readFileSync("static/hours.js", "utf8"), { document: doc, window: win, Array });
function warns() {
  const e = { prevented: false, preventDefault() { this.prevented = true; } };
  win.emit("beforeunload", e);
  return e.prevented;
}
assert(!warns(), "nothing typed");
input.value = "typed";
assert(warns(), "typed and not saved");
doc.emit("submit", { target: form, defaultPrevented: true });
assert(warns(), "a cancelled submit still warns");
doc.emit("submit", { target: form, defaultPrevented: false });
assert(!warns(), "the form sends everything");
win.emit("pageshow");
input.value = "";
marked = true;
assert(warns(), "a form that came back unsaved");
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
