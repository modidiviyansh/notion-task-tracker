package core_test

import (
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

var sixDigits = regexp.MustCompile(`\b\d{6}\b`)

// browser is a signed-out visitor who keeps cookies.
type browser struct {
	env     *coretest.Env
	ip      string
	cookies map[string]*http.Cookie
}

func visit(env *coretest.Env) *browser {
	return &browser{env: env, ip: "203.0.113.7", cookies: map[string]*http.Cookie{}}
}

func (b *browser) do(method, path string, form url.Values) *httptest.ResponseRecorder {
	r := b.env.Request(nil, method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.RemoteAddr = b.ip + ":1234"
	for _, c := range b.cookies {
		r.AddCookie(c)
	}
	w := b.env.Serve(r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return w
}

// askCode requests a code and returns it, "" when no email went out.
func (b *browser) askCode(t *testing.T, email, next string) string {
	t.Helper()
	before := len(b.env.Mails())
	w := b.do("POST", "/login", url.Values{"email": {email}, "next": {next}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login/code" {
		t.Fatalf("asking for a code: %d %q", w.Code, w.Header().Get("Location"))
	}
	mails := b.env.Mails()
	if len(mails) == before {
		return ""
	}
	return sixDigits.FindString(mails[len(mails)-1].Text)
}

func (b *browser) enter(code string) *httptest.ResponseRecorder {
	return b.do("POST", "/login/code", url.Values{"code": {code}})
}

func wrong(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

func count(t *testing.T, env *coretest.Env, query string, args ...any) (n int) {
	t.Helper()
	if err := env.RDB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSignInAndOut(t *testing.T) {
	env := coretest.New(t)
	b := visit(env)
	code := b.askCode(t, "  Mira@Example.com ", "/connect?x=1")
	if len(code) != 6 {
		t.Fatalf("no code emailed: %q", code)
	}
	if n := count(t, env, `SELECT count(*) FROM login_codes WHERE code_hash LIKE '%' || ? || '%'`, code); n != 0 {
		t.Fatal("code stored in the clear")
	}
	w := b.enter(" " + code[:3] + " " + code[3:])
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/connect?x=1" {
		t.Fatalf("sign in: %d %q", w.Code, w.Header().Get("Location"))
	}
	s := b.cookies["__Host-updesk_session"]
	if s == nil || !s.HttpOnly || !s.Secure || s.SameSite != http.SameSiteLaxMode || s.Path != "/" || s.MaxAge != 30*24*3600 {
		t.Fatalf("session cookie: %+v", s)
	}
	if n := count(t, env, `SELECT count(*) FROM sessions WHERE token_hash = ?`, s.Value); n != 0 {
		t.Fatal("session token stored in the clear")
	}
	// Signed in: a member is refused UpTeam rather than sent to sign in.
	if got := b.do("GET", "/team", nil).Code; got != http.StatusForbidden {
		t.Fatalf("member on /team: %d", got)
	}
	// A code works once.
	again := visit(env)
	again.cookies["updesk_login"] = &http.Cookie{Name: "updesk_login", Value: "bWlyYUBleGFtcGxlLmNvbQovCg"}
	if got := again.enter(code).Code; got != http.StatusUnauthorized {
		t.Fatalf("spent code: %d", got)
	}

	if got := b.do("POST", "/logout", nil); got.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", got.Code)
	}
	b.cookies["__Host-updesk_session"] = s // a copy of the cookie is dead too
	if got := b.do("GET", "/team", nil).Code; got != http.StatusSeeOther {
		t.Fatalf("after logout: %d", got)
	}
}

func TestUnknownAddressLooksTheSame(t *testing.T) {
	env := coretest.New(t)
	known, unknown := visit(env), visit(env)
	unknown.ip = "203.0.113.8"
	code := known.askCode(t, "mira@example.com", "")
	if got := unknown.askCode(t, "nobody@example.com", ""); got != "" {
		t.Fatal("a stranger was emailed")
	}
	strip := func(w *httptest.ResponseRecorder, email string) (int, string) {
		return w.Code, strings.ReplaceAll(w.Body.String(), email, "X")
	}
	// The same pages and answers, including after the attempts run out.
	for i := range 7 {
		c1, b1 := strip(known.enter(wrong(code)), "mira@example.com")
		c2, b2 := strip(unknown.enter(wrong(code)), "nobody@example.com")
		if c1 != c2 || b1 != b2 || c1 != http.StatusUnauthorized {
			t.Fatalf("attempt %d differs: %d vs %d", i, c1, c2)
		}
	}
}

func TestCodeAttemptsAndExpiry(t *testing.T) {
	env := coretest.New(t)
	start := time.Now()
	env.SetNow(start)

	b := visit(env)
	code := b.askCode(t, "mira@example.com", "")
	for range 5 {
		b.enter(wrong(code))
	}
	if got := b.enter(code).Code; got != http.StatusUnauthorized {
		t.Fatalf("right code after five wrong: %d", got)
	}

	env.SetNow(start.Add(2 * time.Minute))
	code = b.askCode(t, "mira@example.com", "")
	env.SetNow(start.Add(12*time.Minute + time.Second))
	if got := b.enter(code).Code; got != http.StatusUnauthorized {
		t.Fatalf("expired code: %d", got)
	}
}

func TestCodeRateLimits(t *testing.T) {
	env := coretest.New(t)
	start := time.Now()
	env.SetNow(start)
	b := visit(env)

	if b.askCode(t, "mira@example.com", "") == "" {
		t.Fatal("first code not sent")
	}
	env.SetNow(start.Add(30 * time.Second))
	if b.askCode(t, "mira@example.com", "") != "" {
		t.Fatal("second code within a minute")
	}
	for i := 1; i <= 4; i++ {
		env.SetNow(start.Add(time.Duration(i) * 2 * time.Minute))
		if b.askCode(t, "mira@example.com", "") == "" {
			t.Fatalf("code %d not sent", i+1)
		}
	}
	env.SetNow(start.Add(20 * time.Minute))
	if b.askCode(t, "mira@example.com", "") != "" {
		t.Fatal("sixth code within an hour")
	}
	env.SetNow(start.Add(62 * time.Minute))
	if b.askCode(t, "mira@example.com", "") == "" {
		t.Fatal("no code after the hour passed")
	}

	// 30 an hour from one address on the network, whoever they ask for.
	noisy := visit(env)
	noisy.ip = "198.51.100.1"
	for i := range 30 {
		noisy.askCode(t, "n"+strings.Repeat("o", i)+"@example.com", "")
	}
	if got := noisy.do("POST", "/login", url.Values{"email": {"omar@example.com"}}).Code; got != http.StatusTooManyRequests {
		t.Fatalf("31st request from one IP: %d", got)
	}
}

func TestDeactivatedAndExpired(t *testing.T) {
	env := coretest.New(t)
	r := env.Request(env.Member, "GET", "/connect", nil)
	env.Public("GET /connect", func(w http.ResponseWriter, r *http.Request) {
		if env.CurrentUser(r) == nil {
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	if got := env.Serve(r).Code; got != http.StatusOK {
		t.Fatalf("live session: %d", got)
	}
	now := time.Now()
	env.SetNow(now.Add(31 * 24 * time.Hour))
	if got := env.Serve(r).Code; got != http.StatusUnauthorized {
		t.Fatalf("expired session: %d", got)
	}
	env.SetNow(now)
	if _, err := env.DB.Exec(`UPDATE users SET active = 0 WHERE id = ?`, env.Member.ID); err != nil {
		t.Fatal(err)
	}
	if got := env.Serve(r).Code; got != http.StatusUnauthorized {
		t.Fatalf("deactivated person's session: %d", got)
	}
	if visit(env).askCode(t, "mira@example.com", "") != "" {
		t.Fatal("deactivated person was emailed a code")
	}
}

func TestRedirectsStayOnThisSite(t *testing.T) {
	for _, bad := range []string{
		"", "https://evil.example.com", "//evil.example.com", `/\evil.example.com`, "/\t/evil.example.com",
		"javascript:alert(1)", "tasks", "/login", "/login/code", "/logout", "/a\r\nSet-Cookie: x=1",
	} {
		if got := core.SafeNext(bad); got != "/" {
			t.Errorf("SafeNext(%q) = %q", bad, got)
		}
	}
	for _, good := range []string{"/", "/tasks/12", "/oauth/authorize?redirect_uri=https%3A%2F%2Fclaude.ai%2Fx&state=1"} {
		if got := core.SafeNext(good); got != good {
			t.Errorf("SafeNext(%q) = %q", good, got)
		}
	}

	env := coretest.New(t)
	b := visit(env)
	code := b.askCode(t, "mira@example.com", "https://evil.example.com/")
	if loc := b.enter(code).Header().Get("Location"); loc != "/" {
		t.Fatalf("redirected to %q", loc)
	}
	// A signed-out page visit remembers where it was going.
	w := env.Get(nil, "/team?page=2")
	if loc := w.Header().Get("Location"); loc != "/login?next=%2Fteam%3Fpage%3D2" {
		t.Fatalf("sign-in redirect %q", loc)
	}
}
