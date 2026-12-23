package tasks

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"updesk/internal/store"
)

var (
	editRE     = regexp.MustCompile(`(?s)<form class="card stack" method="post" action="/tasks/[0-9]+" data-guard>.*?</form>`)
	inputRE    = regexp.MustCompile(`<input\s[^>]*>`)
	selectRE   = regexp.MustCompile(`(?s)<select name="([^"]+)"[^>]*>(.*?)</select>`)
	selectedRE = regexp.MustCompile(`<option value="([^"]*)" selected>`)
	areaRE     = regexp.MustCompile(`(?s)<textarea name="body"[^>]*>(.*?)</textarea>`)
)

func attr(tag, name string) string {
	m := regexp.MustCompile(`\s` + name + `="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// submitted reads the edit form out of a task page as a browser would send it.
func submitted(t *testing.T, page string) url.Values {
	t.Helper()
	form := editRE.FindString(page)
	if form == "" {
		t.Fatal("no edit form")
	}
	v := url.Values{}
	for _, tag := range inputRE.FindAllString(form, -1) {
		if attr(tag, "type") == "checkbox" && !strings.Contains(tag, " checked") {
			continue
		}
		v.Add(attr(tag, "name"), attr(tag, "value"))
	}
	for _, m := range selectRE.FindAllStringSubmatch(form, -1) {
		o := selectedRE.FindStringSubmatch(m[2])
		if o == nil { // a browser sends the first option
			o = regexp.MustCompile(`<option value="([^"]*)"`).FindStringSubmatch(m[2])
		}
		v.Set(m[1], o[1])
	}
	// The parser drops one newline after <textarea>; submission sends CRLF.
	area := strings.TrimPrefix(areaRE.FindStringSubmatch(form)[1], "\n")
	v.Set("body", strings.ReplaceAll(html.UnescapeString(area), "\n", "\r\n"))
	return v
}

// Saving a page that nobody touched must change nothing, whatever the task holds.
func TestServedFormRoundTrips(t *testing.T) {
	e := setup(t)
	project := e.AddProject("Old wing")
	id := e.add(e.Member, store.NewTask{
		Title: `Say "hi" & <wave> 'now'`, Body: "\n\n  indented </textarea> & <b>\n\ttab\n", Status: "review",
		Priority: 3, DueDate: "2026-05-01", ProjectID: project, Assignees: []int64{e.Member.ID, e.Other.ID},
	})
	// Neither an archived project nor a deactivated person may be dropped by a save.
	e.exec(`UPDATE projects SET archived = 1`)
	e.exec(`UPDATE users SET active = 0 WHERE id = ?`, e.Other.ID)

	path := "/tasks/" + id64(id)
	form := submitted(t, e.page(e.Member, path, 200))
	want := e.editForm(id)
	for name := range want {
		if strings.Join(form[name], ",") != strings.Join(want[name], ",") && name != "assignee" {
			t.Errorf("%s served as %q, want %q", name, form[name], want[name])
		}
	}
	if len(form["assignee"]) != 2 {
		t.Errorf("assignees served: %v", form["assignee"])
	}
	before := e.task(id)
	e.SetNow(now.AddDate(0, 0, 1))
	e.post(e.Member, path, form, 303)
	after := e.task(id)
	if after.UpdatedAt != before.UpdatedAt || after.Body != before.Body || after.Title != before.Title || len(after.Assignees) != 2 {
		t.Errorf("an untouched page changed the task:\n%+v\n%+v", before, after)
	}
}
