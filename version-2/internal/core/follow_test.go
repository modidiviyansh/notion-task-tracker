package core_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestQuickFormGetsThePageInOneAnswer(t *testing.T) {
	env := coretest.New(t)
	env.Page("POST /go", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		env.Flash(w, "ok", "Saved it.")
		http.Redirect(w, r, r.PostFormValue("to"), http.StatusSeeOther)
	})
	env.Page("GET /there", func(w http.ResponseWriter, r *http.Request, u *core.User) {
		flash := ""
		if c, err := r.Cookie(env.FlashCookieName()); err == nil {
			flash = c.Value
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("there for " + u.Name + " " + r.Method + " q=" + r.URL.Query().Get("q") + " flash=" + flash))
	})
	u := env.AddUser("Asha Test", "asha@example.com", "member")
	send := func(to string, quick bool) (int, http.Header, string) {
		r := env.Request(u, "POST", "/go", strings.NewReader(url.Values{"to": {to}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if quick {
			r.Header.Set("Updesk-Quick", "1")
		}
		w := env.Serve(r)
		return w.Code, w.Result().Header, w.Body.String()
	}

	code, h, body := send("/there?q=1#part", true)
	if code != http.StatusOK || h.Get("Location") != "" || h.Get("Updesk-Location") != "/there?q=1#part" {
		t.Fatalf("got %d, Location %q, Updesk-Location %q", code, h.Get("Location"), h.Get("Updesk-Location"))
	}
	if !strings.HasPrefix(body, "there for Asha Test GET q=1 flash=") || strings.HasSuffix(body, "flash=") {
		t.Errorf("the page was not drawn with the queued message: %q", body)
	}

	if code, h, _ := send("/there", false); code != http.StatusSeeOther || h.Get("Location") != "/there" {
		t.Errorf("an ordinary form must still be redirected: %d %q", code, h.Get("Location"))
	}
	if code, h, _ := send("https://elsewhere.example.com/x", true); code != http.StatusSeeOther || h.Get("Location") == "" {
		t.Errorf("another site must be left to the browser: %d %q", code, h.Get("Location"))
	}
}

func TestPagesLoadedEarly(t *testing.T) {
	env := coretest.New(t)
	env.Page("GET /there", func(w http.ResponseWriter, r *http.Request, u *core.User) { w.Write([]byte("there")) })

	rules := env.Get(nil, "/speculation.json")
	if rules.Code != http.StatusOK || rules.Header().Get("Content-Type") != "application/speculationrules+json" {
		t.Fatalf("rules: %d %q", rules.Code, rules.Header().Get("Content-Type"))
	}
	page := env.Get(env.Member, "/there")
	if page.Header().Get("Speculation-Rules") != `"/speculation.json"` || page.Header().Get("Clear-Site-Data") != "" {
		t.Errorf("page headers: %v", page.Header())
	}
	if got := env.Post(env.Member, "/there", nil).Header().Get("Clear-Site-Data"); got != `"prefetchCache"` {
		t.Errorf("a change must drop early pages only, got %q", got)
	}

	early := func(flash bool) int {
		r := env.Request(env.Member, "GET", "/there", nil)
		r.Header.Set("Sec-Purpose", "prefetch")
		if flash {
			r.AddCookie(&http.Cookie{Name: env.FlashCookieName(), Value: "x"})
		}
		return env.Serve(r).Code
	}
	if early(false) != http.StatusOK || early(true) != http.StatusServiceUnavailable {
		t.Error("an early load must be refused only while a message is waiting")
	}
}
