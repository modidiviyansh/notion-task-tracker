package connect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// mcpRequest is a request as an MCP client outside a browser sends it.
func mcpRequest(token, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, mcpURL, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func (h *harness) ping(token string) int {
	return h.Serve(mcpRequest(token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)).Code
}

type reply struct {
	Result map[string]any `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (h *harness) rpc(token, method string, params any) reply {
	h.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		h.t.Fatal(err)
	}
	res := h.Serve(mcpRequest(token, string(body)))
	var out reply
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		h.t.Fatalf("%s: %d %s", method, res.Code, res.Body)
	}
	return out
}

// call runs a tool and returns its structured answer, or the error text.
func (h *harness) call(token, tool string, args map[string]any) (map[string]any, string) {
	h.t.Helper()
	r := h.rpc(token, "tools/call", map[string]any{"name": tool, "arguments": args})
	if r.Error != nil {
		return nil, r.Error.Message
	}
	if r.Result["isError"] == true {
		return nil, r.Result["content"].([]any)[0].(map[string]any)["text"].(string)
	}
	out, _ := r.Result["structuredContent"].(map[string]any)
	return out, ""
}

func (h *harness) ok(token, tool string, args map[string]any) map[string]any {
	h.t.Helper()
	out, problem := h.call(token, tool, args)
	if problem != "" {
		h.t.Fatalf("%s %v: %s", tool, args, problem)
	}
	return out
}

func titles(found map[string]any) []string {
	var out []string
	for _, t := range found["tasks"].([]any) {
		out = append(out, t.(map[string]any)["title"].(string))
	}
	slices.Sort(out)
	return out
}

func TestInitializeAndListTools(t *testing.T) {
	h := newHarness(t)
	token := h.connect(h.Member).access
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		r := h.rpc(token, "initialize", map[string]any{"protocolVersion": version,
			"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
		if r.Error != nil || r.Result["protocolVersion"] != version {
			t.Errorf("initialize %s: %+v", version, r)
		}
	}
	res := h.Serve(mcpRequest(token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if res.Code != http.StatusAccepted {
		t.Errorf("initialized: %d %s", res.Code, res.Body)
	}

	list := h.rpc(token, "tools/list", map[string]any{})
	var names []string
	for _, raw := range list.Result["tools"].([]any) {
		tool := raw.(map[string]any)
		name := tool["name"].(string)
		names = append(names, name)
		hints, _ := tool["annotations"].(map[string]any)
		if tool["title"] == "" || tool["title"] == nil || hints == nil {
			t.Fatalf("%s has no title or hints: %v", name, tool)
		}
		reads := name != "add_task" && name != "add_subtask"
		if hints["readOnlyHint"] != reads || hints["destructiveHint"] != false || hints["openWorldHint"] != false {
			t.Errorf("%s hints: %v", name, hints)
		}
	}
	slices.Sort(names)
	want := []string{"add_subtask", "add_task", "find_tasks", "list_people", "list_projects", "whoami"}
	if !slices.Equal(names, want) {
		t.Errorf("tools %v", names)
	}
}

func TestToolsActAsTheTokensPerson(t *testing.T) {
	h := newHarness(t)
	h.AddProject("School Site")
	mira, omar := h.connect(h.Member).access, h.connect(h.Other).access

	who := h.ok(mira, "whoami", nil)
	if who["name"] != "Mira Member" || who["today"] != "2026-01-05" || who["weekday"] != "Monday" || who["timezone"] != "Asia/Kolkata" {
		t.Errorf("whoami %v", who)
	}
	if got := h.ok(omar, "whoami", nil)["name"]; got != "Omar Other" {
		t.Errorf("whoami for Omar: %v", got)
	}
	if got := fmt.Sprint(h.ok(mira, "list_projects", nil)["projects"]); got != "[School Site]" {
		t.Errorf("projects %s", got)
	}
	people := fmt.Sprint(h.ok(mira, "list_people", nil)["people"])
	if !strings.Contains(people, "Omar Other") || strings.Contains(people, "@") {
		t.Errorf("people must be names only: %s", people)
	}

	// Only a title: nothing is invented, and it is Mira's.
	made := h.ok(mira, "add_task", map[string]any{"title": "Order the chairs"})
	if made["due_date"] != nil || made["priority"] != nil || made["status"] != "To Do" ||
		fmt.Sprint(made["assignees"]) != "[Mira Member]" || made["url"] != coretest.BaseURL+"/tasks/1" || made["key"] != "UP-1" {
		t.Errorf("add_task %v", made)
	}
	full := h.ok(mira, "add_task", map[string]any{"title": "Fix the gate", "project": "school site",
		"description": "SECRET-DETAIL", "due_date": "2026-01-09", "priority": 1, "assignees": []string{"omar", "me"}})
	if full["project"] != "School Site" || full["due_date"] != "2026-01-09" || full["priority"] != float64(1) ||
		fmt.Sprint(full["assignees"]) != "[Mira Member Omar Other]" {
		t.Errorf("add_task with everything %v", full)
	}
	sub := h.ok(mira, "add_subtask", map[string]any{"parent": "up-2", "title": "Buy hinges"})
	if sub["parent"] != "UP-2" || sub["project"] != "School Site" || sub["due_date"] != nil {
		t.Errorf("add_subtask %v", sub)
	}
	if n := h.count(`SELECT count(*) FROM tasks WHERE source = 'claude' AND created_by = ? AND updated_by = ?`,
		h.Member.ID, h.Member.ID); n != 3 {
		t.Errorf("%d tasks carry Mira's name and source claude, want 3", n)
	}

	found := h.ok(mira, "find_tasks", nil)
	if got := titles(found); !slices.Equal(got, []string{"Buy hinges", "Fix the gate", "Order the chairs"}) {
		t.Errorf("find_tasks %v", got)
	}
	if raw, _ := json.Marshal(found); strings.Contains(string(raw), "SECRET-DETAIL") || strings.Contains(string(raw), "description") {
		t.Errorf("descriptions leaked: %s", raw)
	}
	if got := titles(h.ok(mira, "find_tasks", map[string]any{"query": "gate"})); !slices.Equal(got, []string{"Fix the gate"}) {
		t.Errorf("search %v", got)
	}
	if got := titles(h.ok(mira, "find_tasks", map[string]any{"project": "School Site"})); len(got) != 2 {
		t.Errorf("project filter %v", got)
	}

	// Omar sees what he is on (and its subtask), never Mira's own task.
	if got := titles(h.ok(omar, "find_tasks", nil)); !slices.Equal(got, []string{"Buy hinges", "Fix the gate"}) {
		t.Errorf("Omar finds %v", got)
	}
	if got := titles(h.ok(omar, "find_tasks", map[string]any{"query": "UP-1"})); len(got) != 0 {
		t.Errorf("Omar searching by key finds %v", got)
	}
	_, hidden := h.call(omar, "add_subtask", map[string]any{"parent": "UP-1", "title": "Sneak in"})
	_, missing := h.call(omar, "add_subtask", map[string]any{"parent": "UP-999", "title": "Sneak in"})
	if !strings.Contains(hidden, "UP-1") || strings.ReplaceAll(missing, "999", "1") != hidden {
		t.Errorf("a hidden parent must look missing: %q and %q", hidden, missing)
	}
	if h.count(`SELECT count(*) FROM tasks`) != 3 {
		t.Error("a task was added under an invisible parent")
	}
}

func TestToolsRefuseBadInput(t *testing.T) {
	h := newHarness(t)
	token := h.connect(h.Member).access
	h.ok(token, "add_task", map[string]any{"title": "Parent"})
	h.ok(token, "add_subtask", map[string]any{"parent": "UP-1", "title": "Child"})

	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"add_task", map[string]any{}, "title"},
		{"add_task", map[string]any{"title": "   "}, "title"},
		{"add_task", map[string]any{"title": strings.Repeat("a", 1001)}, "too long"},
		{"add_task", map[string]any{"title": "x", "description": strings.Repeat("a", maxDescription+1)}, "too long"},
		{"add_task", map[string]any{"title": "x", "due_date": "tomorrow"}, "date"},
		{"add_task", map[string]any{"title": "x", "due_date": "2026-02-30"}, "date"},
		{"add_task", map[string]any{"title": "x", "priority": 0}, "Priority"},
		{"add_task", map[string]any{"title": "x", "priority": 5}, "Priority"},
		{"add_task", map[string]any{"title": "x", "project": "Nowhere"}, "no project"},
		{"add_task", map[string]any{"title": "x", "assignees": []string{"Nobody"}}, "Nobody on the team"},
		{"add_task", map[string]any{"title": "x", "assignees": []string{" "}}, "by name"},
		{"add_task", map[string]any{"title": "x", "assignees": slices.Repeat([]string{"me"}, maxPeople+1)}, "too many"},
		// The acting person cannot be chosen, and there is no status to set.
		{"add_task", map[string]any{"title": "x", "user_id": 1}, "user_id"},
		{"add_task", map[string]any{"title": "x", "status": "done"}, "status"},
		{"add_subtask", map[string]any{"parent": "1", "title": "x"}, "key"},
		{"add_subtask", map[string]any{"parent": "UP-2", "title": "x"}, "one level"},
		{"find_tasks", map[string]any{"query": strings.Repeat("a", maxQueryText+1)}, "shorter"},
		{"delete_task", map[string]any{}, "unknown tool"},
		{"update_task", map[string]any{}, "unknown tool"},
	} {
		if _, problem := h.call(token, tc.tool, tc.args); !strings.Contains(problem, tc.want) {
			t.Errorf("%s %.80v: %q, want %q", tc.tool, tc.args, problem, tc.want)
		}
		h.later(3 * time.Second)
	}
	if n := h.count(`SELECT count(*) FROM tasks`); n != 2 {
		t.Errorf("%d tasks after refusals, want 2", n)
	}
}

func TestInternalErrorsStayInside(t *testing.T) {
	h := newHarness(t)
	token := h.connect(h.Member).access
	if _, err := h.DB.Exec(`DROP TABLE projects`); err != nil {
		t.Fatal(err)
	}
	_, problem := h.call(token, "list_projects", nil)
	if problem != errSorry.Error() {
		t.Errorf("leaked: %q", problem)
	}
}

func TestRepeatedTitleAndWriteLimit(t *testing.T) {
	h := newHarness(t)
	token, other := h.connect(h.Member).access, h.connect(h.Other).access
	add := func(title string) any { return h.ok(token, "add_task", map[string]any{"title": title})["key"] }

	first := add("Ring the printer")
	h.later(59 * time.Second)
	if again := add("Ring the printer"); again != first {
		t.Errorf("a retry made %v besides %v", again, first)
	}
	h.later(2 * time.Minute)
	if later := add("Ring the printer"); later == first {
		t.Error("a later task with the same title must be new")
	}

	h.later(time.Minute)
	for i := range 30 {
		add("Task " + strconv.Itoa(i))
	}
	if _, problem := h.call(token, "add_task", map[string]any{"title": "One too many"}); !strings.Contains(problem, "Wait a minute") {
		t.Errorf("31st write: %q", problem)
	}
	if _, problem := h.call(token, "add_subtask", map[string]any{"parent": "UP-1", "title": "x"}); !strings.Contains(problem, "Wait a minute") {
		t.Errorf("subtasks share the limit: %q", problem)
	}
	h.ok(token, "find_tasks", nil)                                   // reading is separate
	h.ok(other, "add_task", map[string]any{"title": "Mine is fine"}) // and so is each person
	h.later(time.Minute)
	add("Room again")
}

func TestMCPRefusesAnyoneWithoutAGoodToken(t *testing.T) {
	h := newHarness(t)
	p := h.connect(h.Member)
	const metadata = `resource_metadata="` + coretest.BaseURL + `/.well-known/oauth-protected-resource/mcp"`

	res := h.Serve(mcpRequest("", `{}`))
	if res.Code != 401 || res.Header().Get("WWW-Authenticate") != "Bearer "+metadata {
		t.Errorf("no token: %d %q", res.Code, res.Header().Get("WWW-Authenticate"))
	}
	for name, token := range map[string]string{"made up": "nonsense", "refresh token": p.refresh,
		"stored hash": hashed(p.access), "huge": strings.Repeat("a", 4000)} {
		res := h.Serve(mcpRequest(token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if res.Code != 401 || !strings.Contains(res.Header().Get("WWW-Authenticate"), metadata) {
			t.Errorf("%s: %d %q", name, res.Code, res.Header().Get("WWW-Authenticate"))
		}
	}
	// A web session is not a token, and neither is a token in the address.
	r := mcpRequest("", `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	r.AddCookie(h.session(h.Member))
	if res := h.Serve(r); res.Code != 401 {
		t.Errorf("cookie: %d", res.Code)
	}
	r = mcpRequest("", `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	r.URL.RawQuery = "access_token=" + p.access
	if res := h.Serve(r); res.Code != 401 {
		t.Errorf("token in the address: %d", res.Code)
	}
	// A token for some other resource is not for this one.
	if _, err := h.DB.Exec(`UPDATE oauth_tokens SET resource = 'https://other.example.com/mcp'`); err != nil {
		t.Fatal(err)
	}
	if status := h.ping(p.access); status != 401 {
		t.Errorf("other resource: %d", status)
	}
}

func TestMCPTransportLimits(t *testing.T) {
	h := newHarness(t)
	token := h.connect(h.Member).access
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	for origin, want := range map[string]int{
		"": 403, "null": 403, "https://evil.example.com": 403, "http://claude.ai": 403, "https://claude.ai.evil.example.com": 403,
		coretest.BaseURL: 200, "https://claude.ai": 200, "https://claude.com": 200,
	} {
		r := mcpRequest(token, ping)
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		if res := h.Serve(r); res.Code != want {
			t.Errorf("origin %q: %d, want %d", origin, res.Code, want)
		}
	}
	if status := h.ping(token); status != 200 {
		t.Errorf("no origin: %d", status)
	}
	// A foreign origin is refused even without a token.
	r := mcpRequest("", ping)
	r.Header.Set("Origin", "https://evil.example.com")
	if res := h.Serve(r); res.Code != 403 {
		t.Errorf("foreign origin, no token: %d", res.Code)
	}

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		r := mcpRequest(token, "")
		r.Method = method
		if res := h.Serve(r); res.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", method, res.Code)
		}
	}
	if res := h.Serve(mcpRequest(token, " \n["+ping+","+ping+"]")); res.Code != 400 {
		t.Errorf("batch: %d %s", res.Code, res.Body)
	}
	if res := h.Serve(mcpRequest(token, `{"x":"`+strings.Repeat("a", maxMCPBody)+`"}`)); res.Code != 413 {
		t.Errorf("large body: %d", res.Code)
	}
	// Nothing may hold a connection open. The newest protocol is the one that
	// can ask to.
	listen := mcpRequest(token, `{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{`+
		`"notifications":{"toolsListChanged":true},"_meta":{`+
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28",`+
		`"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},`+
		`"io.modelcontextprotocol/clientCapabilities":{}}}}`)
	listen.Header.Set("MCP-Protocol-Version", "2026-07-28")
	listen.Header.Set("Mcp-Method", "subscriptions/listen")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res := h.Serve(listen.WithContext(ctx))
	if ctx.Err() != nil || res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "method not found") {
		t.Errorf("subscriptions must be refused at once: %v %d %s", ctx.Err(), res.Code, res.Body)
	}

	h.later(2 * time.Minute)
	for range 240 {
		h.ping(token)
	}
	if status := h.ping(token); status != http.StatusTooManyRequests {
		t.Errorf("241st request in a minute: %d", status)
	}
}

func TestLastUsedIsRecorded(t *testing.T) {
	h := newHarness(t)
	token := h.connect(h.Member).access
	last := func() (s string) {
		h.RDB.QueryRow(`SELECT COALESCE(last_used_at,'') FROM oauth_grants`).Scan(&s)
		return s
	}
	if last() != "" {
		t.Fatal("used before use")
	}
	h.ping(token)
	first := last()
	h.later(time.Minute)
	h.ping(token)
	if first != core.Stamp(h.clock.Add(-time.Minute)) || last() != first {
		t.Errorf("last used %q then %q", first, last())
	}
	h.later(10 * time.Minute)
	h.ping(token)
	if last() != core.Stamp(h.clock) {
		t.Errorf("last used %q", last())
	}
}

// memory serves the official SDK client from the app, with no network.
type memory struct{ h *harness }

func (m memory) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme+"://"+r.URL.Host != coretest.BaseURL {
		return nil, fmt.Errorf("request left the app: %s", r.URL)
	}
	in := r.Clone(r.Context())
	in.Host, in.RemoteAddr, in.RequestURI = r.URL.Host, "192.0.2.1:1234", r.URL.RequestURI()
	if in.Body == nil {
		in.Body = http.NoBody
	}
	res := m.h.Serve(in).Result()
	res.Request = r
	return res, nil
}

// The official client finds its own way from a 401: resource metadata, server
// metadata, PKCE, consent, token, then tools.
func TestOfficialClientEndToEnd(t *testing.T) {
	h := newHarness(t)
	httpClient := &http.Client{Transport: memory{h}}
	cookie := h.session(h.Member)

	oauth, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		ClientIDMetadataDocumentConfig: &auth.ClientIDMetadataDocumentConfig{URL: codeClient},
		RedirectURL:                    codeBack,
		Client:                         httpClient,
		AuthorizationCodeFetcher: func(_ context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			// The person's browser.
			at, err := url.Parse(args.URL)
			if err != nil {
				return nil, err
			}
			form := h.consentForm(cookie, at.Query())
			form.Set("decision", "allow")
			p := location(t, h.submit(cookie, "/oauth/authorize", form)).Query()
			return &auth.AuthorizationResult{Code: p.Get("code"), State: p.Get("state"), Iss: p.Get("iss")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: mcpURL, HTTPClient: httpClient, OAuthHandler: oauth, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer session.Close()
	t.Logf("negotiated protocol %s", session.InitializeResult().ProtocolVersion)

	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 6 {
		t.Fatalf("list: %v %+v", err, list)
	}
	for _, call := range []*mcp.CallToolParams{
		{Name: "whoami"},
		{Name: "add_task", Arguments: map[string]any{"title": "From the official client"}},
		{Name: "find_tasks", Arguments: map[string]any{}},
	} {
		res, err := session.CallTool(ctx, call)
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", call.Name, err, res)
		}
	}
	if h.count(`SELECT count(*) FROM tasks WHERE source = 'claude' AND created_by = ?`, h.Member.ID) != 1 {
		t.Error("the task is not there")
	}

	// Assigning another person via Claude add_task / add_subtask notifies them (and Chat if P1);
	// retries within 60s do not duplicate.
	adminToken := h.connect(h.Admin).access
	p1 := 1
	h.ok(adminToken, "add_task", map[string]any{
		"title":     "Urgent via Claude",
		"priority":  p1,
		"assignees": []string{h.Member.Name},
	})
	h.ok(adminToken, "add_task", map[string]any{
		"title":     "Urgent via Claude",
		"priority":  p1,
		"assignees": []string{h.Member.Name},
	})
	if got := h.count(`SELECT count(*) FROM inbox WHERE user_id = ? AND kind = 'task_assigned'`, h.Member.ID); got != 1 {
		t.Errorf("claude add_task inbox = %d, want 1", got)
	}
	if len(h.Chats()) != 1 {
		t.Errorf("claude add_task chats = %v", h.Chats())
	}
	var tid int64
	if err := h.RDB.QueryRow(`SELECT id FROM tasks WHERE title = 'Urgent via Claude'`).Scan(&tid); err != nil {
		t.Fatal(err)
	}
	h.ok(adminToken, "add_subtask", map[string]any{
		"parent":    core.Key(tid),
		"title":     "Subtask via Claude",
		"assignees": []string{h.Other.Name},
	})
	if got := h.count(`SELECT count(*) FROM inbox WHERE user_id = ? AND kind = 'task_assigned'`, h.Other.ID); got != 1 {
		t.Errorf("claude add_subtask inbox = %d, want 1", got)
	}
}
