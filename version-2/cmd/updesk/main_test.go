package main

import (
	"net/http"
	"testing"

	"updesk/internal/core/coretest"
)

// Registering every feature must not clash, and every menu entry must lead
// somewhere.
func TestEveryMenuEntryAnswers(t *testing.T) {
	env := coretest.New(t)
	register(env.App)
	for _, path := range []string{"/", "/board", "/tasks", "/docs", "/hours", "/leave", "/analytics",
		"/notices", "/links", "/connect", "/team", "/team/import", "/team/export"} {
		if got := env.Get(env.Admin, path).Code; got != http.StatusOK {
			t.Errorf("GET %s as admin: status %d", path, got)
		}
		if got := env.Get(nil, path).Code; got != http.StatusSeeOther {
			t.Errorf("GET %s signed out: status %d, want redirect to sign-in", path, got)
		}
	}
}
