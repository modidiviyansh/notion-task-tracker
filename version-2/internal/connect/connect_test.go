package connect

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

const (
	verifier = "test-verifier-0123456789-abcdefghijklmnopqrstuvwxyz"
	codeBack = "http://localhost:53682/callback"
	mcpURL   = coretest.BaseURL + "/mcp"
)

func challenge(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type harness struct {
	*coretest.Env
	t     *testing.T
	clock time.Time
}

// newHarness is an app with UpConnect on a frozen clock: Monday 5 January 2026,
// 10:00 in India. It is far from the real time, so nothing may use time.Now.
func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{Env: coretest.New(t), t: t}
	h.clock = time.Date(2026, 1, 5, 4, 30, 0, 0, time.UTC)
	h.Now = func() time.Time { return h.clock }
	Register(h.App)
	return h
}

func (h *harness) later(d time.Duration) { h.clock = h.clock.Add(d) }

func (h *harness) session(u *core.User) *http.Cookie {
	h.t.Helper()
	c, err := h.StartSession(h.t.Context(), u.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

func (h *harness) browse(c *http.Cookie, path string) *httptest.ResponseRecorder {
	h.t.Helper()
	r := h.Request(nil, http.MethodGet, path, nil)
	if c != nil {
		r.AddCookie(c)
	}
	return h.Serve(r)
}

func (h *harness) submit(c *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	h.t.Helper()
	r := h.Request(nil, http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c != nil {
		r.AddCookie(c)
	}
	return h.Serve(r)
}

func request(client, redirect string) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {client},
		"redirect_uri":          {redirect},
		"state":                 {`st "<&>+=% 1`},
		"code_challenge":        {challenge(verifier)},
		"code_challenge_method": {"S256"},
		"resource":              {mcpURL},
	}
}

var hiddenRE = regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`)

// consentForm loads the consent page and returns what its form would send.
func (h *harness) consentForm(c *http.Cookie, q url.Values) url.Values {
	h.t.Helper()
	res := h.browse(c, "/oauth/authorize?"+q.Encode())
	if res.Code != http.StatusOK {
		h.t.Fatalf("consent page: %d %s", res.Code, res.Body)
	}
	_, form, ok := strings.Cut(res.Body.String(), `action="/oauth/authorize"`)
	if !ok {
		h.t.Fatal("no consent form")
	}
	v := url.Values{}
	for _, m := range hiddenRE.FindAllStringSubmatch(form, -1) {
		v.Set(m[1], html.UnescapeString(m[2]))
	}
	return v
}

func location(t *testing.T, res *httptest.ResponseRecorder) *url.URL {
	t.Helper()
	if res.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want a redirect: %s", res.Code, res.Body)
	}
	u, err := url.Parse(res.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func (h *harness) approve(u *core.User, client, redirect string) string {
	h.t.Helper()
	c := h.session(u)
	form := h.consentForm(c, request(client, redirect))
	form.Set("decision", "allow")
	code := location(h.t, h.submit(c, "/oauth/authorize", form)).Query().Get("code")
	if code == "" {
		h.t.Fatal("no code")
	}
	return code
}

// post is the token request as Claude sends it: from a server, with no cookies
// and no browser headers.
func (h *harness) post(form url.Values) (*httptest.ResponseRecorder, map[string]any) {
	h.t.Helper()
	r := httptest.NewRequest(http.MethodPost, coretest.BaseURL+"/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := h.Serve(r)
	out := map[string]any{}
	json.Unmarshal(res.Body.Bytes(), &out)
	return res, out
}

func exchangeForm(code, client, redirect string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {mcpURL}}
}

func refreshForm(token, client string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {client}}
}

type pair struct{ access, refresh string }

// connect runs the whole approval for u with Claude Code.
func (h *harness) connect(u *core.User) pair {
	h.t.Helper()
	res, out := h.post(exchangeForm(h.approve(u, codeClient, codeBack), codeClient, codeBack))
	if res.Code != http.StatusOK {
		h.t.Fatalf("token: %d %s", res.Code, res.Body)
	}
	return pair{out["access_token"].(string), out["refresh_token"].(string)}
}

func (h *harness) wantInvalidGrant(form url.Values) {
	h.t.Helper()
	res, out := h.post(form)
	if res.Code != http.StatusBadRequest || out["error"] != "invalid_grant" || out["access_token"] != nil {
		h.t.Fatalf("want invalid_grant, got %d %s", res.Code, res.Body)
	}
}

func (h *harness) count(query string, args ...any) (n int) {
	h.t.Helper()
	if err := h.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestMetadata(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		var m struct {
			Resource string   `json:"resource"`
			Servers  []string `json:"authorization_servers"`
		}
		res := h.browse(nil, path)
		if err := json.Unmarshal(res.Body.Bytes(), &m); err != nil || res.Code != 200 {
			t.Fatalf("%s: %d %v", path, res.Code, err)
		}
		if m.Resource != mcpURL || len(m.Servers) != 1 || m.Servers[0] != coretest.BaseURL {
			t.Errorf("%s: %+v", path, m)
		}
	}
	var m map[string]any
	res := h.browse(nil, "/.well-known/oauth-authorization-server")
	if err := json.Unmarshal(res.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(m)
	want, _ := json.Marshal(map[string]any{
		"issuer":                                         coretest.BaseURL,
		"authorization_endpoint":                         coretest.BaseURL + "/oauth/authorize",
		"token_endpoint":                                 coretest.BaseURL + "/oauth/token",
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"client_id_metadata_document_supported":          true,
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"response_types_supported":                       []string{"code"},
		"authorization_response_iss_parameter_supported": true,
	})
	if string(got) != string(want) {
		t.Errorf("server metadata\n got %s\nwant %s", got, want)
	}
}

func TestAuthorizeSignsInFirstAndComesBack(t *testing.T) {
	h := newHarness(t)
	path := "/oauth/authorize?" + request(claudeClient, claudeRedirect).Encode()
	to := location(t, h.browse(nil, path))
	if to.Path != "/login" || to.Query().Get("next") != path || core.SafeNext(to.Query().Get("next")) != path {
		t.Fatalf("sign-in would lose the request: %s", to)
	}
	// Signed out, the form grants nothing either.
	form := request(claudeClient, claudeRedirect)
	form.Set("decision", "allow")
	if to := location(t, h.submit(nil, "/oauth/authorize", form)); to.Path != "/login" {
		t.Fatalf("signed-out approval went to %s", to)
	}
	if h.count(`SELECT count(*) FROM oauth_codes`) != 0 {
		t.Fatal("a code was made without a session")
	}
}

func TestConsentPageAndApproval(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	for _, tc := range []struct{ client, redirect, name, host, formAction string }{
		{claudeClient, claudeRedirect, "Claude", "claude.ai", "form-action 'self' https://claude.ai https://claude.com"},
		{codeClient, codeBack, "Claude Code", "localhost:53682", "form-action 'self' http://localhost:53682"},
		{codeClient, "http://127.0.0.1:8/callback", "Claude Code", "127.0.0.1:8", "form-action 'self' http://127.0.0.1:8"},
	} {
		q := request(tc.client, tc.redirect)
		res := h.browse(c, "/oauth/authorize?"+q.Encode())
		body, csp := res.Body.String(), res.Header().Get("Content-Security-Policy")
		if res.Code != 200 || !strings.Contains(body, tc.name) || !strings.Contains(body, tc.host) || !strings.Contains(body, "Mira Member") {
			t.Fatalf("%s: %d %s", tc.name, res.Code, body)
		}
		if !strings.HasSuffix(csp, tc.formAction) || !strings.Contains(csp, "frame-ancestors 'none'") || res.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s headers: %s", tc.name, csp)
		}
		// Looking grants nothing.
		if h.count(`SELECT count(*) FROM oauth_codes`) != 0 {
			t.Fatal("GET made a code")
		}

		form := h.consentForm(c, q)
		form.Set("decision", "allow")
		to := location(t, h.submit(c, "/oauth/authorize", form))
		if got := to.Scheme + "://" + to.Host + to.Path; got != tc.redirect {
			t.Fatalf("redirected to %s, want %s", got, tc.redirect)
		}
		p := to.Query()
		if p.Get("state") != q.Get("state") || p.Get("iss") != coretest.BaseURL || len(p.Get("code")) < 40 {
			t.Errorf("answer: %v", p)
		}
		var stored string
		if err := h.RDB.QueryRow(`SELECT code_hash FROM oauth_codes`).Scan(&stored); err != nil || stored != hashed(p.Get("code")) {
			t.Fatalf("code is not stored hashed: %q %v", stored, err)
		}
		if res, _ := h.post(exchangeForm(p.Get("code"), tc.client, tc.redirect)); res.Code != 200 {
			t.Fatalf("exchange: %d %s", res.Code, res.Body)
		}

		form.Set("decision", "deny")
		p = location(t, h.submit(c, "/oauth/authorize", form)).Query()
		if p.Get("error") != "access_denied" || p.Has("code") || p.Get("iss") != coretest.BaseURL || p.Get("state") != q.Get("state") {
			t.Errorf("deny: %v", p)
		}
	}
}

func TestAuthorizeNeverRedirectsToAnUntrustedAddress(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	with := func(client, redirect string) string { return request(client, redirect).Encode() }
	edit := func(f func(url.Values)) string {
		q := request(claudeClient, claudeRedirect)
		f(q)
		return q.Encode()
	}
	cases := map[string]string{
		"unknown client":                     with("https://evil.example.com/client", claudeRedirect),
		"no client":                          edit(func(q url.Values) { q.Del("client_id") }),
		"no redirect":                        edit(func(q url.Values) { q.Del("redirect_uri") }),
		"two redirects":                      edit(func(q url.Values) { q.Add("redirect_uri", "https://evil.example.com/") }),
		"two clients":                        edit(func(q url.Values) { q.Add("client_id", codeClient) }),
		"two states":                         edit(func(q url.Values) { q.Add("state", "x") }),
		"long state":                         edit(func(q url.Values) { q.Set("state", strings.Repeat("a", maxState+1)) }),
		"newline in state":                   edit(func(q url.Values) { q.Set("state", "a\nb") }),
		"huge query":                         edit(func(q url.Values) { q.Set("junk", strings.Repeat("a", maxQuery)) }),
		"broken query":                       with(claudeClient, claudeRedirect) + "&x=%zz",
		"redirect for code client on claude": with(claudeClient, codeBack),
		"redirect for claude on code client": with(codeClient, claudeRedirect),
	}
	for _, bad := range []string{
		"https://claude.ai/api/mcp/auth_callback/", "https://claude.ai/api/mcp/auth_callback?x=1",
		"https://claude.ai/api/mcp/auth_callback#x", "http://claude.ai/api/mcp/auth_callback",
		"https://claude.ai.evil.example.com/api/mcp/auth_callback", "https://CLAUDE.ai/api/mcp/auth_callback",
		"https://claude.com/api/mcp/auth_callback",
	} {
		cases["claude "+bad] = with(claudeClient, bad)
	}
	for _, bad := range []string{
		"https://localhost:1/callback", "http://localhost/callback", "http://localhost:0/callback",
		"http://localhost:65536/callback", "http://localhost:08/callback", "http://localhost:80/callback/",
		"http://localhost:80/other", "http://localhost:80/callback?next=x", "http://localhost:80/callback#f",
		"http://localhost:80@evil.example.com/callback", "http://evil@localhost:80/callback",
		"http://localhost.evil.example.com:80/callback", "http://127.0.0.2:80/callback",
		"http://[::1]:80/callback", "http://localhost:80/x/../callback", "http://localhost:80/callback\n",
		"javascript:alert(1)", "//localhost:80/callback",
	} {
		cases["code "+bad] = with(codeClient, bad)
	}
	for name, query := range cases {
		res := h.browse(c, "/oauth/authorize?"+query)
		if res.Code != http.StatusBadRequest || res.Header().Get("Location") != "" {
			t.Errorf("%s: %d to %q", name, res.Code, res.Header().Get("Location"))
		}
		// The same request posted is refused the same way.
		form, _ := url.ParseQuery(query)
		if len(query) > maxQuery || name == "broken query" {
			continue
		}
		form.Set("decision", "allow")
		h.later(3 * time.Second) // stay under the rate limit
		res = h.submit(c, "/oauth/authorize", form)
		if res.Code != http.StatusBadRequest || res.Header().Get("Location") != "" {
			t.Errorf("%s posted: %d to %q", name, res.Code, res.Header().Get("Location"))
		}
		h.later(3 * time.Second)
	}
	if h.count(`SELECT count(*) FROM oauth_codes`) != 0 {
		t.Error("a code was made for a refused request")
	}
}

func TestAuthorizeSendsProtocolErrorsBack(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	for name, tc := range map[string]struct {
		key, value, want string
	}{
		"implicit flow":  {"response_type", "token", "unsupported_response_type"},
		"no PKCE":        {"code_challenge", "", "invalid_request"},
		"plain PKCE":     {"code_challenge_method", "plain", "invalid_request"},
		"no method":      {"code_challenge_method", "", "invalid_request"},
		"short":          {"code_challenge", "abc", "invalid_request"},
		"other resource": {"resource", "https://evil.example.com/mcp", "invalid_target"},
		"empty resource": {"resource", "", "invalid_target"},
	} {
		q := request(claudeClient, claudeRedirect)
		q.Set(tc.key, tc.value)
		to := location(t, h.browse(c, "/oauth/authorize?"+q.Encode()))
		p := to.Query()
		if !strings.HasPrefix(to.String(), claudeRedirect+"?") || p.Get("error") != tc.want || p.Has("code") ||
			p.Get("state") != q.Get("state") || p.Get("iss") != coretest.BaseURL {
			t.Errorf("%s: %s", name, to)
		}
	}
	// No resource at all means this one.
	q := request(claudeClient, claudeRedirect)
	q.Del("resource")
	if form := h.consentForm(c, q); form.Get("resource") != mcpURL {
		t.Errorf("default resource %q", form.Get("resource"))
	}
}

func TestConsentCannotBeForged(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	good := h.consentForm(c, request(codeClient, codeBack))
	good.Set("decision", "allow")
	with := func(k, v string) url.Values {
		f := url.Values{}
		for key, val := range good {
			f[key] = val
		}
		f.Set(k, v)
		return f
	}
	refused := func(name string, res *httptest.ResponseRecorder, status int) {
		t.Helper()
		if res.Code != status || res.Header().Get("Location") != "" {
			t.Errorf("%s: %d to %q", name, res.Code, res.Header().Get("Location"))
		}
	}
	refused("no token", h.submit(c, "/oauth/authorize", with("csrf", "")), 403)
	refused("wrong token", h.submit(c, "/oauth/authorize", with("csrf", "x")), 403)
	refused("another port", h.submit(c, "/oauth/authorize", with("redirect_uri", "http://localhost:1/callback")), 403)
	refused("another challenge", h.submit(c, "/oauth/authorize", with("code_challenge", challenge("x"))), 403)
	refused("another state", h.submit(c, "/oauth/authorize", with("state", "x")), 403)
	refused("another session", h.submit(h.session(h.Member), "/oauth/authorize", good), 403)
	refused("another person", h.submit(h.session(h.Other), "/oauth/authorize", good), 403)
	refused("no decision", h.submit(c, "/oauth/authorize", with("decision", "maybe")), 400)

	// Another site posting the right values is stopped before the handler.
	r := h.Request(nil, http.MethodPost, "/oauth/authorize", strings.NewReader(good.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", "https://evil.example.com")
	r.AddCookie(c)
	refused("cross-site", h.Serve(r), 403)

	// Values in the address do not count, only the form's.
	refused("query only", h.submit(c, "/oauth/authorize?"+good.Encode(), url.Values{}), 400)

	if h.count(`SELECT count(*) FROM oauth_codes`) != 0 {
		t.Fatal("a forged approval made a code")
	}
}

func TestAuthorizeIsRateLimited(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	path := "/oauth/authorize?" + request(claudeClient, claudeRedirect).Encode()
	for range 30 {
		h.browse(c, path)
	}
	if res := h.browse(c, path); res.Code != http.StatusTooManyRequests {
		t.Errorf("31st request: %d", res.Code)
	}
}

func TestCodeExchange(t *testing.T) {
	h := newHarness(t)
	code := h.approve(h.Member, codeClient, codeBack)
	res, out := h.post(exchangeForm(code, codeClient, codeBack))
	if res.Code != 200 || out["token_type"] != "Bearer" || out["expires_in"] != float64(3600) ||
		res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	access, refresh := out["access_token"].(string), out["refresh_token"].(string)
	if access == refresh || len(access) < 40 {
		t.Fatal("weak tokens")
	}
	for _, token := range []string{access, refresh} {
		if h.count(`SELECT count(*) FROM oauth_tokens WHERE token_hash = ?`, hashed(token)) != 1 ||
			h.count(`SELECT count(*) FROM oauth_tokens WHERE token_hash = ?`, token) != 0 {
			t.Fatal("tokens must be stored hashed, and only hashed")
		}
	}
	// A code works once.
	h.wantInvalidGrant(exchangeForm(code, codeClient, codeBack))
}

func TestCodeExchangeRefusals(t *testing.T) {
	h := newHarness(t)
	for name, change := range map[string][2]string{
		"wrong verifier": {"code_verifier", strings.Repeat("a", 50)},
		"short verifier": {"code_verifier", "abc"},
		"other client":   {"client_id", claudeClient},
		"unknown client": {"client_id", "nobody"},
		"other redirect": {"redirect_uri", "http://localhost:1/callback"},
		"other resource": {"resource", "https://evil.example.com/mcp"},
	} {
		code := h.approve(h.Member, codeClient, codeBack)
		form := exchangeForm(code, codeClient, codeBack)
		form.Set(change[0], change[1])
		t.Log(name)
		h.wantInvalidGrant(form)
		// One wrong try spends the code.
		h.wantInvalidGrant(exchangeForm(code, codeClient, codeBack))
		h.later(5 * time.Second)
	}

	// Expiry: still good at 59 seconds, gone at 60.
	code := h.approve(h.Member, codeClient, codeBack)
	h.later(59 * time.Second)
	if res, _ := h.post(exchangeForm(code, codeClient, codeBack)); res.Code != 200 {
		t.Fatalf("at 59s: %d %s", res.Code, res.Body)
	}
	code = h.approve(h.Member, codeClient, codeBack)
	h.later(60 * time.Second)
	h.wantInvalidGrant(exchangeForm(code, codeClient, codeBack))

	h.wantInvalidGrant(exchangeForm("never-issued", codeClient, codeBack))

	// Deactivated between approving and exchanging.
	code = h.approve(h.Other, codeClient, codeBack)
	if _, err := h.DB.Exec(`UPDATE users SET active = 0 WHERE id = ?`, h.Other.ID); err != nil {
		t.Fatal(err)
	}
	h.wantInvalidGrant(exchangeForm(code, codeClient, codeBack))
}

func TestTokenRequestMustBeWellFormed(t *testing.T) {
	h := newHarness(t)
	code := h.approve(h.Member, codeClient, codeBack)
	form := exchangeForm(code, codeClient, codeBack)
	check := func(name, contentType, target string, body string, want string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, coretest.BaseURL+target, strings.NewReader(body))
		r.Header.Set("Content-Type", contentType)
		res := h.Serve(r)
		if res.Code != 400 || !strings.Contains(res.Body.String(), `"`+want+`"`) {
			t.Errorf("%s: %d %s", name, res.Code, res.Body)
		}
	}
	const urlencoded = "application/x-www-form-urlencoded"
	check("json", "application/json", "/oauth/token", `{}`, "invalid_request")
	check("in the address", urlencoded, "/oauth/token?"+form.Encode(), "", "unsupported_grant_type")
	check("password grant", urlencoded, "/oauth/token", "grant_type=password", "unsupported_grant_type")
	check("repeated", urlencoded, "/oauth/token", form.Encode()+"&code=x", "invalid_request")
	check("too large", urlencoded, "/oauth/token", form.Encode()+"&x="+strings.Repeat("a", maxTokenForm), "invalid_request")
	for _, key := range []string{"code", "client_id", "redirect_uri", "code_verifier"} {
		short := exchangeForm(code, codeClient, codeBack)
		short.Del(key)
		check("without "+key, urlencoded, "/oauth/token", short.Encode(), "invalid_request")
	}
	check("refresh without token", urlencoded, "/oauth/token", "grant_type=refresh_token&client_id=x", "invalid_request")

	// None of that spent the code, and a cross-origin POST is fine here: there
	// are no cookies to ride on.
	r := httptest.NewRequest(http.MethodPost, coretest.BaseURL+"/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", urlencoded)
	r.Header.Set("Origin", "https://claude.ai")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if res := h.Serve(r); res.Code != 200 {
		t.Errorf("cross-origin exchange: %d %s", res.Code, res.Body)
	}
	if res := h.browse(nil, "/oauth/token"); res.Code != 404 {
		t.Errorf("GET /oauth/token: %d", res.Code)
	}
}

func TestTokenEndpointIsRateLimited(t *testing.T) {
	h := newHarness(t)
	for range 120 {
		h.post(refreshForm("guess", codeClient))
	}
	res, _ := h.post(refreshForm("guess", codeClient))
	if res.Code != http.StatusTooManyRequests || res.Header().Get("Retry-After") == "" {
		t.Errorf("121st request: %d", res.Code)
	}
}

func TestRefreshRotatesAndReuseRevokesEverything(t *testing.T) {
	h := newHarness(t)
	first := h.connect(h.Member)
	bystander := h.connect(h.Member) // a second approval of the same person

	h.later(2 * time.Hour) // the access token has run out; refresh still works
	if status := h.ping(first.access); status != 401 {
		t.Fatalf("expired access token: %d", status)
	}
	res, out := h.post(refreshForm(first.refresh, codeClient))
	if res.Code != 200 {
		t.Fatalf("refresh: %d %s", res.Code, res.Body)
	}
	second := pair{out["access_token"].(string), out["refresh_token"].(string)}
	if second.refresh == first.refresh || second.access == first.access {
		t.Fatal("not rotated")
	}
	if status := h.ping(second.access); status != 200 {
		t.Fatalf("new access token: %d", status)
	}

	// The spent token comes back: everything from that approval dies.
	h.wantInvalidGrant(refreshForm(first.refresh, codeClient))
	h.wantInvalidGrant(refreshForm(second.refresh, codeClient))
	if status := h.ping(second.access); status != 401 {
		t.Errorf("access token after reuse: %d", status)
	}
	if h.count(`SELECT count(*) FROM oauth_grants WHERE revoked_at IS NOT NULL`) != 1 {
		t.Error("exactly the one grant should be revoked")
	}
	if res, _ := h.post(refreshForm(bystander.refresh, codeClient)); res.Code != 200 {
		t.Errorf("the other approval was hit too: %d", res.Code)
	}
}

func TestRefreshRefusals(t *testing.T) {
	h := newHarness(t)
	p := h.connect(h.Member)
	h.wantInvalidGrant(refreshForm("never-issued", codeClient))
	h.wantInvalidGrant(refreshForm(p.access, codeClient))
	h.wantInvalidGrant(refreshForm(p.refresh, claudeClient))
	form := refreshForm(p.refresh, codeClient)
	form.Set("resource", "https://evil.example.com/mcp")
	h.wantInvalidGrant(form)
	// None of those spent it.
	res, out := h.post(refreshForm(p.refresh, codeClient))
	if res.Code != 200 {
		t.Fatalf("refresh after refusals: %d %s", res.Code, res.Body)
	}
	next := out["refresh_token"].(string)

	h.later(refreshLife)
	h.wantInvalidGrant(refreshForm(next, codeClient))

	q := h.connect(h.Other)
	if _, err := h.DB.Exec(`UPDATE users SET active = 0 WHERE id = ?`, h.Other.ID); err != nil {
		t.Fatal(err)
	}
	h.wantInvalidGrant(refreshForm(q.refresh, codeClient))
	if status := h.ping(q.access); status != 401 {
		t.Errorf("deactivated person's access token: %d", status)
	}
}

func TestDeactivatingInUpTeamCutsClaudeOff(t *testing.T) {
	h := newHarness(t)
	p := h.connect(h.Member)
	code := h.approve(h.Member, codeClient, codeBack)
	res := h.Post(h.Admin, "/team/people/"+itoa(h.Member.ID)+"/deactivate", url.Values{})
	if res.Code != http.StatusSeeOther {
		t.Fatalf("deactivate: %d %s", res.Code, res.Body)
	}
	if status := h.ping(p.access); status != 401 {
		t.Errorf("access token: %d", status)
	}
	h.wantInvalidGrant(refreshForm(p.refresh, codeClient))
	h.wantInvalidGrant(exchangeForm(code, codeClient, codeBack))
}

func TestConnectPageAndDisconnect(t *testing.T) {
	h := newHarness(t)
	c := h.session(h.Member)
	body := h.browse(c, "/connect").Body.String()
	for _, want := range []string{
		mcpURL,
		"https://claude.ai/customize/connectors?modal=add-custom-connector&amp;connectorName=UpDesk&amp;connectorUrl=" +
			"https%3A%2F%2Fupdesk.example.com%2Fmcp",
		"claude mcp add --transport http updesk " + mcpURL,
		"Nothing hooked up yet.",
	} {
		if !strings.Contains(strings.ToLower(body), strings.ToLower(want)) {
			t.Errorf("/connect lacks %q", want)
		}
	}
	if res := h.browse(c, "/static/connect/connect.js"); res.Code != 200 {
		t.Errorf("script: %d", res.Code)
	}

	p := h.connect(h.Member)
	pending := h.approve(h.Member, codeClient, codeBack)
	body = h.browse(c, "/connect").Body.String()
	var id int64
	if err := h.RDB.QueryRow(`SELECT id FROM oauth_grants`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := "/connect/" + itoa(id) + "/disconnect"
	if !strings.Contains(body, path) || !strings.Contains(body, "Claude Code") {
		t.Fatalf("the approval is not listed: %s", body)
	}
	// Someone else, an admin included, neither sees nor cuts it.
	for _, u := range []*core.User{h.Other, h.Admin} {
		if strings.Contains(h.browse(h.session(u), "/connect").Body.String(), path) {
			t.Errorf("%s sees another person's apps", u.Name)
		}
		if res := h.submit(h.session(u), path, url.Values{}); res.Code != 404 {
			t.Errorf("%s disconnecting: %d", u.Name, res.Code)
		}
	}
	if status := h.ping(p.access); status != 200 {
		t.Fatalf("still connected: %d", status)
	}

	if to := location(t, h.submit(c, path, url.Values{})); to.Path != "/connect" {
		t.Fatalf("went to %s", to)
	}
	if status := h.ping(p.access); status != 401 {
		t.Errorf("after disconnect: %d", status)
	}
	h.wantInvalidGrant(refreshForm(p.refresh, codeClient))
	h.wantInvalidGrant(exchangeForm(pending, codeClient, codeBack))
	if strings.Contains(h.browse(c, "/connect").Body.String(), path) {
		t.Error("still listed")
	}
	if res := h.submit(c, path, url.Values{}); res.Code != 404 {
		t.Errorf("twice: %d", res.Code)
	}
}

// A lead is warned that the connection covers every task.
func TestConsentWarnsLeads(t *testing.T) {
	h := newHarness(t)
	lead := h.AddManager("Tara Lead", "tara@example.com")
	const warning = "covers every open task"
	for u, want := range map[*core.User]string{h.Admin: "You are an admin", lead: "You are a team manager", h.Member: ""} {
		page := h.browse(h.session(u), "/oauth/authorize?"+request(codeClient, codeBack).Encode()).Body.String()
		if want == "" && strings.Contains(page, warning) {
			t.Errorf("%s is warned", u.Name)
		}
		if want != "" && !strings.Contains(page, want+", so that "+warning) {
			t.Errorf("%s is not warned", u.Name)
		}
	}
}
