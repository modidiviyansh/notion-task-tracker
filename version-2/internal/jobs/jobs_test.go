package jobs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/store"
)

// ist is a time in India; January 2026 starts on a Thursday, so the 5th is a
// Monday and the 9th a Friday.
func ist(env *coretest.Env, day, hour, minute int) time.Time {
	return time.Date(2026, 1, day, hour, minute, 0, 0, env.IST)
}

func add(t *testing.T, env *coretest.Env, n store.NewTask) int64 {
	t.Helper()
	finish := n.Status == "done"
	if finish {
		n.Status = ""
	}
	id, err := store.New(env.App).Create(context.Background(), env.Admin, n)
	if err != nil {
		t.Fatal(err)
	}
	if finish {
		env.Finish(id)
	}
	return id
}

func backups(t *testing.T, env *coretest.Env) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(env.Config.DataDir, "backups", "*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestMorningSummaryOnWeekdayMorningsOnce(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 2, 12, 0))
	add(t, env, store.NewTask{Title: "Fix <users/all> the gate", Priority: 1, DueDate: "2026-01-01"})
	add(t, env, store.NewTask{Title: "Due on Monday", Priority: 2, DueDate: "2026-01-05"})
	add(t, env, store.NewTask{Title: "Needs owner task", Assignees: []int64{}})
	add(t, env, store.NewTask{Title: "Later task", Priority: 3, DueDate: "2026-01-20"})
	add(t, env, store.NewTask{Title: "Already finished", Priority: 1, DueDate: "2026-01-01", Status: "done"})
	add(t, env, store.NewTask{Title: "Finished today", DueDate: "2026-01-05", Status: "done"})

	// Approved leave covering Monday 5 Jan; pending, rejected, future and inactive leave must not appear.
	inactive := env.AddUser("Idle User", "idle@example.com", core.RoleMember)
	if _, err := env.DB.Exec(`UPDATE users SET active = 0 WHERE id = ?`, inactive.ID); err != nil {
		t.Fatal(err)
	}
	stamp := core.Stamp(ist(env, 2, 12, 0))
	for _, q := range []struct {
		user                     int64
		kind, start, end, reason string
		status                   string
	}{
		{env.Member.ID, "sick", "2026-01-05", "2026-01-06", "secret-flu-reason", "approved"},
		{env.Other.ID, "casual", "2026-01-05", "2026-01-05", "secret-pending", "pending"},
		{env.Other.ID, "casual", "2026-01-08", "2026-01-09", "secret-future", "approved"},
		{inactive.ID, "other", "2026-01-05", "2026-01-05", "secret-inactive", "approved"},
	} {
		if _, err := env.DB.Exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, reason, status, created_at)
			VALUES (?,?,?,?,?,?,?)`, q.user, q.kind, q.start, q.end, q.reason, q.status, stamp); err != nil {
			t.Fatal(err)
		}
	}

	s, other := newScheduler(env.App), newScheduler(env.App) // two containers
	ctx := context.Background()
	summary := func() (out []string) {
		for _, m := range env.Chats() {
			if strings.Contains(m, "morning summary") {
				out = append(out, m)
			}
		}
		return out
	}

	for _, c := range []struct {
		when time.Time
		want int
		why  string
	}{
		{ist(env, 5, 8, 59), 0, "too early"},
		{ist(env, 3, 9, 0), 0, "Saturday"},
		{ist(env, 4, 9, 0), 0, "Sunday"},
		{ist(env, 5, 9, 0), 1, "Monday at nine"},
		{ist(env, 5, 9, 1), 1, "already sent"},
		{ist(env, 6, 15, 1), 1, "more than six hours late"},
		{ist(env, 7, 15, 0), 2, "exactly six hours late still goes"},
	} {
		env.SetNow(c.when)
		s.tick(ctx)
		other.tick(ctx)
		if got := len(summary()); got != c.want {
			t.Fatalf("%s: %d alerts, want %d", c.why, got, c.want)
		}
	}
	msg := summary()[0]
	for _, want := range []string{
		"*UpDesk morning summary, 5 Jan*",
		"*Late: 1*", "<https://updesk.example.com/tasks/1|UP-1>", "‹users/all›", "4 days overdue",
		"*Due today: 1*", "Due on Monday",
		"*Needs an owner: 1*", "Needs owner task",
		"*Away today: 1*", "Mira Member",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("summary lacks %q:\n%s", want, msg)
		}
	}
	for _, not := range []string{
		"Later task", "Already finished", "Finished today", "<users/all>",
		"sick", "secret-flu-reason", "Omar Other", "Idle User", "secret-",
	} {
		if strings.Contains(msg, not) {
			t.Errorf("summary must not hold %q:\n%s", not, msg)
		}
	}
}

func TestNoMorningSummaryWhenNothingToSay(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 5, 8, 0))
	add(t, env, store.NewTask{Title: "Calm future", Priority: 2, DueDate: "2026-01-20"})
	add(t, env, store.NewTask{Title: "Done already", Status: "done", DueDate: "2026-01-01", Assignees: []int64{}})
	env.SetNow(ist(env, 5, 9, 0))
	newScheduler(env.App).tick(context.Background())
	if got := env.Chats(); len(got) != 0 {
		t.Fatalf("chats = %q", got)
	}
}

func TestMorningSummaryStaysWithinChatLimit(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 5, 8, 0))
	long := strings.Repeat("लंबा काम ", 100)
	for range 12 {
		add(t, env, store.NewTask{Title: long, DueDate: "2026-01-01", Assignees: []int64{}})
		add(t, env, store.NewTask{Title: long, DueDate: "2026-01-05"})
	}
	stamp := core.Stamp(ist(env, 2, 12, 0))
	for i := range 25 {
		u := env.AddUser(strings.Repeat("Person ", 8)+string(rune('A'+i)), "p"+string(rune('a'+i))+"@example.com", core.RoleMember)
		if _, err := env.DB.Exec(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at)
			VALUES (?, 'casual', '2026-01-05', '2026-01-05', 'approved', ?)`, u.ID, stamp); err != nil {
			t.Fatal(err)
		}
	}
	env.SetNow(ist(env, 5, 9, 0))
	newScheduler(env.App).tick(context.Background())
	got := env.Chats()
	if len(got) != 1 || len([]rune(got[0])) > 4096 {
		t.Fatalf("messages %d, length %d", len(got), len([]rune(strings.Join(got, ""))))
	}
}

func TestFridayDigest(t *testing.T) {
	env := coretest.New(t)
	ctx := context.Background()
	env.SetNow(ist(env, 2, 12, 0)) // the week before
	add(t, env, store.NewTask{Title: "Shipped last week", Status: "done"})
	env.SetNow(ist(env, 6, 12, 0))
	add(t, env, store.NewTask{Title: "Shipped on Tuesday", Status: "done"})
	add(t, env, store.NewTask{Title: "Running late", DueDate: "2026-01-07"})
	add(t, env, store.NewTask{Title: "Nobody has this", Assignees: []int64{}})
	s := newScheduler(env.App)

	env.SetNow(ist(env, 8, 17, 0)) // Thursday
	s.tick(ctx)
	if got := env.Chats(); len(got) != 0 {
		t.Fatalf("Thursday sent %q", got)
	}
	env.SetNow(ist(env, 9, 17, 0))
	s.tick(ctx)
	s.tick(ctx)
	got := env.Chats()
	if len(got) != 1 {
		t.Fatalf("%d messages: %q", len(got), got)
	}
	for _, want := range []string{"weekly digest, 9 Jan", "Shipped this week: 1*", "Shipped on Tuesday", "Slipping: 1*", "Running late", "Needs an owner: 1*", "Nobody has this"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("digest lacks %q:\n%s", want, got[0])
		}
	}
	if strings.Contains(got[0], "Shipped last week") {
		t.Errorf("digest holds last week's work:\n%s", got[0])
	}
}

func TestDigestStaysWithinChatLimit(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 6, 12, 0))
	long := strings.Repeat("लंबा काम ", 100)
	for range 12 {
		add(t, env, store.NewTask{Title: long, DueDate: "2026-01-01", Assignees: []int64{}})
		add(t, env, store.NewTask{Title: long, Status: "done"})
	}
	env.SetNow(ist(env, 9, 17, 0))
	newScheduler(env.App).tick(context.Background())
	got := env.Chats()
	if len(got) != 1 || len([]rune(got[0])) > 4096 || !strings.Contains(got[0], "and 4 more") {
		t.Fatalf("messages %d, length %d", len(got), len([]rune(strings.Join(got, ""))))
	}
}

func TestBackupEverySixHours(t *testing.T) {
	env := coretest.New(t)
	ctx := context.Background()
	s, other := newScheduler(env.App), newScheduler(env.App)
	for _, c := range []struct{ hour, minute, want int }{{0, 5, 1}, {5, 59, 1}, {6, 0, 2}, {11, 0, 2}, {23, 0, 3}} {
		env.SetNow(ist(env, 3, c.hour, c.minute)) // a Saturday: no Chat jobs
		s.tick(ctx)
		other.tick(ctx)
		if got := backups(t, env); got != c.want {
			t.Fatalf("%02d:%02d: %d backups, want %d", c.hour, c.minute, got, c.want)
		}
	}
}

func TestFailedBackupIsTriedAgain(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 3, 7, 0))
	ctx := context.Background()
	s := newScheduler(env.App)
	blocker := filepath.Join(env.Config.DataDir, "backups")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil { // a file where the folder goes
		t.Fatal(err)
	}
	s.tick(ctx)
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	s.tick(ctx)
	if got := backups(t, env); got != 1 {
		t.Fatalf("%d backups after the retry, want 1", got)
	}
}

func TestPanickingJobDoesNotStopTheRest(t *testing.T) {
	env := coretest.New(t)
	env.SetNow(ist(env, 3, 7, 0))
	ran := 0
	s := newScheduler(env.App)
	s.jobs = []job{
		{name: "bad", slot: everySixHours, run: func(context.Context) error { panic("boom") }},
		{name: "good", slot: everySixHours, run: func(context.Context) error { ran++; return errors.New("logged") }},
	}
	s.tick(context.Background())
	if ran != 1 {
		t.Fatalf("ran = %d", ran)
	}
}

func TestRunStopsWithTheContext(t *testing.T) {
	env := coretest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	newScheduler(env.App).run(ctx) // returns, or the test times out
}

const secret = "test-webhook-secret"

func sign(body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func hookEnv(t *testing.T, tasks int) *coretest.Env {
	t.Helper()
	env := coretest.New(t)
	env.Config.GitHubWebhookSecret = secret
	Register(env.App)
	for range tasks {
		add(t, env, store.NewTask{Title: "A task"})
	}
	return env
}

// deliver sends what GitHub sends: no cookie, no Origin, no Sec-Fetch-Site.
func deliver(env *coretest.Env, event, contentType, signature, body string) int {
	r := env.Request(nil, http.MethodPost, "/hooks/github", strings.NewReader(body))
	r.Header.Del("Origin")
	r.Header.Del("Sec-Fetch-Site")
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("X-GitHub-Event", event)
	if signature != "" {
		r.Header.Set("X-Hub-Signature-256", signature)
	}
	return env.Serve(r).Code
}

func send(env *coretest.Env, event, body string) int {
	return deliver(env, event, "application/json", sign(body), body)
}

// linked lists "task kind url" for every link stored.
func linked(t *testing.T, env *coretest.Env) []string {
	t.Helper()
	rows, err := env.RDB.Query(`SELECT task_id, kind, url FROM task_links ORDER BY task_id, url`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		var kind, link string
		if err := rows.Scan(&id, &kind, &link); err != nil {
			t.Fatal(err)
		}
		out = append(out, core.Key(id)+" "+kind+" "+strings.TrimPrefix(link, "https://github.com/o/r/"))
	}
	return out
}

func expect(t *testing.T, env *coretest.Env, want ...string) {
	t.Helper()
	if got := linked(t, env); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("links:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestHookIsOffWithoutASecret(t *testing.T) {
	env := coretest.New(t)
	Register(env.App)
	if got := deliver(env, "push", "application/json", sign("{}"), "{}"); got != http.StatusNotFound {
		t.Fatalf("status %d", got)
	}
}

func TestHookSignature(t *testing.T) {
	env := hookEnv(t, 1)
	body := `{"ref":"refs/heads/main","commits":[{"message":"UP-1 done","url":"https://github.com/o/r/commit/a","distinct":true}]}`
	wrong := hmac.New(sha256.New, []byte("another secret"))
	wrong.Write([]byte(body))
	for name, signature := range map[string]string{
		"missing":        "",
		"wrong secret":   "sha256=" + hex.EncodeToString(wrong.Sum(nil)),
		"not hex":        "sha256=zz",
		"no prefix":      strings.TrimPrefix(sign(body), "sha256="),
		"of other bytes": sign(body + " "),
		"truncated":      sign(body)[:40],
	} {
		if got := deliver(env, "push", "application/json", signature, body); got != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, got)
		}
	}
	expect(t, env)
	if got := send(env, "push", body); got != http.StatusNoContent {
		t.Fatalf("good signature: status %d", got)
	}
	expect(t, env, "UP-1 commit commit/a")
	if got := send(env, "push", body); got != http.StatusNoContent {
		t.Fatalf("redelivery: status %d", got)
	}
	expect(t, env, "UP-1 commit commit/a")
}

func TestHookRefusesLargeAndMalformed(t *testing.T) {
	env := hookEnv(t, 0)
	big := `{"x":"` + strings.Repeat("a", maxPayload) + `"}`
	if got := send(env, "push", big); got != http.StatusRequestEntityTooLarge {
		t.Errorf("large: status %d", got)
	}
	if got := send(env, "push", "not json"); got != http.StatusBadRequest {
		t.Errorf("malformed: status %d", got)
	}
	if got := send(env, "ping", `{"zen":"hi"}`); got != http.StatusNoContent {
		t.Errorf("ping: status %d", got)
	}
}

func TestPushLinksMessagesAndBranch(t *testing.T) {
	env := hookEnv(t, 4)
	body := `{"ref":"refs/heads/feature/up-3_login","commits":[
		{"message":"Start UP-1 and UP-2\n\nUP-1 again","url":"https://github.com/o/r/commit/a","distinct":true},
		{"message":"UP-99 does not exist","url":"https://github.com/o/r/commit/b","distinct":false},
		{"message":"UP-4","url":"https://evil.example.com/commit/c","distinct":false},
		{"message":"UP-4","url":"https://github.com.evil.example.com/o/r/commit/d","distinct":false}]}`
	if got := send(env, "push", body); got != http.StatusNoContent {
		t.Fatalf("status %d", got)
	}
	expect(t, env, "UP-1 commit commit/a", "UP-2 commit commit/a", "UP-3 commit commit/a")
}

func TestPullRequestTrust(t *testing.T) {
	env := hookEnv(t, 3)
	pr := func(association string) string {
		return `{"action":"opened","pull_request":{"html_url":"https://github.com/o/r/pull/7","title":"UP-1: sign in",
			"body":"Also UP-2","author_association":"` + association + `","head":{"ref":"up-3-sign-in"}}}`
	}
	for _, outsider := range []string{"NONE", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "MANNEQUIN", ""} {
		if got := send(env, "pull_request", pr(outsider)); got != http.StatusNoContent {
			t.Errorf("%s: status %d", outsider, got)
		}
	}
	expect(t, env)
	// GitHub's other content type.
	form := url.Values{"payload": {pr("COLLABORATOR")}}.Encode()
	if got := deliver(env, "pull_request", "application/x-www-form-urlencoded", sign(form), form); got != http.StatusNoContent {
		t.Fatalf("form: status %d", got)
	}
	expect(t, env, "UP-1 pr pull/7", "UP-2 pr pull/7", "UP-3 pr pull/7")
}

func TestHookCapsLinksPerDelivery(t *testing.T) {
	var e ghEvent
	var b strings.Builder
	for i := 1; i <= 500; i++ {
		b.WriteString(core.Key(int64(i)) + " ")
	}
	e.PullRequest = &struct {
		URL         string `json:"html_url"`
		Title       string `json:"title"`
		Body        string `json:"body"`
		Association string `json:"author_association"`
		Head        struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}{Body: b.String(), Association: "OWNER"}
	if got := len(links("pull_request", e)); got != maxLinks {
		t.Fatalf("%d links", got)
	}
}
