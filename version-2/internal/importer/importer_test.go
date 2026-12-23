package importer

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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

// The columns of a Notion export of the tasks.
var notionHeader = []string{"Task Name", "Status", "Priority", "Assignee", "Due Date", "End Date", "Completed At",
	"Parent Task", "Task Details", "Action Required By", "Actual Hours", "Backlog State", "Category", "Complexity",
	"Created At", "Created By", "Days Elapsed", "Delivery", "Eisenhower Matrix", "Escalation Level",
	"Estimated Hours", "Last Edited By", "Last Edited Time", "Original Backlog Item", "Priority Score",
	"Profile / Contributor", "Progress", "Reviewer", "Subtasks", "Team / Pod", "Page Notes", "Notion ID", "Notion URL"}

type cells map[string]string

// sheet writes rows of named cells as a Notion export, byte-order mark and all.
func sheet(rows ...cells) string {
	var b bytes.Buffer
	b.WriteString("\ufeff")
	w := csv.NewWriter(&b)
	w.Write(notionHeader)
	for _, r := range rows {
		record := make([]string, len(notionHeader))
		for i, name := range notionHeader {
			record[i] = r[name]
		}
		w.Write(record)
	}
	w.Flush()
	return b.String()
}

func setup(t *testing.T) (*coretest.Env, *importer) {
	t.Helper()
	env := coretest.New(t)
	env.SetNow(time.Date(2026, 3, 10, 12, 0, 0, 0, env.IST))
	Register(env.App)
	return env, &importer{app: env.App, store: store.New(env.App)}
}

func readPlan(t *testing.T, im *importer, data string) *plan {
	t.Helper()
	p, err := im.plan(context.Background(), strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func kindCount(p *plan) map[string]int {
	out := map[string]int{}
	for _, g := range p.Groups() {
		out[g.Kind] = g.Count
	}
	return out
}

func TestReadingValues(t *testing.T) {
	env := coretest.New(t)
	for cell, want := range map[string]string{
		"2026-01-05":                          "2026-01-05",
		"2026-01-05 to 2026-01-09":            "2026-01-05",
		"2026-01-05 → 2026-01-09":             "2026-01-05",
		"January 5, 2026":                     "2026-01-05",
		"January 5, 2026 → January 9, 2026":   "2026-01-05",
		"Jan 5, 2026 3:04 PM":                 "2026-01-05",
		"January 5, 2026 11:30 PM (GMT+5:30)": "2026-01-05",
		"05/01/2026":                          "2026-01-05", // day first
		"5/1/2026":                            "2026-01-05",
		"5 January 2026":                      "2026-01-05",
		"2026-01-05T23:00:00Z":                "2026-01-06", // already tomorrow in India
		"2026-01-05T10:00:00.000+05:30":       "2026-01-05",
		"2026-01-05 18:45":                    "2026-01-05",
		"01/25/2026":                          "",
		"2026-13-01":                          "",
		"1899-01-01":                          "",
		"next week":                           "",
		"":                                    "",
	} {
		got := ""
		if at, _, ok := when(cell, env.IST); ok {
			got = core.Day(at)
		}
		if got != want {
			t.Errorf("when(%q) = %q, want %q", cell, got, want)
		}
	}
	for cell, want := range map[string]int{"P1 - Urgent": 1, "p2": 2, "P3 - Medium": 3, "P 4 - Low": 4, "High": 2, "": 0} {
		if got, ok := priority(cell); got != want || !ok {
			t.Errorf("priority(%q) = %d %v, want %d", cell, got, ok, want)
		}
	}
	for _, cell := range []string{"P9", "soon", "3"} {
		if got, ok := priority(cell); got != 0 || ok {
			t.Errorf("priority(%q) = %d %v, want unknown", cell, got, ok)
		}
	}
}

func TestFindMember(t *testing.T) {
	team := []member{{1, "Asha Rao", true}, {2, "Mira Sen", true}, {3, "Mira Das", true}, {4, "Omar Ali", false}, {5, "Ravi Old", false}, {6, "Ravi New", true}}
	for name, want := range map[string]int64{
		"asha rao": 1, "ASHA": 1, "Asha R.": 1, "mira sen": 2, "Mira": 0, "Omar": 4, "Ravi": 6, "Ravi Old": 5, "Nobody": 0,
	} {
		got, ok := findMember(team, name)
		if got.id != want || ok != (want != 0) {
			t.Errorf("findMember(%q) = %d %v, want %d", name, got.id, ok, want)
		}
	}
}

func TestPlanMapsColumns(t *testing.T) {
	env, im := setup(t)
	p := readPlan(t, im, sheet(
		cells{"Task Name": "  Plan the\nfair ", "Status": "In Progress", "Priority": "P1 - Urgent", "Assignee": "mira member, Omar, Stranger One",
			"Due Date": "2026-03-01 to 2026-03-05", "Task Details": "Details here", "Page Notes": "Notes here", "Notion ID": "a1",
			"End Date": "2026-03-02"},
		cells{"Task Name": "Book the hall", "Status": "Done", "Parent Task": "Plan the fair (https://www.notion.so/Plan-the-fair-abc?pvs=21)",
			"End Date": "03/03/2026", "Completed At": "March 9, 2026", "Notion ID": "a2"},
		cells{"Task Name": "Print passes", "Status": "Done", "Completed At": "March 4, 2026 4:30 PM", "Notion ID": "a3"},
		cells{"Task Name": "Closed long ago", "Status": "Done", "Notion ID": "a4"},
		cells{"Task Name": "Odd row", "Status": "Waiting", "Priority": "Whenever", "Due Date": "someday", "Parent Task": "Missing task", "Notion ID": "a5"},
		cells{"Task Name": "   ", "Notion ID": "a6"},
		cells{"Task Name": "No id"},
		cells{"Task Name": "Copy", "Notion ID": "a1"},
	))
	if p.Read != 8 || len(p.rows) != 5 {
		t.Fatalf("read %d, kept %d", p.Read, len(p.rows))
	}
	got := p.rows[0]
	if got.Title != "Plan the fair" || got.Status != "doing" || got.Priority != 1 || got.DueDate != "2026-03-01" ||
		got.CompletedAt != "" || got.Body != "Details here\n\nNotes here" {
		t.Errorf("first row %+v", got)
	}
	if len(got.Assignees) != 2 || got.Assignees[0] != env.Member.ID || got.Assignees[1] != env.Other.ID {
		t.Errorf("assignees %v", got.Assignees)
	}
	if len(p.Unmatched) != 1 || p.Unmatched[0] != (nameCount{"Stranger One", 1}) {
		t.Errorf("unmatched %v", p.Unmatched)
	}
	if child := p.rows[1]; child.ParentExternalID != "a1" || child.CompletedAt != "2026-03-03" || child.Status != "done" {
		t.Errorf("End Date wins for done tasks: %+v", child)
	}
	if p.rows[2].CompletedAt != "2026-03-04T11:00:00Z" {
		t.Errorf("Completed At with a time: %q", p.rows[2].CompletedAt)
	}
	if odd := p.rows[4]; odd.Status != "todo" || odd.Priority != 0 || odd.DueDate != "" || odd.ParentExternalID != "" {
		t.Errorf("odd row %+v", odd)
	}
	want := map[string]int{warnNoTitle: 1, warnNoID: 1, warnDuplicate: 1, warnStatus: 1, warnPriority: 1, warnDate: 1, warnParent: 1, warnNoDone: 1}
	have := kindCount(p)
	if len(have) != len(want) {
		t.Errorf("warnings %v", have)
	}
	for kind, n := range want {
		if have[kind] != n {
			t.Errorf("%s: %d, want %d", kind, have[kind], n)
		}
	}
}

func TestParentTitles(t *testing.T) {
	_, im := setup(t)
	p := readPlan(t, im, sheet(
		cells{"Task Name": "Twice", "Notion ID": "1"},
		cells{"Task Name": "Twice", "Notion ID": "2"},
		cells{"Task Name": "Child of twice", "Parent Task": "Twice", "Notion ID": "3"},
		cells{"Task Name": "Top, with a comma", "Notion ID": "4"},
		cells{"Task Name": "Child", "Parent Task": "top, WITH a comma", "Notion ID": "5"},
		cells{"Task Name": "Solo", "Parent Task": "Solo", "Notion ID": "6"},
		cells{"Task Name": "Grandchild", "Parent Task": "Child", "Notion ID": "7"},
	))
	for i, want := range []string{"", "", "", "", "4", "", "5"} {
		if got := p.rows[i].ParentExternalID; got != want {
			t.Errorf("row %d parent %q, want %q", i+2, got, want)
		}
	}
	if have := kindCount(p); have[warnAmbiguous] != 1 || have[warnParent] != 1 {
		t.Errorf("warnings %v", have)
	}
}

func TestBadFiles(t *testing.T) {
	_, im := setup(t)
	for name, data := range map[string]string{
		"empty":         "",
		"other columns": "Name,When\nx,y\n",
		"broken quotes": "Task Name,Notion ID\n\"x,1\n",
		"too many rows": "Task Name,Notion ID\n" + strings.Repeat("x,1\n", maxRows+1),
	} {
		_, err := im.plan(context.Background(), strings.NewReader(data))
		if _, ok := err.(badFile); !ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func upload(env *coretest.Env, u *core.User, data string) *httptest.ResponseRecorder {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, _ := w.CreateFormFile("file", "tasks.csv")
	io.WriteString(f, data)
	w.Close()
	r := env.Request(u, http.MethodPost, "/team/import", &b)
	r.Header.Set("Content-Type", w.FormDataContentType())
	return env.Serve(r)
}

func count(t *testing.T, env *coretest.Env, query string) (n int) {
	t.Helper()
	if err := env.RDB.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func token(t *testing.T, page string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, `name="apply" value="`)
	if !ok {
		t.Fatalf("no apply form in:\n%s", page)
	}
	v, _, _ := strings.Cut(after, `"`)
	return v
}

func TestPreviewThenApplyAndAgain(t *testing.T) {
	env, _ := setup(t)
	data := sheet(
		cells{"Task Name": "Parent", "Assignee": "Mira Member", "Notion ID": "p"},
		cells{"Task Name": "Child <script>alert(1)</script>", "Parent Task": "Parent", "Assignee": "Ghost", "Notion ID": "c"},
		cells{"Task Name": "Grandchild", "Parent Task": "Child <script>alert(1)</script>", "Notion ID": "g"},
	)
	preview := upload(env, env.Admin, data)
	page := preview.Body.String()
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d: %s", preview.Code, page)
	}
	for _, want := range []string{"<strong>3</strong> new tasks", "Ghost", "Mira Member", warnDeep} {
		if !strings.Contains(page, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	if strings.Contains(page, "<script>alert") {
		t.Error("a title reached the page unescaped")
	}
	if n := count(t, env, `SELECT count(*) FROM tasks`); n != 0 {
		t.Fatalf("the preview saved %d tasks", n)
	}

	if res := env.Post(env.Admin, "/team/import", url.Values{"apply": {"0000"}}); res.Code != http.StatusSeeOther {
		t.Fatalf("wrong token: %d", res.Code)
	}
	if n := count(t, env, `SELECT count(*) FROM tasks`); n != 0 {
		t.Fatalf("a wrong token imported %d tasks", n)
	}
	apply := url.Values{"apply": {token(t, page)}}
	if res := env.Post(env.Admin, "/team/import", apply); res.Code != http.StatusSeeOther {
		t.Fatalf("apply: %d %s", res.Code, res.Body)
	}
	if n := count(t, env, `SELECT count(*) FROM tasks`); n != 3 {
		t.Fatalf("%d tasks", n)
	}
	if n := count(t, env, `SELECT count(*) FROM tasks WHERE parent_id IS NOT NULL`); n != 1 {
		t.Fatalf("%d subtasks", n)
	}
	if left, _ := filepath.Glob(filepath.Join(env.Config.DataDir, "import-pending-*")); len(left) != 0 {
		t.Fatalf("file left behind: %v", left)
	}
	// Applying twice does nothing: the file is gone.
	env.Post(env.Admin, "/team/import", apply)

	again := upload(env, env.Admin, data)
	if !strings.Contains(again.Body.String(), "<strong>0</strong> new tasks, <strong>3</strong> to update") {
		t.Fatalf("second preview: %s", again.Body)
	}
	env.Post(env.Admin, "/team/import", url.Values{"apply": {token(t, again.Body.String())}})
	if n := count(t, env, `SELECT count(*) FROM tasks`); n != 3 {
		t.Fatalf("re-running made %d tasks", n)
	}
	if n := count(t, env, `SELECT count(*) FROM task_assignees`); n != 1 {
		t.Fatalf("%d assignments", n)
	}
}

func TestImportIsForAdmins(t *testing.T) {
	env, _ := setup(t)
	data := sheet(cells{"Task Name": "x", "Notion ID": "1"})
	if res := upload(env, env.Member, data); res.Code != http.StatusForbidden {
		t.Errorf("member upload: %d", res.Code)
	}
	for _, path := range []string{"/team/import", "/team/export"} {
		if got := env.Get(env.Member, path).Code; got != http.StatusForbidden {
			t.Errorf("member GET %s: %d", path, got)
		}
		if got := env.Get(env.Admin, path).Code; got != http.StatusOK {
			t.Errorf("admin GET %s: %d", path, got)
		}
	}
	// Another site cannot post here with the admin's cookie.
	r := env.Request(env.Admin, http.MethodPost, "/team/import", strings.NewReader("apply=x"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", "https://evil.example.com")
	if got := env.Serve(r).Code; got != http.StatusForbidden {
		t.Errorf("cross-site: %d", got)
	}
}

func TestUploadLimits(t *testing.T) {
	env, _ := setup(t)
	if res := upload(env, env.Admin, "nonsense\n1\n"); res.Code != http.StatusBadRequest {
		t.Errorf("wrong columns: %d", res.Code)
	}
	head := "Task Name,Notion ID,Task Details\n"
	// Between 1 MB (the usual cap) and 5 MB is fine.
	ok := head + "x,1," + strings.Repeat("a", 3<<20) + "\n"
	if res := upload(env, env.Admin, ok); res.Code != http.StatusOK {
		t.Errorf("3 MB file: %d", res.Code)
	}
	for _, size := range []int{maxFile + 1, 7 << 20} {
		if res := upload(env, env.Admin, head+"x,1,"+strings.Repeat("a", size)+"\n"); res.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%d bytes: %d", size, res.Code)
		}
	}
}

func TestExport(t *testing.T) {
	env, im := setup(t)
	ctx := context.Background()
	st := store.New(env.App)
	for _, title := range []string{"=HYPERLINK(\"https://example.com\")", "+1", "-2", "@cmd", "Plain"} {
		if _, err := st.Create(ctx, env.Member, store.NewTask{Title: title, Body: "- a list", Priority: 2, DueDate: "2026-03-01"}); err != nil {
			t.Fatal(err)
		}
	}
	res := env.Get(env.Admin, "/team/export")
	body, ok := strings.CutPrefix(res.Body.String(), "\ufeff")
	if res.Code != http.StatusOK || !ok || !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("export %d %q", res.Code, res.Header())
	}
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 6 {
		t.Fatalf("%d records", len(records))
	}
	titles := map[string]bool{}
	for _, r := range records[1:] {
		for _, cell := range r {
			if cell != "" && strings.ContainsRune("=+-@", rune(cell[0])) {
				t.Errorf("formula cell %q", cell)
			}
		}
		titles[r[0]] = true
	}
	for _, want := range []string{"'=HYPERLINK(\"https://example.com\")", "'+1", "'-2", "'@cmd", "Plain"} {
		if !titles[want] {
			t.Errorf("no title %q in %v", want, titles)
		}
	}
	// Its own export has the columns import needs, and rows without a Notion ID
	// are skipped, so reading it back cannot duplicate anything.
	p := readPlan(t, im, res.Body.String())
	if len(p.rows) != 0 || kindCount(p)[warnNoID] != 5 {
		t.Errorf("re-import keeps %d rows, warnings %v", len(p.rows), kindCount(p))
	}
}

func TestExportPagesPastFiveHundred(t *testing.T) {
	env, im := setup(t)
	var rows []store.ImportTask
	for i := range 1203 {
		rows = append(rows, store.ImportTask{ExternalID: core.Key(int64(i + 1)), Title: "Task"})
	}
	if _, err := im.store.Import(context.Background(), env.Admin, rows, true); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(env.Get(env.Admin, "/team/export").Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range records[1:] {
		ids[r[len(r)-1]] = true
	}
	if len(records) != 1204 || len(ids) != 1203 {
		t.Fatalf("%d records, %d tasks", len(records), len(ids))
	}
}

func TestImportCommand(t *testing.T) {
	env, _ := setup(t)
	path := filepath.Join(t.TempDir(), "tasks.csv")
	if err := os.WriteFile(path, []byte(sheet(cells{"Task Name": "From the shell", "Notion ID": "s1"})), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := env.Run(context.Background(), []string{"import", path}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, env, `SELECT count(*) FROM tasks WHERE source = 'import' AND created_by = 1`); n != 1 {
		t.Fatalf("%d tasks", n)
	}
	if err := env.Run(context.Background(), []string{"import"}); err == nil {
		t.Fatal("no file: want an error")
	}
}

func TestSeedDemo(t *testing.T) {
	env, im := setup(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tokens.json")
	small := seedSize{tasks: 2500, docs: 30, users: 10}
	if err := im.seed(ctx, small, path); err == nil || !strings.Contains(err.Error(), "UPDESK_DEV") {
		t.Fatalf("outside dev mode: %v", err)
	}
	env.Config.Dev = true
	if err := im.seed(ctx, small, path); err != nil {
		t.Fatal(err)
	}
	if err := im.seed(ctx, small, path); err == nil {
		t.Fatal("a database with tasks must be refused")
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM tasks`: 2500, `SELECT count(*) FROM docs`: 30,
		`SELECT count(*) FROM users WHERE email LIKE 'demo%@example.com'`:                               10,
		`SELECT count(*) FROM tasks c JOIN tasks p ON p.id = c.parent_id WHERE p.parent_id IS NOT NULL`: 0,
		`SELECT count(*) FROM oauth_tokens WHERE kind = 'access'`:                                       10,
		`SELECT count(*) FROM users WHERE is_manager = 1 AND role = 'member'`:                           1,
	} {
		if got := count(t, env, query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("tokens file: %v %v", info, err)
	}
	raw, _ := os.ReadFile(path)
	var out demoTokens
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Users) != 10 {
		t.Fatalf("tokens: %v", err)
	}
	// The session works as a real one does, and the bearer is stored hashed.
	r := env.Request(nil, http.MethodGet, "/team/import", nil)
	r.AddCookie(&http.Cookie{Name: env.SessionCookieName(), Value: out.Users[0].Session})
	if got := env.Serve(r).Code; got != http.StatusOK {
		t.Fatalf("seeded admin session: %d", got)
	}
	var resource string
	if err := env.RDB.QueryRow(`SELECT resource FROM oauth_tokens WHERE token_hash = ?`, hashed(out.Users[3].Bearer)).Scan(&resource); err != nil || resource != coretest.BaseURL+"/mcp" {
		t.Fatalf("bearer: %q %v", resource, err)
	}
}
