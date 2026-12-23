package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/inbox"
	"updesk/internal/store"
)

func setup(t *testing.T) *coretest.Env {
	t.Helper()
	e := coretest.New(t)
	e.SetNow(time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC))
	inbox.Register(e.App)
	return e
}

func TestInboxPermissionsVisibilityAndRead(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	st := store.New(e.App)

	// Signed-out requests are redirected to sign in.
	if res := e.Get(nil, "/inbox"); res.Code != http.StatusSeeOther {
		t.Errorf("signed out GET /inbox: %d", res.Code)
	}
	if res := e.Post(nil, "/inbox/read-all", nil); res.Code != http.StatusSeeOther {
		t.Errorf("signed out POST /inbox/read-all: %d", res.Code)
	}

	// Admin creates a task assigned to Member -> Member gets task_assigned.
	taskID, err := st.Create(ctx, e.Admin, store.NewTask{
		Title:     "Secret launch plan",
		Assignees: []int64{e.Member.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Admin also creates a comment mentioning @omar (Wait: Omar cannot see the task, so Omar gets nothing)
	// and Member gets a comment notification? Actually let's test Admin commenting "@mira".
	if _, err := st.AddComment(ctx, e.Admin, taskID, "Checking @mira and @omar"); err != nil {
		t.Fatal(err)
	}

	// Member sees both items and the bell count of 2; Other sees 0 and empty inbox.
	miraPage := e.Get(e.Member, "/inbox")
	if miraPage.Code != http.StatusOK {
		t.Fatalf("GET /inbox: %d", miraPage.Code)
	}
	miraHTML := miraPage.Body.String()
	for _, want := range []string{
		`<span class="bell-count">2</span>`,
		`aria-current="page"`,
		"Secret launch plan",
		fmt.Sprintf(`/tasks/%d`, taskID),
		fmt.Sprintf(`/tasks/%d#comments`, taskID),
		"Mark all read",
	} {
		if !strings.Contains(miraHTML, want) {
			t.Errorf("member inbox lacks %q", want)
		}
	}

	otherPage := e.Get(e.Other, "/inbox")
	otherHTML := otherPage.Body.String()
	if strings.Contains(otherHTML, "bell-count") || strings.Contains(otherHTML, "Secret launch plan") || !strings.Contains(otherHTML, "All caught up") {
		t.Errorf("other inbox leaked or non-empty: %s", otherHTML)
	}

	// Admin reassigns the task away from Member to Other.
	// Member can NO LONGER see the task, so its title and link must disappear from Member's inbox!
	if err := st.Update(ctx, e.Admin, taskID, store.Patch{Owner: &e.Other.ID}); err != nil {
		t.Fatal(err)
	}
	miraAfter := e.Get(e.Member, "/inbox").Body.String()
	if strings.Contains(miraAfter, "Secret launch plan") {
		t.Fatal("inbox leaked title of a task the member can no longer see")
	}
	if strings.Contains(miraAfter, fmt.Sprintf(`href="/tasks/%d`, taskID)) {
		t.Fatal("inbox linked to a task the member can no longer see")
	}
	if !strings.Contains(miraAfter, "a task no longer shared with you") {
		t.Error("expected hidden task fallback text")
	}

	// Other now has 1 unread item for the assignment.
	var otherItemID int64
	if err := e.RDB.QueryRow(`SELECT id FROM inbox WHERE user_id = ?`, e.Other.ID).Scan(&otherItemID); err != nil {
		t.Fatal(err)
	}
	// Member cannot mark Other's item as read (404, and item stays unread).
	if res := e.Post(e.Member, "/inbox/"+strconv.FormatInt(otherItemID, 10)+"/read", nil); res.Code != http.StatusNotFound {
		t.Errorf("member marking other's item: %d, want 404", res.Code)
	}
	var otherRead string
	_ = e.RDB.QueryRow(`SELECT COALESCE(read_at,'') FROM inbox WHERE id = ?`, otherItemID).Scan(&otherRead)
	if otherRead != "" {
		t.Error("member marked other's item as read")
	}

	// Invalid IDs return 404.
	if res := e.Post(e.Member, "/inbox/0/read", nil); res.Code != http.StatusNotFound {
		t.Errorf("id 0: %d", res.Code)
	}
	if res := e.Post(e.Member, "/inbox/abc/read", nil); res.Code != http.StatusNotFound {
		t.Errorf("id abc: %d", res.Code)
	}

	// Member marks one item read, then marks all read.
	var firstMira int64
	if err := e.RDB.QueryRow(`SELECT min(id) FROM inbox WHERE user_id = ?`, e.Member.ID).Scan(&firstMira); err != nil {
		t.Fatal(err)
	}
	res := e.Post(e.Member, "/inbox/"+strconv.FormatInt(firstMira, 10)+"/read", url.Values{"next": {"/inbox"}})
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/inbox" {
		t.Fatalf("read one: %d %s", res.Code, res.Header().Get("Location"))
	}
	if !strings.Contains(e.Get(e.Member, "/inbox").Body.String(), `<span class="bell-count">1</span>`) {
		t.Error("bell count did not drop to 1")
	}

	// Mark all read clears Member's remaining item but leaves Other's item unread.
	res = e.Post(e.Member, "/inbox/read-all", url.Values{"next": {"//evil.example.com"}})
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/" {
		t.Fatalf("read-all safe next: %d %s", res.Code, res.Header().Get("Location"))
	}
	miraDone := e.Get(e.Member, "/inbox").Body.String()
	if strings.Contains(miraDone, "bell-count") || strings.Contains(miraDone, "Mark all read") {
		t.Error("member still has unread badge or Mark all read button")
	}
	if !strings.Contains(e.Get(e.Other, "/inbox").Body.String(), `<span class="bell-count">1</span>`) {
		t.Error("member's read-all affected other user")
	}
}

func TestInboxAllEventKindsAndPagination(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	now := core.Stamp(e.Now())

	// Seed a leave request, a notice, and a task.
	res, err := e.DB.Exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, reason, created_at)
		VALUES (?, 'sick', '2026-12-25', '2026-12-26', 'private-fever', ?)`, e.Member.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	leaveID, _ := res.LastInsertId()

	res, err = e.DB.Exec(`INSERT INTO notices (title, body, created_by, created_at, updated_at)
		VALUES ('Year end schedule', 'Details', ?, ?, ?)`, e.Admin.ID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	noticeID, _ := res.LastInsertId()

	taskID, err := store.New(e.App).Create(ctx, e.Admin, store.NewTask{
		Title:     "Print signs",
		Assignees: []int64{e.Member.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Insert all remaining kinds for Member and Admin to verify rendering & links.
	for _, item := range []core.InboxItem{
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "task_comment", TaskID: taskID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "task_mention", TaskID: taskID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "leave_approved", LeaveID: leaveID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "leave_rejected", LeaveID: leaveID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "hours_approved", WeekStart: "2026-12-21", WeekUser: e.Member.ID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "hours_rejected", WeekStart: "2026-12-21", WeekUser: e.Member.ID},
		{UserID: e.Member.ID, ActorID: e.Admin.ID, Kind: "notice", NoticeID: noticeID},
		{UserID: e.Admin.ID, ActorID: e.Member.ID, Kind: "leave_asked", LeaveID: leaveID},
		{UserID: e.Admin.ID, ActorID: e.Member.ID, Kind: "hours_submitted", WeekStart: "2026-12-21", WeekUser: e.Member.ID},
	} {
		if _, err := e.DB.Exec(`INSERT INTO inbox
			(user_id, actor_id, kind, task_id, leave_id, notice_id, week_start, week_user, created_at)
			VALUES (?,?,?,?,?,?,?,?,?)`,
			item.UserID, item.ActorID, item.Kind,
			nullZero(item.TaskID), nullZero(item.LeaveID), nullZero(item.NoticeID),
			nullStr(item.WeekStart), nullZero(item.WeekUser), now); err != nil {
			t.Fatal(err)
		}
	}

	miraHTML := e.Get(e.Member, "/inbox").Body.String()
	for _, want := range []string{
		fmt.Sprintf(`href="/tasks/%d"`, taskID),
		fmt.Sprintf(`href="/tasks/%d#comments"`, taskID),
		`href="/leave"`,
		"25 Dec to 26 Dec",
		`href="/hours?week=2026-12-21"`,
		`href="/notices"`,
		"Year end schedule",
	} {
		if !strings.Contains(miraHTML, want) {
			t.Errorf("member inbox lacks %q", want)
		}
	}
	if strings.Contains(miraHTML, "private-fever") || strings.Contains(miraHTML, "sick") {
		t.Error("inbox leaked leave reason or kind")
	}

	adminHTML := e.Get(e.Admin, "/inbox").Body.String()
	for _, want := range []string{
		`href="/leave/approvals"`,
		"25 Dec to 26 Dec",
		fmt.Sprintf(`href="/hours/approvals/%d/2026-12-21"`, e.Member.ID),
	} {
		if !strings.Contains(adminHTML, want) {
			t.Errorf("admin inbox lacks %q", want)
		}
	}
	if strings.Contains(adminHTML, "private-fever") || strings.Contains(adminHTML, "sick") {
		t.Error("admin inbox leaked leave reason or kind")
	}

	// Pagination & 99+ cap.
	for range 95 {
		if _, err := e.DB.Exec(`INSERT INTO inbox (user_id, actor_id, kind, notice_id, created_at)
			VALUES (?,?,?,?,?)`, e.Member.ID, e.Admin.ID, "notice", noticeID, now); err != nil {
			t.Fatal(err)
		}
	}
	p1 := e.Get(e.Member, "/inbox").Body.String()
	if !strings.Contains(p1, `<span class="bell-count">99+</span>`) || !strings.Contains(p1, "page=2") {
		t.Error("expected 99+ badge and pagination link")
	}
	p2 := e.Get(e.Member, "/inbox?page=2").Body.String()
	if !strings.Contains(p2, "Print signs") && !strings.Contains(p2, "Year end schedule") {
		t.Error("page 2 missing older items")
	}
}

func nullZero(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func TestInboxDemotedManagerHidesUnapprovedLeaveDates(t *testing.T) {
	e := setup(t)
	now := core.Stamp(e.Now())
	mgr := e.AddManager("Tara Lead", "tara@example.com")

	addLeave := func(userID int64, status, start, end string) int64 {
		res, err := e.DB.Exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, reason, status, created_at)
			VALUES (?, 'casual', ?, ?, 'private-reason', ?, ?)`, userID, start, end, status, now)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if _, err := e.DB.Exec(`INSERT INTO inbox (user_id, actor_id, kind, leave_id, created_at)
			VALUES (?, ?, 'leave_asked', ?, ?)`, mgr.ID, userID, id, now); err != nil {
			t.Fatal(err)
		}
		return id
	}

	addLeave(e.Member.ID, "pending", "2026-12-25", "2026-12-26")
	addLeave(e.Member.ID, "rejected", "2026-12-28", "2026-12-29")
	addLeave(e.Other.ID, "approved", "2026-12-30", "2026-12-31")
	// Own leave request owned by mgr.
	res, err := e.DB.Exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, reason, status, created_at)
		VALUES (?, 'sick', '2026-12-21', '2026-12-22', 'self', 'rejected', ?)`, mgr.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	ownID, _ := res.LastInsertId()
	if _, err := e.DB.Exec(`INSERT INTO inbox (user_id, actor_id, kind, leave_id, created_at)
		VALUES (?, ?, 'leave_rejected', ?, ?)`, mgr.ID, e.Admin.ID, ownID, now); err != nil {
		t.Fatal(err)
	}

	// While a team manager, mgr sees all dates.
	before := e.Get(mgr, "/inbox").Body.String()
	for _, want := range []string{"25 Dec to 26 Dec", "28 Dec to 29 Dec", "30 Dec to 31 Dec", "21 Dec to 22 Dec"} {
		if !strings.Contains(before, want) {
			t.Fatalf("manager before demotion lacks %q", want)
		}
	}

	// Demote mgr to member.
	if _, err := e.DB.Exec(`UPDATE users SET is_manager = 0 WHERE id = ?`, mgr.ID); err != nil {
		t.Fatal(err)
	}
	mgr.IsManager = false

	after := e.Get(mgr, "/inbox").Body.String()
	for _, secret := range []string{"25 Dec to 26 Dec", "28 Dec to 29 Dec"} {
		if strings.Contains(after, secret) {
			t.Errorf("demoted manager still saw unapproved leave dates %q", secret)
		}
	}
	for _, allowed := range []string{"30 Dec to 31 Dec", "21 Dec to 22 Dec"} {
		if !strings.Contains(after, allowed) {
			t.Errorf("demoted manager lost allowed leave dates %q", allowed)
		}
	}
}

func TestInboxLinkMarksReadViaPost(t *testing.T) {
	e := setup(t)
	if res := e.Get(nil, "/static/inbox/inbox.js"); res.Code != http.StatusOK {
		t.Fatalf("/static/inbox/inbox.js: %d", res.Code)
	}
	if body := e.Get(e.Member, "/inbox").Body.String(); !strings.Contains(body, "/static/inbox/inbox.js?v=") {
		t.Error("inbox page lacks inbox.js")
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
async function run() {
  const calls = [];
  let assigned = "";
  const readForm = { getAttribute: (n) => (n === "action" ? "/inbox/7/read" : null), removed: false, remove() { this.removed = true; } };
  const row = {
    classList: { set: new Set(["is-unread"]), remove(c) { this.set.delete(c); } },
    querySelector: (s) => (s.includes("/read") ? readForm : null),
  };
  const link = {
    href: "https://updesk.example.com/leave",
    closest: (s) => (s.includes("a[href]") ? link : s.includes(".inbox-row") ? row : null),
  };
  const badge = { textContent: "1", removed: false, remove() { this.removed = true; } };
  const bell = {
    classList: { remove() {} },
    querySelector: () => badge,
    setAttribute() {},
  };
  const doc = Object.assign(target(), {
    querySelector: (s) => (s === ".toolbar .bell" ? bell : null),
  });
  vm.runInNewContext(fs.readFileSync("static/inbox.js", "utf8"), {
    document: doc,
    location: { assign(u) { assigned = u; } },
    FormData: function () { return [["next", "/inbox"]]; },
    URLSearchParams,
    fetch: async (url, opts) => { calls.push({ url, method: opts.method, keepalive: opts.keepalive }); return { ok: true }; },
  });
  let prevented = false;
  doc.emit("click", { button: 0, defaultPrevented: false, target: link, preventDefault() { prevented = true; } });
  assert(prevented, "normal click awaits POST read before navigating");
  await new Promise((r) => setTimeout(r, 20));
  assert.deepStrictEqual(calls, [{ url: "/inbox/7/read", method: "POST", keepalive: true }]);
  assert.strictEqual(assigned, "https://updesk.example.com/leave");

  // When panel already prevented navigation, row & bell update in place and POST still fires.
  doc.emit("click", { button: 0, defaultPrevented: true, target: link, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 20));
  assert.strictEqual(calls.length, 2);
  assert(!row.classList.set.has("is-unread"));
  assert(readForm.removed);
  assert(badge.removed);
}
run().catch((e) => { console.error(e); process.exit(1); });
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
