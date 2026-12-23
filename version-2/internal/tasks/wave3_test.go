package tasks

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/store"
)

func TestUpProjectsGroupingViewsAndFilters(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	pAlpha := e.AddProject("Alpha")
	pBeta := e.AddProject("Beta")

	// Alpha: 1 done, 2 open (1 late) -> 33% done, 2 open, 1 late
	doneAlpha := e.add(e.Member, store.NewTask{Title: "Alpha shipped", ProjectID: pAlpha})
	if err := e.s.SetStatus(context.Background(), e.Member, doneAlpha, "done"); err != nil {
		t.Fatal(err)
	}
	e.add(e.Member, store.NewTask{Title: "Alpha late", ProjectID: pAlpha, DueDate: "2026-03-08", Priority: 1})
	e.add(e.Other, store.NewTask{Title: "Alpha on track", ProjectID: pAlpha, DueDate: "2026-03-12"})

	// Beta: 1 open (not assigned to Member)
	e.add(e.Other, store.NewTask{Title: "Beta task", ProjectID: pBeta, DueDate: "2026-03-10"})

	// No project: 1 open assigned to Member, repeating weekly with 1/2 subtasks
	noProj := e.add(e.Member, store.NewTask{Title: "Loose errand", Repeat: "weekly", DueDate: "2026-03-11"})
	sub1 := e.add(e.Member, store.NewTask{Title: "Step A", ParentID: noProj})
	e.add(e.Member, store.NewTask{Title: "Step B", ParentID: noProj})
	if err := e.s.SetStatus(context.Background(), e.Member, sub1, "done"); err != nil {
		t.Fatal(err)
	}

	// Lead sees Team view grouped by project by default, No project last, Templates link, Mine | Team | Board.
	body := e.page(lead, "/tasks", 200)
	has(t, body,
		`href="/templates">Templates</a>`,
		`>Mine</a>`, `>Team</a>`, `>Board</a>`,
		`>Project</a>`, `>Due date</a>`, `>Person</a>`,
		`>Alpha</h2>`, `33% done`, `2 open`, `1 late`, `href="/projects/`+id64(pAlpha)+`"`,
		`>Beta</h2>`, `0% done`, `1 open`,
		`>No project</h2>`,
		`dot-urgent`, `&#8635; weekly`, `1/2`, `>Today<`,
	)
	lacks(t, body, `href="/projects/0"`)
	// Project order: Alpha before Beta, No project last.
	iAlpha := strings.Index(body, ">Alpha</h2>")
	iBeta := strings.Index(body, ">Beta</h2>")
	iNone := strings.Index(body, ">No project</h2>")
	if !(iAlpha < iBeta && iBeta < iNone) {
		t.Errorf("wrong project order: Alpha=%d Beta=%d None=%d", iAlpha, iBeta, iNone)
	}

	// Lead switching to Mine sees only lead's tasks (none here), and Member sees Mine | Board (no Team).
	leadMine := e.page(lead, "/tasks?view=mine", 200)
	lacks(t, leadMine, "Alpha late", "Beta task")

	memberBody := e.page(e.Member, "/tasks", 200)
	has(t, memberBody, `>Mine</a>`, `>Board</a>`, `href="/templates">Templates</a>`, "Alpha late", "Loose errand")
	lacks(t, memberBody, `>Team</a>`, "Beta task", "Alpha on track")

	// Member asking for view=team still sees only their own tasks.
	memberTeam := e.page(e.Member, "/tasks?view=team", 200)
	lacks(t, memberTeam, "Beta task", "Alpha on track", `>Team</a>`)

	// Group by Due date uses store.GroupTasks buckets and shows #project on rows.
	dueBody := e.page(lead, "/tasks?group=due", 200)
	has(t, dueBody, `>Late</h2>`, `>Today</h2>`, `>Next 7 days</h2>`, `#alpha`, `#beta`)

	// Group by Person puts No owner last.
	e.add(lead, store.NewTask{Title: "Unowned item", Assignees: []int64{}})
	personBody := e.page(lead, "/tasks?group=person", 200)
	iMira := strings.Index(personBody, ">Mira Member</h2>")
	iOmar := strings.Index(personBody, ">Omar Other</h2>")
	iUnowned := strings.Index(personBody, ">No owner</h2>")
	if !(iMira >= 0 && iOmar > iMira && iUnowned > iOmar) {
		t.Errorf("person group order: Mira=%d Omar=%d Unowned=%d", iMira, iOmar, iUnowned)
	}

	// Invalid group returns 400.
	e.page(lead, "/tasks?group=bogus", http.StatusBadRequest)
}

func TestRepeatsAndSaveAsTemplateOnPanelAndTaskPage(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	parent := e.add(e.Member, store.NewTask{Title: "Monthly audit", DueDate: "2026-03-10"})
	sub := e.add(e.Member, store.NewTask{Title: "Gather logs", ParentID: parent})

	// Member sees Repeats on top-level task (not on subtask), and does NOT see Save as template.
	memberPanel := e.page(e.Member, "/tasks/"+id64(parent)+"?panel=1", 200)
	has(t, memberPanel, `name="field" value="repeat"`, `>Repeats<`, `>Never<`)
	lacks(t, memberPanel, `action="/templates"`, "Save as template")

	memberSubPanel := e.page(e.Member, "/tasks/"+id64(sub)+"?panel=1", 200)
	lacks(t, memberSubPanel, `name="field" value="repeat"`, `>Repeats<`)

	memberPage := e.page(e.Member, "/tasks/"+id64(parent), 200)
	has(t, memberPage, `name="repeat"`, `>Repeats<`)
	lacks(t, memberPage, `action="/templates"`, "Save as template")

	// Lead sees Save as template form on both panel and task page.
	leadPanel := e.page(lead, "/tasks/"+id64(parent)+"?panel=1", 200)
	has(t, leadPanel, `action="/templates"`, `name="task" value="`+id64(parent)+`"`, `name="name"`, "Save as template")
	leadPage := e.page(lead, "/tasks/"+id64(parent), 200)
	has(t, leadPage, `action="/templates"`, `name="task" value="`+id64(parent)+`"`, `name="name"`, "Save as template")

	// Setting repeat via /tasks/{id}/set works and supports Undo.
	res := e.post(e.Member, "/tasks/"+id64(parent)+"/set", url.Values{
		"field": {"repeat"}, "value": {"weekly"}, "next": {"/tasks"},
	}, 303)
	if got := e.task(parent).Repeat; got != "weekly" {
		t.Fatalf("repeat = %q, want weekly", got)
	}
	undo := e.undo(e.Member, res)
	if undo == nil {
		t.Fatal("missing undo for repeat")
	}
	e.post(e.Member, "/tasks/"+id64(parent)+"/set", undo, 303)
	if got := e.task(parent).Repeat; got != "" {
		t.Fatalf("repeat after undo = %q, want empty", got)
	}

	// Setting repeat via full task form POST /tasks/{id} works.
	form := e.editForm(parent)
	form.Set("was_repeat", "")
	form.Set("repeat", "monthly")
	e.post(e.Member, "/tasks/"+id64(parent), form, 303)
	if got := e.task(parent).Repeat; got != "monthly" {
		t.Fatalf("repeat via full form = %q, want monthly", got)
	}

	// Subtask cannot be set to repeat.
	res = e.post(e.Member, "/tasks/"+id64(sub)+"/set", url.Values{"field": {"repeat"}, "value": {"daily"}}, 303)
	if got := flash(res); !strings.HasPrefix(got, "error\n") {
		t.Errorf("repeat on subtask flash = %q", got)
	}
}

func TestBulkUpdateConfirmAndUndo(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("Website")
	t1 := e.add(e.Member, store.NewTask{Title: "One", Priority: 3, DueDate: "2026-03-12"})
	t2 := e.add(e.Member, store.NewTask{Title: "Two", Priority: 4, DueDate: "2026-03-15"})
	secret := e.add(e.Other, store.NewTask{Title: "Hidden"})
	multi := e.add(e.Member, store.NewTask{Title: "Multi", Assignees: []int64{e.Member.ID, e.Other.ID}})

	// Hidden task in ids -> 404 and nothing changes.
	e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(t1), id64(secret)}, "priority": {"1"}, "next": {"/tasks"},
	}, http.StatusNotFound)
	if e.task(t1).Priority != 3 {
		t.Fatal("t1 changed when bulk included hidden task")
	}

	// Multi-owner task in ids when setting owner -> error flash, nothing changes.
	res := e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(t1), id64(multi)}, "owner": {id64(e.Other.ID)}, "next": {"/tasks"},
	}, 303)
	if got := flash(res); !strings.HasPrefix(got, "error\n") || !strings.Contains(got, "several owners") {
		t.Errorf("multi-owner bulk flash = %q", got)
	}
	if !e.task(t1).AssignedTo(e.Member.ID) {
		t.Error("t1 changed on failed multi-owner bulk")
	}

	// Valid bulk update (project + priority + due), one Undo via store.BulkUndo.
	res = e.post(e.Member, "/tasks/bulk", url.Values{
		"ids":      {id64(t1), id64(t2)},
		"project":  {id64(proj)},
		"priority": {"1"},
		"due":      {"2026-04-01"},
		"next":     {"/tasks"},
	}, 303)
	if got := res.Header().Get("Location"); got != "/tasks" {
		t.Fatalf("redirect = %q", got)
	}
	if g1, g2 := e.task(t1), e.task(t2); g1.ProjectID != proj || g1.Priority != 1 || g1.DueDate != "2026-04-01" ||
		g2.ProjectID != proj || g2.Priority != 1 || g2.DueDate != "2026-04-01" {
		t.Fatalf("after bulk: %+v %+v", g1, g2)
	}
	undo := e.undo(e.Member, res)
	if undo == nil || undo.Get("field") != "bulk" || !strings.HasPrefix(undo.Get("value"), "@bulk:") {
		t.Fatalf("expected @bulk undo, got %v", undo)
	}
	// Another user cannot redeem Mira's bulk undo token.
	resOther := e.post(e.Admin, "/tasks/"+id64(t1)+"/set", undo, 303)
	if got := flash(resOther); !strings.Contains(got, "Someone changed this since") {
		t.Errorf("other user bulk undo = %q", got)
	}
	if e.task(t1).Priority != 1 {
		t.Fatal("other user redeemed Mira's bulk undo")
	}

	// Mira redeems her bulk undo.
	e.post(e.Member, "/tasks/"+id64(t1)+"/set", undo, 303)
	if g1, g2 := e.task(t1), e.task(t2); g1.ProjectID != 0 || g1.Priority != 3 || g1.DueDate != "2026-03-12" ||
		g2.ProjectID != 0 || g2.Priority != 4 || g2.DueDate != "2026-03-15" {
		t.Fatalf("after bulk undo: %+v %+v", g1, g2)
	}

	// Bulk undo with 60 tasks keeps flash cookie well below 3800 bytes.
	var many []string
	for i := range 60 {
		id := e.add(e.Member, store.NewTask{Title: "Bulk " + strconv.Itoa(i)})
		many = append(many, id64(id))
	}
	resMany := e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": many, "priority": {"2"}, "next": {"/tasks"},
	}, 303)
	for _, c := range resMany.Result().Cookies() {
		if len(c.Name)+1+len(c.Value) > 3800 {
			t.Errorf("bulk flash cookie too large: %d", len(c.Name)+1+len(c.Value))
		}
	}
	manyUndo := e.undo(e.Member, resMany)
	if manyUndo == nil {
		t.Fatal("missing bulk undo for 60 tasks")
	}
	e.post(e.Member, "/tasks/"+many[0]+"/set", manyUndo, 303)
	for _, sid := range many {
		if got := e.task(number(sid)).Priority; got != 0 {
			t.Fatalf("task %s priority = %d after undo, want 0", sid, got)
		}
	}

	// Bulk finish asks first when any selected task has open subtasks.
	e.add(e.Member, store.NewTask{Title: "Open child", ParentID: t1})
	confirmBody := e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(t1), id64(t2)}, "status": {"done"}, "next": {"/tasks"},
	}, http.StatusConflict).Body.String()
	has(t, confirmBody, "Subtasks still", "Open child", "Finish anyway", `action="/tasks/bulk"`)
	if e.task(t1).Status == "done" || e.task(t2).Status == "done" {
		t.Fatal("bulk finish ran before confirmation")
	}
	e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(t1), id64(t2)}, "status": {"done"}, "anyway": {"1"}, "next": {"/tasks"},
	}, 303)
	if e.task(t1).Status != "done" || e.task(t2).Status != "done" {
		t.Fatal("bulk finish anyway failed")
	}

	// Bulk hand-on asks first when changing owner on another person's task leaves viewer's list.
	theirs := e.add(e.Admin, store.NewTask{Title: "Hand me on", Assignees: []int64{e.Member.ID}})
	handBody := e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(theirs)}, "owner": {id64(e.Other.ID)}, "next": {"/tasks"},
	}, http.StatusConflict).Body.String()
	has(t, handBody, "Hand them", "Hand me on", "Omar Other", `action="/tasks/bulk"`)
	if !e.task(theirs).AssignedTo(e.Member.ID) {
		t.Fatal("handed on before confirmation")
	}
	resHand := e.post(e.Member, "/tasks/bulk", url.Values{
		"ids": {id64(theirs)}, "owner": {id64(e.Other.ID)}, "anyway": {"1"}, "next": {"/tasks"},
	}, 303)
	if e.task(theirs).AssignedTo(e.Member.ID) || !e.task(theirs).AssignedTo(e.Other.ID) {
		t.Fatal("bulk hand-on anyway failed")
	}
	if got := flash(resHand); !strings.Contains(got, "no longer on your list") {
		t.Errorf("bulk hand-on flash = %q", got)
	}
}

func TestUpAddSubtasksNotesAndAssigneePreselect(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("Events")

	// /tasks/new?assignee=ID preselects that owner without JS.
	formBody := e.page(e.Admin, "/tasks/new?assignee="+id64(e.Other.ID), 200)
	has(t, formBody, `value="`+id64(e.Other.ID)+`" checked`)
	lacks(t, formBody, `value="`+id64(e.Admin.ID)+`" checked`)

	// /tasks/quick accepts subtasks and notes via CreateTree.
	res := e.post(e.Member, "/tasks/quick", url.Values{
		"text":     {"Stage setup tomorrow p1 @omar #events"},
		"subtasks": {"- Book sound\n2. Arrange chairs @mira\n"},
		"notes":    {"Check power backup"},
		"next":     {"/tasks"},
	}, 303)
	if res.Header().Get("Location") != "/tasks" {
		t.Fatalf("quick redirect = %q", res.Header().Get("Location"))
	}
	parent := e.task(1)
	if parent.Title != "Stage setup" || parent.Body != "Check power backup" || parent.Priority != 1 ||
		parent.ProjectID != proj || !parent.AssignedTo(e.Other.ID) {
		t.Fatalf("parent = %+v", parent)
	}
	subs, err := e.s.Subtasks(context.Background(), e.Member, parent.ID)
	if err != nil || len(subs) != 2 {
		t.Fatalf("subtasks = %+v %v", subs, err)
	}
	if subs[0].Title != "Book sound" || subs[0].ProjectID != proj ||
		subs[1].Title != "Arrange chairs" || !subs[1].AssignedTo(e.Member.ID) {
		t.Errorf("unexpected subtasks: %+v", subs)
	}

	// Bad subtask rolls back parent too and preserves notes + subtasks on the form.
	bad := e.post(e.Member, "/tasks/quick", url.Values{
		"text":     {"Rollback parent"},
		"subtasks": {"Good step\nBad step @nobody"},
		"notes":    {"Keep these notes"},
	}, http.StatusBadRequest).Body.String()
	has(t, bad, "Subtask 2: Nobody on the team matches @nobody.", "Keep these notes", "Good step\nBad step @nobody")
	if e.count("tasks") != 3 {
		t.Errorf("partial tree saved tasks: %d", e.count("tasks"))
	}

	// Full /tasks POST also accepts subtasks and notes via CreateTree.
	res = e.post(e.Member, "/tasks", url.Values{
		"title":    {"Stage tear-down"},
		"status":   {"todo"},
		"notes":    {"Return mics"},
		"subtasks": {"Pack cables\nLock hall"},
	}, 303)
	p2ID := number(strings.TrimPrefix(res.Header().Get("Location"), "/tasks/"))
	p2 := e.task(p2ID)
	if p2.Body != "Return mics" {
		t.Errorf("full form notes = %q", p2.Body)
	}
	if subs2, err := e.s.Subtasks(context.Background(), e.Member, p2ID); err != nil || len(subs2) != 2 {
		t.Errorf("full form subtasks = %+v %v", subs2, err)
	}
}

func TestTasksCSSUsesTokensOnly(t *testing.T) {
	hexRE := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	for _, file := range []string{"static/tasks.css", "static/panel.css"} {
		raw, err := staticFiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if m := hexRE.FindString(string(raw)); m != "" {
			t.Errorf("%s has hard-coded colour %q; use app.css tokens", file, m)
		}
	}
}

func TestWave3Scripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "testdata/wave3_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
