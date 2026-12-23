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

func selectHTML(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<select name="task_id"`)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	j := strings.Index(rest, `</select>`)
	if j < 0 {
		return rest
	}
	return rest[:j]
}

func TestDailyViewOpensOnTodayAndFiltersTasks(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()
	yesterday := "2026-01-13"

	picked, err := s.Create(ctx, e.Member, store.NewTask{Title: "Picked task", Status: "todo", Assignees: []int64{e.Member.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetToday(ctx, e.Member, picked, true); err != nil {
		t.Fatal(err)
	}
	doing := e.task("My doing task", 0, e.Member)
	if err := s.SetStatus(ctx, e.Member, doing, "doing"); err != nil {
		t.Fatal(err)
	}
	loggedToday := e.task("Logged today todo", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(loggedToday, today, "1:15", "morning"), "ok")

	_ = e.task("Plain todo task", 0, e.Member)
	pickedDone, err := s.Create(ctx, e.Member, store.NewTask{Title: "Picked but done", Status: "done", Assignees: []int64{e.Member.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetToday(ctx, e.Member, pickedDone, true); err != nil {
		t.Fatal(err)
	}
	loggedYesterday := e.task("Logged yesterday only", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(loggedYesterday, yesterday, "2", "prev"), "ok")

	otherDoing := e.task("Omar doing", 0, e.Other)
	if err := s.SetStatus(ctx, e.Other, otherDoing, "doing"); err != nil {
		t.Fatal(err)
	}

	body := e.page(e.Member, "/hours")
	sheetEnd := strings.Index(body, "Add another task")
	if sheetEnd < 0 {
		t.Fatalf("missing Add another task section")
	}
	sheet := body[:sheetEnd]
	for _, want := range []string{"Today's hours", "Yesterday", "Picked task", "My doing task", "Logged today todo", `value="1:15"`, `value="morning"`} {
		if !strings.Contains(sheet, want) {
			t.Errorf("today's sheet lacks %q", want)
		}
	}
	for _, unwanted := range []string{"Plain todo task", "Picked but done", "Logged yesterday only", "Omar doing"} {
		if strings.Contains(sheet, unwanted) {
			t.Errorf("today's sheet should not show %q", unwanted)
		}
	}

	// Leads see only their own picked/doing/logged tasks on their daily sheet too.
	lead := e.AddManager("Tara Lead", "tara@example.com")
	for _, u := range []*core.User{e.Admin, lead} {
		leadSheet := e.page(u, "/hours")
		leadSheet = leadSheet[:strings.Index(leadSheet, "Add another task")]
		if strings.Contains(leadSheet, "Omar doing") || strings.Contains(leadSheet, "My doing task") {
			t.Errorf("%s daily sheet shows another person's doing task", u.Name)
		}
	}

	// Yesterday shows what was logged yesterday.
	yday := e.page(e.Member, "/hours?day="+yesterday)
	if !strings.Contains(yday, "Logged yesterday only") || !strings.Contains(yday, `value="prev"`) {
		t.Error("yesterday's sheet lacks yesterday's entry")
	}
}

func TestDailySubtasksGroupedUnderParents(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	// Both parent and one subtask in list.
	p1 := e.task("Parent one", 0, e.Member)
	if err := s.SetStatus(ctx, e.Member, p1, "doing"); err != nil {
		t.Fatal(err)
	}
	c1 := e.task("Child picked", p1, e.Member)
	if err := s.SetToday(ctx, e.Member, c1, true); err != nil {
		t.Fatal(err)
	}
	_ = e.task("Child skipped", p1, e.Member)

	// Parent visible, only subtask in list -> linked header, no inputs for parent.
	p2 := e.task("Parent two", 0, e.Member)
	c2 := e.task("Child doing", p2, e.Member)
	if err := s.SetStatus(ctx, e.Member, c2, "doing"); err != nil {
		t.Fatal(err)
	}

	// Parent hidden from Member -> plain text header (no link), subtask editable.
	p3 := e.task("Hidden parent", 0, e.Other)
	c3 := e.task("Member child", p3, e.Member)
	if err := s.SetStatus(ctx, e.Member, c3, "doing"); err != nil {
		t.Fatal(err)
	}

	body := e.page(e.Member, "/hours")
	sheet := body[:strings.Index(body, "Add another task")]
	for _, want := range []string{
		"Parent one", "Child picked",
		`href="/tasks/` + strconv.FormatInt(p2, 10) + `"`, "Parent two", "Child doing",
		core.Key(p3), "Hidden parent", "Member child",
		`name="task_hours_` + strconv.FormatInt(p1, 10) + `"`,
		`name="task_hours_` + strconv.FormatInt(c1, 10) + `"`,
		`name="task_hours_` + strconv.FormatInt(c2, 10) + `"`,
		`name="task_hours_` + strconv.FormatInt(c3, 10) + `"`,
	} {
		if !strings.Contains(sheet, want) {
			t.Errorf("sheet lacks %q", want)
		}
	}
	for _, unwanted := range []string{
		"Child skipped",
		`name="task_hours_` + strconv.FormatInt(p2, 10) + `"`,
		`href="/tasks/` + strconv.FormatInt(p3, 10) + `"`,
	} {
		if strings.Contains(sheet, unwanted) {
			t.Errorf("sheet should not contain %q", unwanted)
		}
	}
	// Parent precedes its subtask in the output.
	if strings.Index(sheet, "Parent one") > strings.Index(sheet, "Child picked") {
		t.Error("Parent one does not precede Child picked")
	}
	if strings.Index(sheet, "Parent two") > strings.Index(sheet, "Child doing") {
		t.Error("Parent two does not precede Child doing")
	}
	if strings.Index(sheet, "Hidden parent") > strings.Index(sheet, "Member child") {
		t.Error("Hidden parent does not precede Member child")
	}
}

func TestDailyOneSaveEditsAddsAndClears(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	t1 := e.task("Task one", 0, e.Member)
	t2 := e.task("Task two", 0, e.Member)
	t3 := e.task("Task three", 0, e.Member)
	if err := s.SetToday(ctx, e.Member, t2, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetToday(ctx, e.Member, t3, true); err != nil {
		t.Fatal(err)
	}

	e.post(e.Member, "/hours", entryForm(t1, today, "1:30", "first"), "ok")
	e.post(e.Member, "/hours", entryForm(t1, today, "0:30", "second"), "ok")
	var e1, e2 string
	rows, err := e.RDB.Query(`SELECT id FROM time_entries WHERE user_id = ? ORDER BY id`, e.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var x int64
		if err := rows.Scan(&x); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, x)
	}
	rows.Close()
	if len(ids) != 2 {
		t.Fatalf("got %d entries", len(ids))
	}
	e1, e2 = strconv.FormatInt(ids[0], 10), strconv.FormatInt(ids[1], 10)

	// One Save: edit e1, delete e2 by clearing hours, log t2, leave t3 blank.
	form := url.Values{
		"day":               {today},
		"entry_id":          {e1, e2},
		"entry_hours_" + e1: {"2"},
		"entry_note_" + e1:  {"updated"},
		"entry_hours_" + e2: {""},
		"entry_note_" + e2:  {"second"},
		"task_id":           {strconv.FormatInt(t2, 10), strconv.FormatInt(t3, 10)},
		"task_hours_" + strconv.FormatInt(t2, 10): {"0:45"},
		"task_note_" + strconv.FormatInt(t2, 10):  {"picked work"},
		"task_hours_" + strconv.FormatInt(t3, 10): {""},
		"task_note_" + strconv.FormatInt(t3, 10):  {""},
	}
	res := e.Post(e.Member, "/hours/day", form)
	kind, msg := flash(t, res)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/hours?day="+today || kind != "ok" || !strings.Contains(msg, "2h 45m") {
		t.Fatalf("saveDay: %d %q %q %q", res.Code, res.Header().Get("Location"), kind, msg)
	}
	if got := e.minutes(e.Member); got != 165 {
		t.Fatalf("minutes = %d, want 165", got)
	}
	if n := e.count(`SELECT count(*) FROM time_entries WHERE user_id = ? AND task_id = ?`, e.Member.ID, t1); n != 1 {
		t.Errorf("cleared entry was not deleted: t1 has %d entries", n)
	}
	var gotMin int
	var gotNote string
	if err := e.RDB.QueryRow(`SELECT minutes, note FROM time_entries WHERE id = ?`, ids[0]).Scan(&gotMin, &gotNote); err != nil {
		t.Fatal(err)
	}
	if gotMin != 120 || gotNote != "updated" {
		t.Errorf("edited entry = (%d, %q)", gotMin, gotNote)
	}

	// Swapping hours up to 24h in one Save succeeds even when one grows first.
	t4 := e.task("Task four", 0, e.Member)
	if err := s.SetToday(ctx, e.Member, t4, true); err != nil {
		t.Fatal(err)
	}
	// Make e1 = 14h and t2 = 10h on yesterday.
	yday := "2026-01-13"
	e.post(e.Member, "/hours", entryForm(t1, yday, "14", ""), "ok")
	e.post(e.Member, "/hours", entryForm(t2, yday, "10", ""), "ok")
	y1 := strconv.Itoa(e.count(`SELECT min(id) FROM time_entries WHERE day = ?`, yday))
	y2 := strconv.Itoa(e.count(`SELECT max(id) FROM time_entries WHERE day = ?`, yday))
	e.post(e.Member, "/hours/day", url.Values{
		"day":               {yday},
		"entry_id":          {y1, y2},
		"entry_hours_" + y1: {"10"},
		"entry_note_" + y1:  {"swapped"},
		"entry_hours_" + y2: {"14"},
		"entry_note_" + y2:  {"swapped"},
	}, "ok")
	if got := e.count(`SELECT sum(minutes) FROM time_entries WHERE day = ?`, yday); got != 24*60 {
		t.Fatalf("swapped day minutes = %d", got)
	}
}

func TestDailyOneSaveValidationAndAtomicity(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	t1 := e.task("First", 0, e.Member)
	t2 := e.task("Second", 0, e.Member)
	if err := s.SetToday(ctx, e.Member, t2, true); err != nil {
		t.Fatal(err)
	}
	e.post(e.Member, "/hours", entryForm(t1, today, "1", "before"), "ok")
	eid := strconv.Itoa(e.count(`SELECT id FROM time_entries`))
	t2s := strconv.FormatInt(t2, 10)

	// Bad hours on t2 rolls back edit on e1 and preserves every typed value.
	res := e.Post(e.Member, "/hours/day", url.Values{
		"day":                {today},
		"entry_id":           {eid},
		"entry_hours_" + eid: {"2"},
		"entry_note_" + eid:  {"edited-note"},
		"task_id":            {t2s},
		"task_hours_" + t2s:  {"nope"},
		"task_note_" + t2s:   {"kept-note"},
	})
	shows(t, res, "Write hours like", `value="2"`, `value="edited-note"`, `value="nope"`, `value="kept-note"`)
	if got := e.minutes(e.Member); got != 60 {
		t.Fatalf("minutes changed to %d after rollback", got)
	}

	// Note without hours on a new task is refused and keeps the note.
	shows(t, e.Post(e.Member, "/hours/day", url.Values{
		"day":               {today},
		"task_id":           {t2s},
		"task_hours_" + t2s: {""},
		"task_note_" + t2s:  {"forgot hours"},
	}), "Enter hours for", `value="forgot hours"`)

	// Over 24h in one Save rolls back cleanly.
	shows(t, e.Post(e.Member, "/hours/day", url.Values{
		"day":                {today},
		"entry_id":           {eid},
		"entry_hours_" + eid: {"15"},
		"task_id":            {t2s},
		"task_hours_" + t2s:  {"10"},
	}), "24 hours", `value="15"`, `value="10"`)
	if got := e.minutes(e.Member); got != 60 {
		t.Fatalf("minutes changed to %d after 24h rollback", got)
	}

	// Future day is refused.
	shows(t, e.Post(e.Member, "/hours/day", url.Values{
		"day":               {"2026-01-15"},
		"task_id":           {t2s},
		"task_hours_" + t2s: {"1"},
	}), "has not happened")

	// Bad day is refused.
	shows(t, e.Post(e.Member, "/hours/day", url.Values{"day": {"nonsense"}}), "Choose a day.")
}

func TestDailyDayLimitHoldsUnderConcurrency(t *testing.T) {
	e := setup(t)
	reqs := make([]*http.Request, 8)
	for i := range reqs {
		id := e.task("Rush "+strconv.Itoa(i), 0, e.Member)
		tid := strconv.FormatInt(id, 10)
		f := url.Values{"day": {today}, "task_id": {tid}, "task_hours_" + tid: {"7"}}
		reqs[i] = e.Request(e.Member, http.MethodPost, "/hours/day", strings.NewReader(f.Encode()))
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
	if got := e.minutes(e.Member); got != 3*7*60 {
		t.Fatalf("minutes = %d, want 1260", got)
	}
}

func TestDailyStaleSheetSkipsUnchangedAndRefusesDuplicates(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	t1 := e.task("Task one", 0, e.Member)
	t2 := e.task("Task two", 0, e.Member)
	t3 := e.task("Task three", 0, e.Member)
	if err := s.SetToday(ctx, e.Member, t3, true); err != nil {
		t.Fatal(err)
	}
	e.post(e.Member, "/hours", entryForm(t1, today, "1", "initial-one"), "ok")
	e.post(e.Member, "/hours", entryForm(t2, today, "2", "initial-two"), "ok")
	e1 := strconv.Itoa(e.count(`SELECT min(id) FROM time_entries WHERE user_id = ?`, e.Member.ID))
	e2 := strconv.Itoa(e.count(`SELECT max(id) FROM time_entries WHERE user_id = ?`, e.Member.ID))

	// Rendered page posts was_entry_hours_* and was_entry_note_*.
	page := e.page(e.Member, "/hours")
	for _, want := range []string{
		`name="was_entry_hours_` + e1 + `" value="1"`,
		`name="was_entry_note_` + e1 + `" value="initial-one"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("day page lacks %q", want)
		}
	}

	// Meanwhile in another tab, e1 is updated to 4h "newer-one" and t3 is logged for 1:30.
	if _, err := e.DB.Exec(`UPDATE time_entries SET minutes = 240, note = 'newer-one' WHERE id = ?`, e1); err != nil {
		t.Fatal(err)
	}
	e.post(e.Member, "/hours", entryForm(t3, today, "1:30", "tab2"), "ok")

	// 1. Stale sheet edits e2 only, leaving e1 untouched: e1 is skipped and NOT reverted to 1h.
	e.post(e.Member, "/hours/day", url.Values{
		"day":                   {today},
		"entry_id":              {e1, e2},
		"was_entry_hours_" + e1: {"1"},
		"was_entry_note_" + e1:  {"initial-one"},
		"entry_hours_" + e1:     {"1"},
		"entry_note_" + e1:      {"initial-one"},
		"was_entry_hours_" + e2: {"2"},
		"was_entry_note_" + e2:  {"initial-two"},
		"entry_hours_" + e2:     {"2:30"},
		"entry_note_" + e2:      {"edited-two"},
		"task_id":               {strconv.FormatInt(t3, 10)},
		"task_hours_" + strconv.FormatInt(t3, 10): {""},
		"task_note_" + strconv.FormatInt(t3, 10):  {""},
	}, "ok")
	var m1, m2 int
	var n1, n2 string
	_ = e.RDB.QueryRow(`SELECT minutes, note FROM time_entries WHERE id = ?`, e1).Scan(&m1, &n1)
	_ = e.RDB.QueryRow(`SELECT minutes, note FROM time_entries WHERE id = ?`, e2).Scan(&m2, &n2)
	if m1 != 240 || n1 != "newer-one" {
		t.Errorf("unchanged stale row reverted e1 to (%d, %q)", m1, n1)
	}
	if m2 != 150 || n2 != "edited-two" {
		t.Errorf("e2 not updated: (%d, %q)", m2, n2)
	}

	// 2. Stale sheet tries to insert a new row for t3 (already logged in tab 2): refused, no duplicate.
	t3s := strconv.FormatInt(t3, 10)
	shows(t, e.Post(e.Member, "/hours/day", url.Values{
		"day":               {today},
		"task_id":           {t3s},
		"task_hours_" + t3s: {"1"},
		"task_note_" + t3s:  {"dup"},
	}), "already logged on that day")
	if got := e.count(`SELECT count(*) FROM time_entries WHERE user_id = ? AND task_id = ? AND day = ?`, e.Member.ID, t3, today); got != 1 {
		t.Errorf("duplicate entry inserted for t3: count=%d", got)
	}

	// 3. Stale sheet tries to edit e1 using old was_entry_* after tab 2 changed e1: refused.
	shows(t, e.Post(e.Member, "/hours/day", url.Values{
		"day":                   {today},
		"entry_id":              {e1},
		"was_entry_hours_" + e1: {"1"},
		"was_entry_note_" + e1:  {"initial-one"},
		"entry_hours_" + e1:     {"3"},
		"entry_note_" + e1:      {"stale-overwrite"},
	}), "changed since you opened this page")
	_ = e.RDB.QueryRow(`SELECT minutes, note FROM time_entries WHERE id = ?`, e1).Scan(&m1, &n1)
	if m1 != 240 || n1 != "newer-one" {
		t.Errorf("stale edit overwrote e1: (%d, %q)", m1, n1)
	}

	// 4. Concurrent identical submissions for the same unlogged task only insert once.
	t4 := e.task("Task four", 0, e.Member)
	t4s := strconv.FormatInt(t4, 10)
	reqs := make([]*http.Request, 6)
	for i := range reqs {
		f := url.Values{"day": {today}, "task_id": {t4s}, "task_hours_" + t4s: {"1"}}
		reqs[i] = e.Request(e.Member, http.MethodPost, "/hours/day", strings.NewReader(f.Encode()))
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
	if got := e.count(`SELECT count(*) FROM time_entries WHERE user_id = ? AND task_id = ? AND day = ?`, e.Member.ID, t4, today); got != 1 {
		t.Errorf("concurrent same-task day save inserted %d rows, want 1", got)
	}
}

func TestDailyAnotherTaskPickerIsOwnTasksOnly(t *testing.T) {
	e := setup(t)
	lead := e.AddManager("Tara Lead", "tara@example.com")
	mine := e.task("Mine only", 0, e.Member)
	_ = e.task("Omar only", 0, e.Other)
	_ = e.task("Lead only", 0, lead)
	// Task created by Member but assigned to Other is not Member's own task.
	if _, err := store.New(e.App).Create(context.Background(), e.Member, store.NewTask{
		Title: "Given to Omar", Assignees: []int64{e.Other.ID},
	}); err != nil {
		t.Fatal(err)
	}

	mSel := selectHTML(t, e.page(e.Member, "/hours"))
	if !strings.Contains(mSel, "Mine only") {
		t.Error("member picker lacks own task")
	}
	for _, other := range []string{"Omar only", "Lead only", "Given to Omar"} {
		if strings.Contains(mSel, other) {
			t.Errorf("member picker shows %q", other)
		}
	}

	// Leads also see only their own tasks in the picker.
	for _, u := range []*core.User{e.Admin, lead} {
		sel := selectHTML(t, e.page(u, "/hours"))
		if strings.Contains(sel, "Mine only") || strings.Contains(sel, "Omar only") {
			t.Errorf("%s picker leaks other people's tasks", u.Name)
		}
	}
	if !strings.Contains(selectHTML(t, e.page(lead, "/hours")), "Lead only") {
		t.Error("lead picker lacks lead's own task")
	}

	// Adding via "Add another task" from the daily view keeps the user on the day.
	f := entryForm(mine, today, "1:15", "added from picker")
	f.Set("next", "/hours?day="+today)
	res := e.Post(e.Member, "/hours", f)
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/hours?day="+today {
		t.Fatalf("add from day: %d %q", res.Code, res.Header().Get("Location"))
	}

	// Validation failure from daily view re-renders daily view with typed values.
	bad := entryForm(mine, today, "bad", "keep-me")
	bad.Set("next", "/hours?day="+today)
	shows(t, e.Post(e.Member, "/hours", bad), "Today's hours", "Write hours like", `value="bad"`, `value="keep-me"`)
}

func TestDailyYesterdayWeekViewAndSubmit(t *testing.T) {
	e := setup(t)
	id := e.task("Daily job", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(id, "2026-01-13", "2", "tue"), "ok")

	tBody := e.page(e.Member, "/hours")
	if !strings.Contains(tBody, `/hours?day=2026-01-13`) || !strings.Contains(tBody, `/hours?week=`+week) {
		t.Error("today lacks yesterday or week links")
	}

	yBody := e.page(e.Member, "/hours?day=2026-01-13")
	for _, want := range []string{"Tue 13 Jan", `/hours?day=2026-01-12`, `/hours?day=2026-01-14`, `href="/hours">Today</a>`, "tue"} {
		if !strings.Contains(yBody, want) {
			t.Errorf("yesterday page lacks %q", want)
		}
	}

	// Removing from daily view with next stays on that day.
	eid := strconv.Itoa(e.count(`SELECT id FROM time_entries`))
	res := e.Post(e.Member, "/hours/"+eid+"/delete", url.Values{"next": {"/hours?day=2026-01-13"}})
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/hours?day=2026-01-13" {
		t.Fatalf("remove from day: %d %q", res.Code, res.Header().Get("Location"))
	}

	// Re-add, submit from daily view, verify locked.
	e.post(e.Member, "/hours", entryForm(id, today, "3", "wed"), "ok")
	sub := e.Post(e.Member, "/hours/submit", url.Values{"week": {week}, "next": {"/hours?day=" + today}})
	if sub.Code != http.StatusSeeOther || sub.Header().Get("Location") != "/hours?day="+today {
		t.Fatalf("submit from day: %d %q", sub.Code, sub.Header().Get("Location"))
	}
	lockedPage := e.page(e.Member, "/hours")
	if !strings.Contains(lockedPage, "This week is locked") || strings.Contains(lockedPage, `action="/hours/day"`) || strings.Contains(lockedPage, "Submit week") {
		t.Error("locked daily page still offers edits or submit")
	}
	e.post(e.Member, "/hours/day", url.Values{"day": {today}, "task_id": {strconv.FormatInt(id, 10)}, "task_hours_" + strconv.FormatInt(id, 10): {"1"}}, "error")

	// Future day is read-only.
	fut := e.page(e.Member, "/hours?day=2026-01-22")
	if !strings.Contains(fut, "not happened yet") || strings.Contains(fut, `action="/hours/day"`) {
		t.Error("future day allows edits")
	}
	// Bad ?day= falls back to today.
	if badDay := e.page(e.Member, "/hours?day=nonsense"); !strings.Contains(badDay, "Today's hours") {
		t.Error("bad day did not fall back to today")
	}
	// ?view=week opens week view.
	if wk := e.page(e.Member, "/hours?view=week"); !strings.Contains(wk, "My entries") {
		t.Error("?view=week did not open week view")
	}
}

func TestDailyPermissions(t *testing.T) {
	e := setup(t)
	s := store.New(e.App)
	ctx := context.Background()

	// Signed out.
	if res := e.Get(nil, "/hours"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out GET /hours: %d", res.Code)
	}
	if res := e.Post(nil, "/hours/day", url.Values{"day": {today}}); res.Code != http.StatusSeeOther {
		t.Errorf("signed out POST /hours/day: %d", res.Code)
	}

	otherTask := e.task("Omar secret", 0, e.Other)
	e.post(e.Other, "/hours", entryForm(otherTask, today, "2", "omar-note"), "ok")
	otherEntry := strconv.Itoa(e.count(`SELECT id FROM time_entries WHERE user_id = ?`, e.Other.ID))

	// Member cannot edit Other's entry or log on Other's task.
	if res := e.Post(e.Member, "/hours/day", url.Values{
		"day": {today}, "entry_id": {otherEntry}, "entry_hours_" + otherEntry: {"5"}, "entry_note_" + otherEntry: {"hacked"},
	}); res.Code != http.StatusNotFound {
		t.Errorf("editing other's entry: %d, want 404", res.Code)
	}
	if res := e.Post(e.Member, "/hours/day", url.Values{
		"day": {today}, "entry_id": {otherEntry}, "entry_hours_" + otherEntry: {""},
	}); res.Code != http.StatusNotFound {
		t.Errorf("deleting other's entry: %d, want 404", res.Code)
	}
	if res := e.Post(e.Member, "/hours/day", url.Values{
		"day": {today}, "task_id": {strconv.FormatInt(otherTask, 10)},
		"task_hours_" + strconv.FormatInt(otherTask, 10): {"1"},
	}); res.Code != http.StatusNotFound {
		t.Errorf("logging on hidden task: %d, want 404", res.Code)
	}
	if got := e.minutes(e.Other); got != 120 {
		t.Fatalf("other's minutes changed to %d", got)
	}

	// Member cannot edit own entry from yesterday while claiming day=today.
	myTask := e.task("Member task", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(myTask, "2026-01-13", "1", "yday"), "ok")
	yEntry := strconv.Itoa(e.count(`SELECT id FROM time_entries WHERE user_id = ?`, e.Member.ID))
	if res := e.Post(e.Member, "/hours/day", url.Values{
		"day": {today}, "entry_id": {yEntry}, "entry_hours_" + yEntry: {"4"},
	}); res.Code != http.StatusNotFound {
		t.Errorf("cross-day entry edit: %d, want 404", res.Code)
	}

	// Member loses visibility to a task they already logged on today:
	// daily view hides task title/key and disables editing, allows Remove.
	shared := e.task("Shared briefly", 0, e.Member, e.Other)
	e.post(e.Member, "/hours", entryForm(shared, today, "1", "my-private-note"), "ok")
	lostEntry := strconv.Itoa(e.count(`SELECT max(id) FROM time_entries WHERE user_id = ?`, e.Member.ID))
	if err := s.Update(ctx, e.Admin, shared, store.Patch{Assignees: new([]int64{e.Other.ID})}); err != nil {
		t.Fatal(err)
	}

	body := e.page(e.Member, "/hours")
	if strings.Contains(body, "Shared briefly") || strings.Contains(body, core.Key(shared)) || strings.Contains(body, `name="entry_hours_`+lostEntry) {
		t.Error("daily view leaks or offers edit on a hidden task")
	}
	if !strings.Contains(body, "my-private-note") || !strings.Contains(body, "no longer shared") {
		t.Error("daily view hides own entry metadata")
	}
	// Crafted edit to lost task entry is 404; blank task_id from a stale form does not block saving another task.
	if res := e.Post(e.Member, "/hours/day", url.Values{
		"day": {today}, "entry_id": {lostEntry}, "entry_hours_" + lostEntry: {"3"},
	}); res.Code != http.StatusNotFound {
		t.Errorf("editing lost task entry: %d, want 404", res.Code)
	}
	e.post(e.Member, "/hours/day", url.Values{
		"day":     {today},
		"task_id": {strconv.FormatInt(shared, 10), strconv.FormatInt(myTask, 10)},
		"task_hours_" + strconv.FormatInt(shared, 10): {""},
		"task_hours_" + strconv.FormatInt(myTask, 10): {"0:30"},
	}, "ok")
}

func TestDailySheetScript(t *testing.T) {
	e := setup(t)
	if res := e.Get(nil, "/static/hours/hours.js"); res.Code != http.StatusOK {
		t.Fatalf("/static/hours/hours.js: %d", res.Code)
	}
	if body := e.page(e.Member, "/hours"); !strings.Contains(body, "/static/hours/hours.js?v=") {
		t.Error("daily hours page lacks hours.js")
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
async function run(saveStatus) {
  let fetches = 0, submitted = 0, alerted = "";
  const input = { type: "text", name: "task_hours_1", value: "2", defaultValue: "" };
  const sheet = {
    method: "post",
    getAttribute: (n) => (n === "action" ? "/hours/day" : null),
    querySelectorAll: () => [input],
    querySelector: () => null,
    submit() {},
  };
  const addForm = {
    method: "post",
    getAttribute: (n) => (n === "action" ? "/hours" : null),
    submit() { submitted++; },
  };
  const box = { textContent: "", setAttribute() {} };
  const main = {
    querySelector: (s) => (s === "[data-hours-sheet-error]" ? box : null),
    prepend() {},
  };
  const doc = Object.assign(target(), {
    querySelector: (s) => (s === "form.hours-sheet" ? sheet : null),
    getElementById: (id) => (id === "main" ? main : null),
    createElement: () => box,
  });
  const win = Object.assign(target(), {
    confirm: () => true,
    DOMParser: function () {
      this.parseFromString = () => ({ querySelector: () => ({ textContent: "Bad hours" }) });
    },
    fetch: true,
    scrollTo() {},
  });
  vm.runInNewContext(fs.readFileSync("static/hours.js", "utf8"), {
    document: doc,
    window: win,
    DOMParser: win.DOMParser,
    FormData: function () { return [["day", "2026-01-14"]]; },
    URLSearchParams,
    fetch: async () => { fetches++; return { ok: saveStatus < 400, status: saveStatus, text: async () => "<main></main>" }; },
  });
  const unload = { defaultPrevented: false, returnValue: undefined, preventDefault() { this.defaultPrevented = true; } };
  win.emit("beforeunload", unload);
  assert(unload.defaultPrevented, "beforeunload must warn when sheet has unsaved edits");

  let prevented = false, stopped = false;
  doc.emit("submit", {
    target: addForm, submitter: null, defaultPrevented: false,
    preventDefault() { prevented = true; }, stopPropagation() { stopped = true; },
  });
  assert(prevented && stopped, "dirty sheet intercepts Add");
  await new Promise((r) => setTimeout(r, 20));
  assert.strictEqual(fetches, 1, "sheet must be saved first");
  if (saveStatus < 400) {
    assert.strictEqual(submitted, 1, "Add runs after sheet saves");
  } else {
    assert.strictEqual(submitted, 0, "Add must not run when sheet save fails");
    assert.strictEqual(box.textContent, "Bad hours", "clear error must be shown");
  }
  alerted = box.textContent;
  return alerted;
}
run(200).then(() => run(400)).catch((e) => { console.error(e); process.exit(1); });
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
