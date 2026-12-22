package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	times := make([]time.Duration, 100)
	for i := range times {
		times[i] = time.Duration(i+1) * time.Millisecond
	}
	for p, want := range map[float64]time.Duration{50: 50, 95: 95, 99: 99, 100: 100} {
		if got := percentile(times, p); got != want*time.Millisecond {
			t.Errorf("p%v = %v", p, got)
		}
	}
	if percentile(nil, 95) != 0 || percentile(times[:1], 95) != time.Millisecond {
		t.Error("short lists")
	}
}

// fake is just enough of UpDesk. mode breaks it in one way.
func fake(t *testing.T, mode string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			if r.Header.Get("Authorization") != "Bearer b" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch mode {
			case "limited":
				w.WriteHeader(http.StatusTooManyRequests)
			case "tool error":
				io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"nope"}]}}`)
			default:
				io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"key\":\"UP-1\"}"}]}}`)
			}
			return
		}
		if c, err := r.Cookie("updesk_session"); err != nil || c.Value != "s" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			if mode == "refused write" {
				http.SetCookie(w, &http.Cookie{Name: "updesk_flash", Value: base64.RawURLEncoding.EncodeToString([]byte("error\nno"))})
			}
			http.Redirect(w, r, "/tasks/1", http.StatusSeeOther)
			return
		}
		io.WriteString(w, `<a href="/tasks/1">one</a><a href="/docs/2">two</a>`)
	}))
}

func TestRunAgainstAFakeServer(t *testing.T) {
	for _, c := range []struct {
		mode, session   string
		errors, limited bool
	}{
		{mode: "fine", session: "s"},
		{mode: "limited", session: "s", limited: true},
		{mode: "tool error", session: "s", errors: true},
		{mode: "refused write", session: "s", errors: true},
		{mode: "fine", session: "expired", errors: true},
	} {
		srv := fake(t, c.mode)
		st := run(context.Background(), &options{base: srv.URL, users: 4, duration: time.Second, // long enough for every kind on a slow runner
			think: time.Millisecond, accounts: []account{{Role: "admin", Session: c.session, Bearer: "b"}}})
		srv.Close()
		var out strings.Builder
		failed, p95 := st.report(&out, time.Second)
		limited := 0
		for _, n := range st.limited {
			limited += n
		}
		if (failed > 0) != c.errors || (limited > 0) != c.limited || p95 <= 0 {
			t.Errorf("%s/%s: failed %d, limited %d, p95 %v\n%s", c.mode, c.session, failed, limited, p95, out.String())
		}
		if c.mode == "fine" && c.session == "s" {
			for _, kind := range kindsInOrder {
				if len(st.times[kind]) == 0 {
					t.Errorf("no %s requests were made", kind)
				}
			}
		}
	}
}

func TestLoadAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	write := func(v any) {
		raw, _ := json.Marshal(v)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(map[string]any{"users": []account{{Session: "s"}}})
	if _, err := loadAccounts(path, ""); err == nil {
		t.Error("no bearer token: want an error")
	}
	got, err := loadAccounts(path, "given")
	if err != nil || got[0].Bearer != "given" {
		t.Errorf("%v %v", got, err)
	}
	write(map[string]any{"users": []account{}})
	if _, err := loadAccounts(path, "given"); err == nil {
		t.Error("no users: want an error")
	}
}
