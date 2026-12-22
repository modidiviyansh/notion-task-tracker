package hours_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func shows(t *testing.T, res *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", res.Code)
	}
	for _, w := range want {
		if !strings.Contains(res.Body.String(), w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

// A mistake in the form shows it again with what was typed still in it.
func TestRefusedEntryKeepsTheForm(t *testing.T) {
	e := setup(t)
	id := e.task("Fees", 0, e.Member)
	selected := `value="` + strconv.FormatInt(id, 10) + `" selected`
	shows(t, e.Post(e.Member, "/hours", entryForm(id, "2026-01-06", "1h 30m", "counted the receipts")),
		"Write hours like", selected, `name="day" value="2026-01-06"`, `value="1h 30m"`, `value="counted the receipts"`,
		"5 Jan to 11 Jan")

	// From the task page: the same, and it still goes back there afterwards.
	f := entryForm(id, today, "25", "counted the receipts")
	f.Set("next", "/tasks/1#hours")
	shows(t, e.Post(e.Member, "/hours", f), `value="counted the receipts"`, selected, `name="next" value="/tasks/1#hours"`)

	// A day still to come keeps the form too, even in a week not yet started.
	shows(t, e.Post(e.Member, "/hours", entryForm(id, "2026-01-20", "1", "too soon")), "has not happened", `value="too soon"`)

	// Nothing about a hidden task comes back with the form.
	hidden := e.task("Secret plan", 0, e.Other)
	res := e.Post(e.Member, "/hours", entryForm(hidden, today, "abc", ""))
	if strings.Contains(res.Body.String(), "Secret plan") {
		t.Error("a hidden task is named")
	}
}

// An admin keeps the reason typed when the week was submitted again meanwhile.
func TestRefusedSendBackKeepsTheNote(t *testing.T) {
	e := setup(t)
	id := e.task("Fees", 0, e.Member)
	e.post(e.Member, "/hours", entryForm(id, week, "2", ""), "ok")
	e.post(e.Member, "/hours/submit", url.Values{"week": {week}}, "ok")
	old := e.submittedAt(e.Member)
	review := "/hours/approvals/" + strconv.FormatInt(e.Member.ID, 10) + "/" + week
	e.post(e.Admin, review+"/reject", url.Values{"note": {"first"}, "submitted_at": {old}}, "ok")
	e.SetNow(time.Date(2026, 1, 14, 7, 0, 0, 0, time.UTC))
	e.post(e.Member, "/hours/submit", url.Values{"week": {week}}, "ok")

	shows(t, e.Post(e.Admin, review+"/reject", url.Values{"note": {"Tuesday is missing"}, "submitted_at": {old}}),
		"submitted again", `value="Tuesday is missing"`, `value="`+e.submittedAt(e.Member)+`"`)
}
