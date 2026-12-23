package search_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
	"updesk/internal/search"
	"updesk/internal/store"
)

func setup(t *testing.T) (*coretest.Env, *core.User, int64, int64) {
	t.Helper()
	env := coretest.New(t)
	search.Register(env.App)
	manager := env.AddManager("Maya Manager", "maya@example.com")

	st := store.New(env.App)
	ctx := context.Background()

	// Member's own task and another member's private task.
	ownID, err := st.Create(ctx, env.Member, store.NewTask{
		Title:     "Fix solar panel",
		Status:    "todo",
		Priority:  1,
		Assignees: []int64{env.Member.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := st.Create(ctx, env.Other, store.NewTask{
		Title:     "Fix secret vault",
		Status:    "todo",
		Priority:  2,
		Assignees: []int64{env.Other.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Docs: one active (with HTML characters to test escaping) and one archived.
	now := core.Stamp(env.Now())
	if _, err := env.DB.Exec(`INSERT INTO docs (title, body, version, archived, created_by, updated_by, created_at, updated_at)
		VALUES ('Solar <b>guide</b>', 'Check panel wiring and <script>alert(1)</script> first.', 1, 0, ?, ?, ?, ?)`,
		env.Admin.ID, env.Admin.ID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.Exec(`INSERT INTO docs (title, body, version, archived, created_by, updated_by, created_at, updated_at)
		VALUES ('Solar old archive', 'Old solar notes.', 1, 1, ?, ?, ?, ?)`,
		env.Admin.ID, env.Admin.ID, now, now); err != nil {
		t.Fatal(err)
	}

	// Add an app link that matches "solar".
	if _, err := env.DB.Exec(`INSERT INTO app_links (name, url, description, position)
		VALUES ('Solar Monitor', 'https://solar.example.com', 'Panel output', 10)`); err != nil {
		t.Fatal(err)
	}

	// Add a deactivated person who must never appear in people search or assignees.
	if _, err := env.DB.Exec(`INSERT INTO users (email, name, role, active, created_at)
		VALUES ('former@example.com', 'Solar Former', 'member', 0, ?)`, now); err != nil {
		t.Fatal(err)
	}

	return env, manager, ownID, otherID
}

func TestSearchSignedOutRedirects(t *testing.T) {
	env, _, _, _ := setup(t)
	for _, path := range []string{"/search?q=solar", "/search?q=solar&fragment=1", "/search/assignees"} {
		res := env.Get(nil, path)
		if res.Code != http.StatusSeeOther || !strings.HasPrefix(res.Header().Get("Location"), "/login") {
			t.Errorf("signed-out GET %s: got %d (%q)", path, res.Code, res.Header().Get("Location"))
		}
	}
}

func TestSearchVisibilityAndPeoplePermissions(t *testing.T) {
	env, manager, ownID, otherID := setup(t)
	ownKey := core.Key(ownID)
	otherKey := core.Key(otherID)

	for _, suffix := range []string{"", "&fragment=1"} {
		// Member: sees own task, doc (escaped, non-archived), app link; NEVER sees other's task or any people.
		mBody := env.Get(env.Member, "/search?q=fix"+suffix).Body.String()
		if !strings.Contains(mBody, ownKey) || !strings.Contains(mBody, "Fix solar panel") {
			t.Errorf("member missed own task (%s): %s", suffix, mBody)
		}
		if strings.Contains(mBody, otherKey) || strings.Contains(mBody, "Fix secret vault") {
			t.Errorf("member saw hidden task (%s)", suffix)
		}

		// Search by key of hidden task must reveal nothing to member.
		keyBody := env.Get(env.Member, "/search?q="+url.QueryEscape(otherKey)+suffix).Body.String()
		if strings.Contains(keyBody, "Fix secret vault") || strings.Contains(keyBody, "/tasks/"+strconv.FormatInt(otherID, 10)) {
			t.Errorf("member saw hidden task by key (%s)", suffix)
		}

		// Member searching for a teammate's name must NOT see people results.
		pplMember := env.Get(env.Member, "/search?q=Omar"+suffix).Body.String()
		if strings.Contains(pplMember, "/tasks?person=") || strings.Contains(pplMember, "Omar Other") {
			t.Errorf("member saw people results (%s): %s", suffix, pplMember)
		}

		// Lead (team manager) sees hidden task AND people results.
		leadBody := env.Get(manager, "/search?q=fix"+suffix).Body.String()
		if !strings.Contains(leadBody, otherKey) || !strings.Contains(leadBody, "Fix secret vault") {
			t.Errorf("manager missed team task (%s)", suffix)
		}
		leadPeople := env.Get(manager, "/search?q=Omar"+suffix).Body.String()
		if !strings.Contains(leadPeople, "/tasks?person="+strconv.FormatInt(env.Other.ID, 10)) || !strings.Contains(leadPeople, "Omar Other") {
			t.Errorf("manager missed people result (%s): %s", suffix, leadPeople)
		}

		// Admin sees people results too.
		adminPeople := env.Get(env.Admin, "/search?q=Maya"+suffix).Body.String()
		if !strings.Contains(adminPeople, "Maya Manager") || !strings.Contains(adminPeople, "Team manager") {
			t.Errorf("admin missed manager in people results (%s)", suffix)
		}
	}
}

func TestSearchDocsLinksAndEscaping(t *testing.T) {
	env, manager, _, _ := setup(t)

	body := env.Get(manager, "/search?q=solar&fragment=1").Body.String()
	for _, want := range []string{
		"Fix solar panel",
		"Solar Monitor",
		"https://solar.example.com",
		"&lt;b&gt;guide&lt;/b&gt;",
		"<mark>Solar</mark>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	for _, unwanted := range []string{"<script>alert(1)", "<b>guide</b>", "Solar old archive", "Solar Former"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("unexpected %q in %s", unwanted, body)
		}
	}

	// Empty fragment returns empty 200.
	empty := env.Get(env.Member, "/search?q=&fragment=1")
	if empty.Code != http.StatusOK || empty.Body.Len() != 0 {
		t.Errorf("empty fragment: %d %q", empty.Code, empty.Body.String())
	}

	// Punctuation-only query does not fail FTS5.
	punct := env.Get(env.Member, "/search?q="+url.QueryEscape(`"*( )---`))
	if punct.Code != http.StatusOK {
		t.Errorf("punctuation query failed: %d", punct.Code)
	}
}

func TestAssigneesEndpoint(t *testing.T) {
	env, _, _, _ := setup(t)
	res := env.Get(env.Member, "/search/assignees")
	if res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("assignees status=%d type=%s", res.Code, res.Header().Get("Content-Type"))
	}
	var got []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	body := res.Body.String()
	if strings.Contains(body, "@example.com") || strings.Contains(body, "Solar Former") {
		t.Errorf("assignees leaked emails or deactivated users: %s", body)
	}
	if len(got) != 4 {
		t.Errorf("got %d active users, want 4: %+v", len(got), got)
	}
}

func TestShellNavigationUpAddAndPWA(t *testing.T) {
	env, manager, _, _ := setup(t)

	// Member shell: main menu, secondary Uplytics, no UpTeam, bottom bar, panel assets, UpAdd fields, search dialog.
	mPage := env.Get(env.Member, "/search").Body.String()
	for _, want := range []string{
		`href="/static/tasks/panel.css"`,
		`src="/static/tasks/panel.js" defer`,
		`href="/">UpNext</a>`,
		`href="/tasks">UpTasks</a>`,
		`href="/docs">UpDocs</a>`,
		`href="/hours">UpHours</a>`,
		`href="/leave">UpLeave</a>`,
		`href="/analytics">Uplytics</a>`,
		`href="/notices">UpNotices</a>`,
		`href="/links">UpLinks</a>`,
		`href="/connect">UpConnect</a>`,
		`class="bottom-bar"`,
		`popovertargetaction="hide"`,
		`id="install-app" hidden`,
		`id="upsearch"`,
		`action="/tasks/quick"`,
		`name="text"`,
		`name="due"`,
		`name="assignee"`,
		`name="priority"`,
		`name="another" value="1"`,
	} {
		if !strings.Contains(mPage, want) {
			t.Errorf("member page missing %q", want)
		}
	}
	for _, forbid := range []string{`UpTeam`, `href="/team"`, `href="/hours/approvals"`, `href="/leave/approvals"`, `>UpBoard</a>`} {
		if strings.Contains(mPage, forbid) {
			t.Errorf("member page should not contain %q", forbid)
		}
	}

	// Team manager shell: has UpTeam with approvals and Uplytics, but not /team (People).
	mgrPage := env.Get(manager, "/search").Body.String()
	for _, want := range []string{`UpTeam`, `href="/hours/approvals"`, `href="/leave/approvals"`, `href="/analytics"`} {
		if !strings.Contains(mgrPage, want) {
			t.Errorf("manager page missing %q", want)
		}
	}
	if strings.Contains(mgrPage, `href="/team"`) {
		t.Errorf("manager should not see /team link")
	}

	// Admin shell: has /team (People) inside UpTeam.
	admPage := env.Get(env.Admin, "/search").Body.String()
	if !strings.Contains(admPage, `href="/team"`) {
		t.Errorf("admin page missing /team link")
	}

	// Manifest shortcuts.
	manifest := env.Get(nil, "/manifest.webmanifest").Body.String()
	for _, want := range []string{`"Add a task"`, `"/?upadd=1"`, `"Log hours"`, `"/hours"`} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest missing %q", want)
		}
	}
}

func TestAppJSWave2Behaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script := `
"use strict";
const assert = require("assert");
const fs = require("fs");
const vm = require("vm");

function emitter() {
  const h = {};
  return {
    addEventListener(k, f) { (h[k] = h[k] || []).push(f); },
    emit(k, e = {}) { (h[k] || []).forEach((f) => f(e)); },
  };
}
function el(id, extra = {}) {
  const cls = new Set();
  const attrs = {};
  return Object.assign(emitter(), {
    id, value: "", hidden: false, open: false, children: [],
    classList: { add: (c) => cls.add(c), remove: (c) => cls.delete(c), contains: (c) => cls.has(c) },
    setAttribute: (k, v) => { attrs[k] = v; },
    removeAttribute: (k) => { delete attrs[k]; },
    getAttribute: (k) => attrs[k] ?? null,
    append(c) { this.children.push(c); },
    focus() { this.focused = true; },
    select() { this.selected = true; },
    showModal() { this.open = true; },
    close() { this.open = false; this.emit("close"); },
  }, extra);
}

const upadd = el("upadd");
const upaddText = el("upadd-text");
const upaddPreview = el("upadd-preview");
const upaddAssignee = el("upadd-assignee");
const upaddPriority = el("upadd-priority");
const upsearch = el("upsearch");
const upsearchQ = el("upsearch-q");
const hit1 = el("hit1", { clicked: false, click() { this.clicked = true; } });
const hit2 = el("hit2", { clicked: false, click() { this.clicked = true; } });
const upsearchResults = el("upsearch-results", { querySelectorAll: () => [hit1, hit2] });
const installBtn = el("install-app", { hidden: true });
const elems = {
  "upadd": upadd, "upadd-text": upaddText, "upadd-preview": upaddPreview,
  "upadd-assignee": upaddAssignee, "upadd-priority": upaddPriority,
  "upsearch": upsearch, "upsearch-q": upsearchQ, "upsearch-results": upsearchResults,
  "install-app": installBtn,
};

const document = Object.assign(emitter(), {
  documentElement: el("html"),
  getElementById: (id) => elems[id] || null,
  querySelector: () => null,
  createElement: (tag) => el(tag),
});
const window = Object.assign(emitter(), {});
const fetched = [];
let replacedURL = null;

vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), {
  document, window, navigator: {}, URLSearchParams, CustomEvent: function () {},
  history: { replaceState: (_s, _t, u) => { replacedURL = u; } },
  location: { pathname: "/", search: "?upadd=1", hash: "", href: "https://updesk.example.com/?upadd=1", reload() {}, assign() {} },
  fetch: (u) => {
    fetched.push(u);
    if (u === "/search/assignees") return Promise.resolve({ ok: true, redirected: false, json: async () => [{ id: 7, name: "Mira" }] });
    return Promise.resolve({ ok: true, redirected: false, text: async () => "" });
  },
  FormData: function () { return []; },
  setTimeout, clearTimeout, AbortController: function () { this.signal = {}; this.abort = () => {}; },
});

(async () => {
  assert(upadd.open, "?upadd=1 must open UpAdd on load");
  assert(upaddPriority.children.length === 4, "priority picker must get 4 options");
  await new Promise((r) => setTimeout(r, 20));
  assert(fetched.includes("/search/assignees"), "must load assignees");
  assert.strictEqual(upaddAssignee.children[0].value, "7");
  upadd.close();
  assert.strictEqual(replacedURL, "/", "closing UpAdd removes ?upadd=1 from URL");

  // Ctrl+K opens search instead of UpAdd.
  let prevented = false;
  document.emit("keydown", { target: el("body"), ctrlKey: true, key: "k", preventDefault() { prevented = true; } });
  assert(prevented && upsearch.open && !upadd.open, "Ctrl+K must open search dialog");
  assert(upsearchQ.focused, "Ctrl+K must focus search input");

  // Keyboard navigation in search dialog.
  upsearch.emit("keydown", { key: "ArrowDown", preventDefault() {} });
  assert(hit1.classList.contains("is-active"), "first ArrowDown highlights hit1");
  upsearch.emit("keydown", { key: "ArrowDown", preventDefault() {} });
  assert(hit2.classList.contains("is-active"), "second ArrowDown highlights hit2");
  upsearch.emit("keydown", { key: "Enter", preventDefault() {} });
  assert(hit2.clicked && !upsearch.open, "Enter activates highlighted hit and closes dialog");

  // Install button appears on beforeinstallprompt and prompts on click.
  let prompted = false;
  window.emit("beforeinstallprompt", { preventDefault() {}, prompt: async () => { prompted = true; } });
  assert.strictEqual(installBtn.hidden, false, "beforeinstallprompt must unhide install button");
  installBtn.emit("click");
  assert(prompted && installBtn.hidden === true, "clicking install prompts and hides button");
})().catch((e) => { console.error(e); process.exit(1); });
`
	appJS, err := filepath.Abs("../core/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "test.js")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, file, appJS).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
