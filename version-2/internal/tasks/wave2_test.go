package tasks

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

func TestPanelFragmentAndPermissions(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("Website")
	parent := e.add(e.Member, store.NewTask{
		Title: "Parent task", Body: "Check **UP-1** details", Status: "doing",
		Priority: 2, DueDate: "2026-03-15", ProjectID: proj,
	})
	sub := e.add(e.Member, store.NewTask{Title: "Sub one", ParentID: parent})
	e.post(e.Member, "/tasks/"+id64(parent)+"/comments", url.Values{"body": {"Looks good"}}, 303)
	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,'2026-03-10',45,'mine',?)`,
		e.Member.ID, parent, core.Stamp(now))
	e.exec(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,'2026-03-10',60,'theirs',?)`,
		e.Other.ID, parent, core.Stamp(now))

	body := e.page(e.Member, "/tasks/"+id64(parent)+"?panel=1&next="+url.QueryEscape("/tasks?tab=focus"), 200)
	lacks(t, body, "<!doctype html")
	has(t, body,
		`class="panel-title"`, `value="Parent task"`,
		`name="field" value="title"`, `name="field" value="status"`, `name="field" value="priority"`,
		`name="field" value="assignee"`, `name="field" value="due"`, `name="field" value="project"`,
		`name="field" value="body"`, `name="next" value="/tasks?tab=focus"`,
		"Sub one", "Looks good", "Your hours", "mine", "45m", `action="/hours"`,
	)
	lacks(t, body, "theirs")

	// Leads see everyone's hours on the panel.
	lead := e.AddManager("Tara Lead", "tara@example.com")
	leadBody := e.page(lead, "/tasks/"+id64(parent)+"?panel=1", 200)
	has(t, leadBody, ">Hours</h2>", "theirs", "mine", "1h 45m")

	// Other member cannot open someone else's task panel.
	e.page(e.Other, "/tasks/"+id64(parent)+"?panel=1", http.StatusNotFound)
	// Signed out redirects to login.
	if res := e.Get(nil, "/tasks/"+id64(parent)+"?panel=1"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out panel: %d", res.Code)
	}

	// Subtask assigned to Other whose parent is hidden shows parent key as plain text, not a link.
	secret := e.add(e.Admin, store.NewTask{Title: "Hidden parent"})
	visibleSub := e.add(e.Admin, store.NewTask{Title: "Assigned sub", ParentID: secret, Assignees: []int64{e.Other.ID}})
	subPanel := e.page(e.Other, "/tasks/"+id64(visibleSub)+"?panel=1", 200)
	has(t, subPanel, "UP-"+id64(secret)+" Hidden parent")
	lacks(t, subPanel, `href="/tasks/`+id64(secret)+`"`, "Add a subtask")
	_ = sub

	// Static panel assets are served.
	for _, asset := range []string{"/static/tasks/panel.js", "/static/tasks/panel.css"} {
		if res := e.Get(nil, asset); res.Code != http.StatusOK {
			t.Errorf("%s: %d", asset, res.Code)
		}
	}
}

func TestPanelInlineFieldsSetAndUndo(t *testing.T) {
	e := setup(t)
	proj := e.AddProject("School Site")
	id := e.add(e.Member, store.NewTask{
		Title: "Original title", Body: "Original body", ProjectID: 0,
		Assignees: []int64{e.Member.ID, e.Other.ID},
	})
	path := "/tasks/" + id64(id) + "/set"

	// Title, short body, project and assignees each save and support Undo.
	for _, c := range []struct {
		form  url.Values
		check func(store.Task) bool
	}{
		{
			form:  url.Values{"field": {"title"}, "value": {"Renamed title"}, "next": {"/board"}},
			check: func(tk store.Task) bool { return tk.Title == "Renamed title" },
		},
		{
			form:  url.Values{"field": {"body"}, "value": {"Updated description"}, "next": {"/board"}},
			check: func(tk store.Task) bool { return tk.Body == "Updated description" },
		},
		{
			form:  url.Values{"field": {"project"}, "value": {id64(proj)}, "next": {"/board"}},
			check: func(tk store.Task) bool { return tk.ProjectID == proj },
		},
		{
			form:  url.Values{"field": {"assignees"}, "assignee": {id64(e.Member.ID), id64(e.Admin.ID)}, "next": {"/board"}},
			check: func(tk store.Task) bool { return len(tk.Assignees) == 2 && tk.AssignedTo(e.Admin.ID) },
		},
	} {
		before := e.task(id)
		res := e.post(e.Member, path, c.form, 303)
		if res.Header().Get("Location") != "/board" {
			t.Fatalf("%v redirected to %q", c.form, res.Header().Get("Location"))
		}
		if after := e.task(id); !c.check(after) {
			t.Fatalf("%v did not update: %+v", c.form, after)
		}
		undo := e.undo(e.Member, res)
		if undo == nil {
			t.Fatalf("%v had no Undo", c.form)
		}
		e.post(e.Member, path, undo, 303)
		reverted := e.task(id)
		if reverted.Title != before.Title || reverted.Body != before.Body || reverted.ProjectID != before.ProjectID || len(reverted.Assignees) != len(before.Assignees) {
			t.Fatalf("undo %v left %+v, want %+v", c.form, reverted, before)
		}
	}

	// Undoing title or description says it was undone, not "updated." again.
	for _, c := range []struct {
		field, val, want string
	}{
		{"title", "Temp title", "title change undone."},
		{"body", "Temp body", "description change undone."},
	} {
		r1 := e.post(e.Member, path, url.Values{"field": {c.field}, "value": {c.val}}, 303)
		r2 := e.post(e.Member, path, e.undo(e.Member, r1), 303)
		msg := flash(r2)
		if !strings.Contains(msg, c.want) || strings.Contains(msg, "updated.") {
			t.Errorf("undo %s flash = %q, want %q", c.field, msg, c.want)
		}
	}

	// Long descriptions (>1200 bytes) use bounded undo token, never overflow cookies, and cannot be redeemed by another user.
	longBody := strings.Repeat("Long paragraph line.\n", 80)
	res := e.post(e.Member, path, url.Values{"field": {"body"}, "value": {longBody}, "next": {"/tasks"}}, 303)
	if e.task(id).Body != longBody {
		t.Fatal("long body was not saved")
	}
	undo := e.undo(e.Member, res)
	if undo == nil || !strings.HasPrefix(undo.Get("value"), "@undo:") {
		t.Fatalf("expected token undo for long body, got %v", undo)
	}
	// Another user cannot redeem Mira's undo token.
	e.post(e.Admin, path, undo, 303)
	if e.task(id).Body != longBody {
		t.Error("another user redeemed Mira's long body undo token")
	}
	// Re-save and let Mira undo properly.
	res = e.post(e.Member, path, url.Values{"field": {"body"}, "value": {longBody + "v2"}, "next": {"/tasks"}}, 303)
	undo = e.undo(e.Member, res)
	e.post(e.Member, path, undo, 303)
	if e.task(id).Body != longBody {
		t.Errorf("owner undo of long body failed: %d", len(e.task(id).Body))
	}

	// Stale was_body conflict check refuses to overwrite someone else's description edit.
	stale := fingerprint(e.task(id).Body)
	if err := e.s.Update(context.Background(), e.Admin, id, store.Patch{Body: new("Admin edit")}); err != nil {
		t.Fatal(err)
	}
	conflict := e.post(e.Member, path, url.Values{"field": {"body"}, "value": {"Mira edit"}, "was_body": {stale}}, 303)
	if got := flash(conflict); !strings.HasPrefix(got, "error\n") || !strings.Contains(got, "Someone else changed the description") {
		t.Errorf("expected conflict error flash, got %q", got)
	}
	if e.task(id).Body != "Admin edit" {
		t.Error("conflict overwrote newer description")
	}

	// Concurrent body saves with the same was_body: one succeeds and the other is refused atomically via IfStill{Body}.
	baseBody := "Shared base"
	if err := e.s.Update(context.Background(), e.Member, id, store.Patch{Body: &baseBody}); err != nil {
		t.Fatal(err)
	}
	baseFP := fingerprint(baseBody)
	var wg sync.WaitGroup
	var errCount int
	var mu sync.Mutex
	for _, edit := range []string{"First concurrent edit", "Second concurrent edit"} {
		wg.Add(1)
		go func(v string) {
			defer wg.Done()
			res := e.post(e.Member, path, url.Values{"field": {"body"}, "value": {v}, "was_body": {baseFP}}, 303)
			if strings.HasPrefix(flash(res), "error\n") {
				mu.Lock()
				errCount++
				mu.Unlock()
			}
		}(edit)
	}
	wg.Wait()
	if errCount != 1 {
		t.Errorf("expected 1 atomic conflict in concurrent body saves, got %d", errCount)
	}

	// Panel owner checkboxes post was_assignees and apply only ticks/unticks without undoing other people's changes.
	panelHTML := e.page(e.Member, "/tasks/"+id64(id)+"?panel=1", 200)
	has(t, panelHTML, `name="field" value="assignees"`, `name="was_assignees"`)
	third := e.AddUser("Tara Third", "tara@example.com", core.RoleMember)
	if err := e.s.Update(context.Background(), e.Admin, id, store.Patch{Assignees: &[]int64{e.Member.ID, e.Other.ID}}); err != nil {
		t.Fatal(err)
	}
	wasAssignees := joinIDs([]int64{e.Member.ID, e.Other.ID})
	// Admin adds third while Member's panel is stale; Member unticks Other.
	if err := e.s.Update(context.Background(), e.Admin, id, store.Patch{Assignees: &[]int64{e.Member.ID, e.Other.ID, third.ID}}); err != nil {
		t.Fatal(err)
	}
	e.post(e.Member, path, url.Values{
		"field":         {"assignees"},
		"was_assignees": {wasAssignees},
		"assignee":      {id64(e.Member.ID)},
	}, 303)
	var gotOwners []int64
	for _, p := range e.task(id).Assignees {
		gotOwners = append(gotOwners, p.ID)
	}
	slices.Sort(gotOwners)
	if !slices.Equal(gotOwners, []int64{e.Member.ID, third.ID}) {
		t.Errorf("stale panel checkboxes clobbered concurrent assignee change: got %v", gotOwners)
	}
	// Unticking all checkboxes with was_assignees clears remaining stale-seen owners (leaving third).
	e.post(e.Member, path, url.Values{
		"field":         {"assignees"},
		"was_assignees": {id64(e.Member.ID)},
	}, 303)
	gotOwners = nil
	for _, p := range e.task(id).Assignees {
		gotOwners = append(gotOwners, p.ID)
	}
	if !slices.Equal(gotOwners, []int64{third.ID}) {
		t.Errorf("unticking with was_assignees: got %v, want [%d]", gotOwners, third.ID)
	}

	// Long non-Latin title and body use server-side undo token, stay under cookie limit, and preserve Undo + confirmation.
	nonLatinTitle := strings.Repeat("अ", 500) // 1500 UTF-8 bytes -> >4500 URL-encoded bytes
	res = e.post(e.Member, path, url.Values{"field": {"title"}, "value": {nonLatinTitle}, "next": {"/tasks"}}, 303)
	for _, c := range res.Result().Cookies() {
		if len(c.Name)+1+len(c.Value) > 3800 {
			t.Errorf("non-Latin title flash cookie too large: %d", len(c.Name)+1+len(c.Value))
		}
	}
	if got := flash(res); !strings.Contains(got, "title updated.") {
		t.Errorf("non-Latin title confirmation vanished: %q", got)
	}
	titleUndo := e.undo(e.Member, res)
	if titleUndo == nil || !strings.HasPrefix(titleUndo.Get("value"), "@undo:") {
		t.Fatalf("expected @undo token for non-Latin title, got %v", titleUndo)
	}
	// Cross-field redemption is refused (title token cannot be redeemed on body).
	badField := url.Values{}
	for k, v := range titleUndo {
		badField[k] = v
	}
	badField.Set("field", "body")
	e.post(e.Member, path, badField, 303)
	if e.task(id).Title != nonLatinTitle {
		t.Fatal("cross-field undo token mutated task")
	}
	e.post(e.Member, path, titleUndo, 303)
	if e.task(id).Title != "Original title" {
		t.Errorf("non-Latin title undo failed: %q", e.task(id).Title)
	}

	// Non-Latin body under 1200 raw bytes (>3000 URL-encoded bytes) also uses server-side undo token.
	beforeBody := e.task(id).Body
	nonLatinBody := strings.Repeat("क", 350) // 1050 UTF-8 bytes -> 3150 URL-encoded -> >4096 base64
	res = e.post(e.Member, path, url.Values{"field": {"body"}, "value": {nonLatinBody}, "next": {"/tasks"}}, 303)
	for _, c := range res.Result().Cookies() {
		if len(c.Name)+1+len(c.Value) > 3800 {
			t.Errorf("non-Latin body flash cookie too large: %d", len(c.Name)+1+len(c.Value))
		}
	}
	bodyUndo := e.undo(e.Member, res)
	if bodyUndo == nil || !strings.HasPrefix(bodyUndo.Get("value"), "@undo:") {
		t.Fatalf("expected @undo token for non-Latin body, got %v", bodyUndo)
	}
	e.post(e.Member, path, bodyUndo, 303)
	if e.task(id).Body != beforeBody {
		t.Errorf("non-Latin body undo failed: %q, want %q", e.task(id).Body, beforeBody)
	}

	// Assignees multi-owner hand-on asks first when removing self from someone else's task.
	theirs := e.add(e.Admin, store.NewTask{Title: "Shared", Assignees: []int64{e.Member.ID, e.Other.ID}})
	body := e.post(e.Member, "/tasks/"+id64(theirs)+"/set", url.Values{"field": {"assignees"}, "assignee": {id64(e.Other.ID)}}, http.StatusConflict).Body.String()
	has(t, body, "will leave your list", "Omar Other")
	if !e.task(theirs).AssignedTo(e.Member.ID) {
		t.Error("removed self before confirming")
	}

	// Invisible task refuses title/body/project/assignees changes.
	secret := e.add(e.Other, store.NewTask{Title: "Private"})
	for _, f := range []string{"title", "body", "project", "assignees"} {
		e.post(e.Member, "/tasks/"+id64(secret)+"/set", url.Values{"field": {f}, "value": {"x"}}, http.StatusNotFound)
	}
}

func TestPasteMultipleSubtasks(t *testing.T) {
	e := setup(t)
	parent := e.add(e.Member, store.NewTask{Title: "Annual day"})
	path := "/tasks/" + id64(parent) + "/subtasks"

	// Pasting several lines with blank lines, list/checkbox markers and CRLF creates one subtask each.
	pasted := "- Buy paint\r\n\r\n2. Sand the gate friday p2 @omar\n  [ ] Paint two coats  \n- [ ] Clean brushes\n* Mask trim\n1) Check hinges\n-5 degrees\n"
	res := e.post(e.Member, path, url.Values{"text": {pasted}}, 303)
	if res.Header().Get("Location") != "/tasks/"+id64(parent)+"?add=1" {
		t.Errorf("location = %q", res.Header().Get("Location"))
	}
	subs, err := e.s.Subtasks(context.Background(), e.Member, parent)
	if err != nil || len(subs) != 7 {
		t.Fatalf("subtasks = %d %v", len(subs), err)
	}
	if subs[0].Title != "Buy paint" || subs[1].Title != "Sand the gate" || subs[1].DueDate != "2026-03-13" ||
		subs[1].Priority != 2 || !subs[1].AssignedTo(e.Other.ID) || subs[2].Title != "Paint two coats" ||
		subs[3].Title != "Clean brushes" || subs[4].Title != "Mask trim" || subs[5].Title != "Check hinges" ||
		subs[6].Title != "-5 degrees" {
		t.Errorf("unexpected subtasks: %+v", subs)
	}

	// With next (from side panel), redirects back to next and still creates all lines.
	res = e.post(e.Member, path, url.Values{"text": {"One\nTwo"}, "next": {"/board"}}, 303)
	if res.Header().Get("Location") != "/board" {
		t.Errorf("next redirect = %q", res.Header().Get("Location"))
	}
	if subs, _ := e.s.Subtasks(context.Background(), e.Member, parent); len(subs) != 9 {
		t.Errorf("expected 9 subtasks, got %d", len(subs))
	}

	// Any bad line in the batch saves nothing and keeps the pasted text.
	badBody := e.post(e.Member, path, url.Values{"text": {"Good line\nBad line @ghost"}}, http.StatusBadRequest).Body.String()
	has(t, badBody, "Line 2: Nobody on the team matches @ghost.", "Good line\nBad line @ghost")
	if subs, _ := e.s.Subtasks(context.Background(), e.Member, parent); len(subs) != 9 {
		t.Errorf("partial batch saved: %d", len(subs))
	}

	// Permission rule: member cannot paste subtasks onto someone else's task.
	secret := e.add(e.Other, store.NewTask{Title: "Secret"})
	e.post(e.Member, "/tasks/"+id64(secret)+"/subtasks", url.Values{"text": {"A\nB"}}, http.StatusNotFound)
}

func TestFullNewTaskFormReadsTitleLikeUpAdd(t *testing.T) {
	e := setup(t)
	e.AddProject("School Site")

	// Title tokens fill due, priority, project and untouched default assignees.
	res := e.post(e.Member, "/tasks", url.Values{
		"title":         {"Call the printer tomorrow p1 @omar #school-site"},
		"status":        {"todo"},
		"priority":      {"0"},
		"due":           {""},
		"project":       {"0"},
		"was_assignees": {id64(e.Member.ID)},
		"assignee":      {id64(e.Member.ID)},
	}, 303)
	if res.Header().Get("Location") != "/tasks/1" {
		t.Fatalf("location = %q", res.Header().Get("Location"))
	}
	t1 := e.task(1)
	if t1.Title != "Call the printer" || t1.DueDate != "2026-03-11" || t1.Priority != 1 ||
		t1.ProjectName != "School Site" || len(t1.Assignees) != 1 || t1.Assignees[0].ID != e.Other.ID {
		t.Errorf("parsed new task = %+v", t1)
	}

	// Explicit form pickers win over tokens typed in Title.
	e.post(e.Member, "/tasks", url.Values{
		"title":         {"Review proofs tomorrow p4 @omar"},
		"status":        {"doing"},
		"priority":      {"1"},
		"due":           {"2026-04-01"},
		"project":       {"0"},
		"was_assignees": {id64(e.Member.ID)},
		"assignee":      {id64(e.Admin.ID)},
	}, 303)
	t2 := e.task(2)
	if t2.Title != "Review proofs" || t2.DueDate != "2026-04-01" || t2.Priority != 1 ||
		len(t2.Assignees) != 1 || t2.Assignees[0].ID != e.Admin.ID {
		t.Errorf("picker override failed: %+v", t2)
	}

	// Unknown @nobody or empty title after stripping tokens is refused cleanly.
	body := e.post(e.Member, "/tasks", url.Values{"title": {"Fix gate @nobody friday"}, "status": {"todo"}}, 400).Body.String()
	has(t, body, "Nobody on the team matches @nobody.", `value="Fix gate"`, `value="2026-03-13"`)
	body = e.post(e.Member, "/tasks", url.Values{"title": {"tomorrow p1"}, "status": {"todo"}}, 400).Body.String()
	has(t, body, "Give the task a title.")
	if e.count("tasks") != 2 {
		t.Errorf("refused forms saved tasks: %d", e.count("tasks"))
	}
}

func TestUpAddPickersAndAnother(t *testing.T) {
	e := setup(t)

	// Picker values override what text says, and another=1 adds ?upadd=1.
	r := e.Request(e.Member, "POST", "/tasks/quick", strings.NewReader(url.Values{
		"text":     {"Order chairs tomorrow p4 @asha"},
		"due":      {"2026-04-05"},
		"priority": {"1"},
		"assignee": {id64(e.Other.ID)},
		"another":  {"1"},
	}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", coretest.BaseURL+"/board?project=1")
	res := e.Serve(r)
	if res.Code != 303 || res.Header().Get("Location") != "/board?project=1&upadd=1" {
		t.Fatalf("redirect = %d %q", res.Code, res.Header().Get("Location"))
	}
	t1 := e.task(1)
	if t1.Title != "Order chairs" || t1.DueDate != "2026-04-05" || t1.Priority != 1 ||
		len(t1.Assignees) != 1 || t1.Assignees[0].ID != e.Other.ID {
		t.Errorf("saved %+v", t1)
	}
	has(t, flash(res), "Added UP-1", "5 Apr", "Omar Other")

	// Preview reflects picker overrides just like save does.
	preview := e.page(e.Member, "/tasks/preview?"+url.Values{
		"text":     {"Call printer tomorrow p4 @asha"},
		"due":      {"2026-04-05"},
		"priority": {"1"},
		"assignee": {id64(e.Other.ID)},
	}.Encode(), 200)
	has(t, preview, "Call printer", "Sun 5 Apr", "P1 Urgent", "Omar Other")
	lacks(t, preview, "Asha Admin", "P4 Low")

	// Submitting without another=1 strips upadd=1 from the Referer.
	r = e.Request(e.Member, "POST", "/tasks/quick", strings.NewReader(url.Values{
		"text":     {"Second task"},
		"assignee": {"0"},
	}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", coretest.BaseURL+"/board?project=1&upadd=1")
	res = e.Serve(r)
	if res.Code != 303 || res.Header().Get("Location") != "/board?project=1" {
		t.Fatalf("without another: %d %q", res.Code, res.Header().Get("Location"))
	}
	if len(e.task(2).Assignees) != 0 {
		t.Errorf("assignee=0 should create unowned task: %+v", e.task(2))
	}

	// Refused picker values (inactive user, unknown user, bad date, bad priority) save nothing.
	e.exec(`UPDATE users SET active = 0 WHERE id = ?`, e.Other.ID)
	for name, form := range map[string]url.Values{
		"inactive": {"text": {"Check"}, "assignee": {id64(e.Other.ID)}},
		"unknown":  {"text": {"Check"}, "assignee": {"999"}},
		"bad_id":   {"text": {"Check"}, "assignee": {"abc"}},
		"bad_due":  {"text": {"Check"}, "due": {"31/31"}},
		"bad_pri":  {"text": {"Check"}, "priority": {"9"}},
	} {
		if res := e.post(e.Member, "/tasks/quick", form, http.StatusBadRequest); res.Code != 400 {
			t.Errorf("%s: got %d", name, res.Code)
		}
	}
	if e.count("tasks") != 2 {
		t.Errorf("refused UpAdd saved tasks: %d", e.count("tasks"))
	}

	// Explicit next overrides panel Referer so UpAdd stays on the list.
	r = e.Request(e.Member, "POST", "/tasks/quick", strings.NewReader(url.Values{
		"text": {"Stay on list"},
		"next": {"/tasks?tab=focus"},
	}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Referer", coretest.BaseURL+"/tasks/1")
	res = e.Serve(r)
	if res.Code != 303 || res.Header().Get("Location") != "/tasks?tab=focus" {
		t.Fatalf("explicit next with panel referer: %d %q", res.Code, res.Header().Get("Location"))
	}

	// Signed out and cross-origin are blocked as before.
	if res := e.Post(nil, "/tasks/quick", url.Values{"text": {"Sneak"}}); res.Code != http.StatusSeeOther {
		t.Errorf("signed out: %d", res.Code)
	}
	cross := e.Request(e.Member, http.MethodPost, "/tasks/quick", strings.NewReader("text=Sneak"))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Origin", "https://evil.example")
	if res := e.Serve(cross); res.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", res.Code)
	}
}

func TestPanelScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "testdata/panel_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestAssignmentInboxAndChatPaths(t *testing.T) {
	e := setup(t)
	unread := func(userID int64) int {
		var n int
		if err := e.RDB.QueryRow(`SELECT count(*) FROM inbox WHERE user_id = ? AND kind = 'task_assigned'`, userID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. Web form: Admin assigns urgent task to Member.
	e.post(e.Admin, "/tasks", url.Values{
		"title": {"Urgent web task"}, "status": {"todo"}, "priority": {"1"},
		"assignee": {id64(e.Member.ID)}, "was_assignees": {id64(e.Admin.ID)},
	}, http.StatusSeeOther)
	if unread(e.Member.ID) != 1 || unread(e.Admin.ID) != 0 || len(e.Chats()) != 1 {
		t.Fatalf("web form: member=%d admin=%d chats=%v", unread(e.Member.ID), unread(e.Admin.ID), e.Chats())
	}

	// 2. UpAdd: Member assigns urgent task to Other.
	e.post(e.Member, "/tasks/quick", url.Values{"text": {"Urgent quick task p1 @omar"}}, http.StatusSeeOther)
	if unread(e.Other.ID) != 1 || unread(e.Member.ID) != 1 || len(e.Chats()) != 2 {
		t.Fatalf("upadd: other=%d member=%d chats=%v", unread(e.Other.ID), unread(e.Member.ID), e.Chats())
	}

	// 3. /set (also used by board cards): Admin reassigns task 1 to Other.
	// 3. /set (also used by board cards): Admin reassigns task 1 to Other.
	e.post(e.Admin, "/tasks/1/set", url.Values{
		"field": {"assignee"}, "value": {id64(e.Other.ID)}, "next": {"/board"},
	}, http.StatusSeeOther)
	if unread(e.Other.ID) != 2 || len(e.Chats()) != 3 {
		t.Fatalf("/set from board: other=%d chats=%v", unread(e.Other.ID), e.Chats())
	}
}

func TestUndoStoreCleanedAndByteCapped(t *testing.T) {
	e := setup(t)
	f := &feature{app: e.App, store: e.s}
	// Re-mount /tasks/{id}/set on a fresh feature to inspect undoBytes directly, or test via setup's feature.
	// Cleaned value stored: control chars / NUL stripped on title and body so Undo IfStill succeeds.
	id := e.add(e.Member, store.NewTask{Title: "Clean start", Body: "Start body"})
	path := "/tasks/" + id64(id) + "/set"
	dirtyBody := strings.Repeat("a", 1500) + "\x00\r\nend"
	res := e.post(e.Member, path, url.Values{"field": {"body"}, "value": {dirtyBody}}, 303)
	undo := e.undo(e.Member, res)
	if undo == nil {
		t.Fatal("missing undo")
	}
	e.post(e.Member, path, undo, 303)
	if got := e.task(id).Body; got != "Start body" {
		t.Errorf("undo after NUL-cleaned body failed: got %q", got)
	}

	// Total bytes cap: saving > maxUndoBytes evicts older tokens and keeps undoBytes <= maxUndoBytes.
	chunkA := strings.Repeat("x", 180_000)
	chunkB := strings.Repeat("y", 180_000)
	var tokens []string
	for range 10 {
		tokens = append(tokens, f.saveUndo(e.Member.ID, id, "body", chunkA, chunkB))
	}
	if f.undoBytes > maxUndoBytes {
		t.Fatalf("undoBytes = %d, exceeds maxUndoBytes %d", f.undoBytes, maxUndoBytes)
	}
	if _, _, ok := f.takeUndo(e.Member.ID, id, "body", tokens[0]); ok {
		t.Error("oldest token was not evicted under byte cap")
	}
	last := tokens[len(tokens)-1]
	if v, fr, ok := f.takeUndo(e.Member.ID, id, "body", last); !ok || len(v) != len(chunkA) || len(fr) != len(chunkB) {
		t.Errorf("newest token missing or corrupted: ok=%v", ok)
	}
	if len(f.undoOrder) != len(f.undos) {
		t.Errorf("undoOrder (%d) out of sync with undos map (%d)", len(f.undoOrder), len(f.undos))
	}
}
