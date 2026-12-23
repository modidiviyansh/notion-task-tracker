package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func inboxKinds(t *testing.T, f *fixture, userID int64) []string {
	t.Helper()
	rows, err := f.RDB.Query(`SELECT kind FROM inbox WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

func TestInboxNotificationsAndRollback(t *testing.T) {
	f := setup(t)

	// Self-assigned creation creates no inbox notification.
	selfID := f.create(f.Member, NewTask{Title: "My own task"})
	if got := inboxKinds(t, f, f.Member.ID); len(got) != 0 {
		t.Errorf("self-assigned created notification: %v", got)
	}
	if len(f.Chats()) != 0 {
		t.Errorf("non-urgent task sent chat: %v", f.Chats())
	}

	// Creating an urgent task assigned to Member & Admin notifies Member (not Admin themselves) and posts to Chat.
	urgentID := f.create(f.Admin, NewTask{
		Title:     "Fix <prod> outage",
		Priority:  1,
		Assignees: []int64{f.Admin.ID, f.Member.ID},
	})
	if got := inboxKinds(t, f, f.Admin.ID); len(got) != 0 {
		t.Errorf("actor got notified: %v", got)
	}
	if got := inboxKinds(t, f, f.Member.ID); !slices.Equal(got, []string{"task_assigned"}) {
		t.Errorf("member inbox = %v", got)
	}
	chats := f.Chats()
	if len(chats) != 1 || !strings.Contains(chats[0], "UP-") || !strings.Contains(chats[0], "Fix ‹prod› outage") ||
		!strings.Contains(chats[0], "Mira Member") {
		t.Errorf("urgent task chat = %v", chats)
	}

	// DedupeWithin retry creates no duplicate inbox item or Chat alert.
	dupID, err := f.s.Create(ctx, f.Admin, NewTask{
		Title:        "Fix <prod> outage",
		Priority:     1,
		Assignees:    []int64{f.Member.ID},
		DedupeWithin: time.Minute,
	})
	if err != nil || dupID != urgentID {
		t.Fatalf("dedupe = %d %v", dupID, err)
	}
	if got := inboxKinds(t, f, f.Member.ID); len(got) != 1 {
		t.Errorf("dedupe notified again: %v", got)
	}
	if len(f.Chats()) != 1 {
		t.Errorf("dedupe sent another chat: %v", f.Chats())
	}

	// Updating assignees notifies only newly added users (and not the actor).
	if err := f.s.Update(ctx, f.Admin, urgentID, Patch{
		Assignees: &[]int64{f.Member.ID, f.Other.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if got := inboxKinds(t, f, f.Member.ID); len(got) != 1 {
		t.Errorf("existing assignee got duplicate notification: %v", got)
	}
	if got := inboxKinds(t, f, f.Other.ID); !slices.Equal(got, []string{"task_assigned"}) {
		t.Errorf("new assignee inbox = %v", got)
	}
	if len(f.Chats()) != 2 {
		t.Errorf("reassigning urgent task should post to chat: %v", f.Chats())
	}

	// Rolled-back update leaves no inbox notification and sends no Chat alert.
	var inactive int64
	f.exec(`INSERT INTO users (email, name, role, active, created_at) VALUES ('gone@example.com', 'Gone', 'member', 0, ?)`, "2026-01-01T00:00:00Z")
	_ = f.RDB.QueryRow(`SELECT id FROM users WHERE email = 'gone@example.com'`).Scan(&inactive)
	if err := f.s.Update(ctx, f.Admin, selfID, Patch{
		Priority:  new(1),
		Assignees: &[]int64{f.Other.ID, inactive}, // fails because inactive is not active
	}); err == nil {
		t.Fatal("expected inactive assignee to fail")
	}
	if got := inboxKinds(t, f, f.Other.ID); len(got) != 1 {
		t.Errorf("rolled-back update left inbox item: %v", got)
	}
	if len(f.Chats()) != 2 {
		t.Errorf("rolled-back update sent chat: %v", f.Chats())
	}

	// Comments: owner gets task_comment; mentioned visible user gets task_mention; invisible user or email gets nothing; actor gets nothing.
	if _, err := f.s.AddComment(ctx, f.Member, urgentID, "Hey @asha and @omar and @mira, email omar@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := inboxKinds(t, f, f.Member.ID); len(got) != 1 {
		t.Errorf("commenter notified themselves: %v", got)
	}
	if got := inboxKinds(t, f, f.Admin.ID); !slices.Equal(got, []string{"task_mention"}) {
		t.Errorf("mentioned admin = %v", got)
	}
	if got := inboxKinds(t, f, f.Other.ID); !slices.Equal(got, []string{"task_assigned", "task_mention"}) {
		t.Errorf("mentioned assignee = %v", got)
	}

	// Comment mentioning a member who CANNOT see the task does NOT notify them.
	if _, err := f.s.AddComment(ctx, f.Member, selfID, "Look @omar"); err != nil {
		t.Fatal(err)
	}
	if got := inboxKinds(t, f, f.Other.ID); len(got) != 2 {
		t.Errorf("invisible member got notified on mention: %v", got)
	}

	// Comment without mention notifies assignees (not actor).
	if _, err := f.s.AddComment(ctx, f.Admin, urgentID, "Status update."); err != nil {
		t.Fatal(err)
	}
	if got := inboxKinds(t, f, f.Member.ID); !slices.Equal(got, []string{"task_assigned", "task_comment"}) {
		t.Errorf("member after comment = %v", got)
	}
	if got := inboxKinds(t, f, f.Other.ID); !slices.Equal(got, []string{"task_assigned", "task_mention", "task_comment"}) {
		t.Errorf("other after comment = %v", got)
	}

	// CSV Import creates NO inbox notifications and NO Chat alerts.
	if _, err := f.s.Import(ctx, f.Admin, []ImportTask{{
		ExternalID: "ext-1",
		Title:      "Imported urgent",
		Priority:   1,
		Assignees:  []int64{f.Member.ID, f.Other.ID},
	}}, true); err != nil {
		t.Fatal(err)
	}
	if got := inboxKinds(t, f, f.Member.ID); len(got) != 2 {
		t.Errorf("import notified member: %v", got)
	}
	if len(f.Chats()) != 2 {
		t.Errorf("import sent chat: %v", f.Chats())
	}
}
