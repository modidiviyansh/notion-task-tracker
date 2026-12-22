package leave_test

import (
	"net/http"
	"strings"
	"testing"
)

// A refused request shows the form again with what was typed still in it.
func TestRefusedRequestKeepsTheForm(t *testing.T) {
	e := setup(t)
	e.ask(e.Member, "2026-02-10", "2026-02-12", "")
	f := form("2026-02-11", "2026-02-13", "a long explanation")
	res := e.Post(e.Member, "/leave", f)
	body := res.Body.String()
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", res.Code)
	}
	for _, want := range []string{"You already have leave", `<option value="sick" selected>`,
		`name="from" value="2026-02-11"`, `name="to" value="2026-02-13"`, ">\na long explanation</textarea>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	f.Set("half_day", "1")
	if body := e.Post(e.Member, "/leave", f).Body.String(); !strings.Contains(body, `name="half_day" value="1" checked`) {
		t.Error("the half day tick is lost")
	}
}
