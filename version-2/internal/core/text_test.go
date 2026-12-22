package core_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestMarkdownIsSafe(t *testing.T) {
	env := coretest.New(t)
	for _, src := range []string{
		`<script>alert(1)</script>`,
		`<img src=x onerror=alert(1)>`,
		`text <b onclick="x()">bold</b>`,
		`[go](javascript:alert(1))`,
		`[go](JaVaScRiPt:alert(1))`,
		`[go](javascript&#58;alert(1))`,
		`[go](&#x6A;avascript:alert(1))`,
		"[go](<java\tscript:alert(1)>)",
		`[go](data:text/html;base64,PHNjcmlwdD4=)`,
		`[go](vbscript:x)`,
		`[go](file:///etc/passwd)`,
		`![i](javascript:alert(1))`,
		`<javascript:alert(1)>`,
		"[go][r]\n\n[r]: javascript:alert(1)",
		`[![i](javascript:a)](javascript:b)`,
	} {
		out := strings.ToLower(string(env.Markdown(src)))
		for _, bad := range []string{"<script", "onerror", "onclick", `href="j`, `href="data`, `href="vb`, `href="file`, `src="j`, `href="&`} {
			if strings.Contains(out, bad) {
				t.Errorf("%q -> %q contains %q", src, out, bad)
			}
		}
	}
	out := string(env.Markdown("[a](https://example.com) [b](/docs/1) <mailto:a@example.com>\n\n- [x] done"))
	for _, want := range []string{`href="https://example.com"`, `href="/docs/1"`, `href="mailto:a@example.com"`, `checkbox`} {
		if !strings.Contains(out, want) {
			t.Errorf("lost %q in %q", want, out)
		}
	}
}

func TestMarkdownLinksTaskKeys(t *testing.T) {
	env := coretest.New(t)
	out := string(env.Markdown("See UP-12, (UP-3) and\nUP-4\n\n`UP-5` [UP-6](https://example.com) SETUP-7 UP-8x\n\n```\nUP-9\n```"))
	for _, want := range []string{`<a href="/tasks/12">UP-12</a>,`, `(<a href="/tasks/3">UP-3</a>)`,
		`<a href="/tasks/4">UP-4</a>`, `<code>UP-5</code>`, `<a href="https://example.com">UP-6</a>`} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in %q", want, out)
		}
	}
	for _, id := range []string{"5", "6", "7", "8", "9"} {
		if strings.Contains(out, `/tasks/`+id+`"`) {
			t.Errorf("UP-%s should not be linked: %q", id, out)
		}
	}
	if !strings.Contains(out, "and\n<a") {
		t.Errorf("line break lost: %q", out)
	}
}

func TestSmallRules(t *testing.T) {
	if got := core.TaskRefs("UP-2: fix (UP-10) UP-2 setup-3 XUP-4 UP-0"); !reflect.DeepEqual(got, []int64{2, 10}) {
		t.Error(got)
	}
	if got := core.FTSQuery(`fix "the" OR (UP-12) *`); got != `"fix"* "the"* "OR"* "UP"* "12"*` {
		t.Error(got)
	}
	if got := core.FTSQuery(` "*() `); got != "" {
		t.Error(got)
	}
	// 20:00 UTC on 31 December is already 1 January in India.
	late := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	if core.Day(late) != "2027-01-01" || core.Stamp(late) != "2026-12-31T20:00:00Z" {
		t.Error(core.Day(late), core.Stamp(late))
	}
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{"2026-01-05": "5 Jan", "2027-03-09": "9 Mar 2027", "2026-12-31T20:00:00Z": "1 Jan 2027", "": "", "soon": ""} {
		if got := core.FormatDate(in, now); got != want {
			t.Errorf("FormatDate(%q) = %q", in, got)
		}
	}
	if core.FormatMinutes(45) != "45m" || core.FormatMinutes(120) != "2h" || core.FormatMinutes(150) != "2h 30m" {
		t.Error("durations")
	}
	if core.Initials("asha k. rao") != "AR" || core.Initials("Mira") != "M" || core.Initials(" ") != "?" {
		t.Error("initials")
	}
	if core.Slug("  Smart Pay (v2)! ") != "smart-pay-v2" || core.Key(12) != "UP-12" {
		t.Error("slug or key")
	}
	if core.ChatEscape("<users/all>") != "‹users/all›" {
		t.Error("chat escape")
	}
}

func TestConfig(t *testing.T) {
	load := func(kv map[string]string) (core.Config, error) {
		return core.LoadConfig(func(k string) string { return kv[k] })
	}
	c, err := load(map[string]string{"UPDESK_BASE_URL": "https://desk.example.com/", "UPDESK_ADMIN_EMAILS": " A@Example.com, b@example.com ,"})
	if err != nil || c.BaseURL != "https://desk.example.com" || c.Port != "8080" || c.DataDir != ".local" ||
		!reflect.DeepEqual(c.AdminEmails, []string{"a@example.com", "b@example.com"}) || c.Dev {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err := load(map[string]string{"UPDESK_DEV": "1"}); err != nil || !c.Dev || c.BaseURL != "http://localhost:8080" {
		t.Fatal(c, err)
	}
	for name, bad := range map[string]map[string]string{
		"dev over https": {"UPDESK_DEV": "1", "UPDESK_BASE_URL": "https://desk.example.com"},
		"bad admin":      {"UPDESK_BASE_URL": "https://desk.example.com", "UPDESK_ADMIN_EMAILS": "nobody"},
		"base with path": {"UPDESK_BASE_URL": "https://desk.example.com/app"},
		"not a URL":      {"UPDESK_BASE_URL": "desk.example.com"},
		"key, no sender": {"UPDESK_BASE_URL": "https://desk.example.com", "RESEND_API_KEY": "k"},
		"odd dev value":  {"UPDESK_BASE_URL": "https://desk.example.com", "UPDESK_DEV": "maybe"},
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := core.New(core.Config{BaseURL: "https://desk.example.com", Dev: true, DataDir: t.TempDir()}); err == nil {
		t.Error("New accepted dev mode over https")
	}
}
