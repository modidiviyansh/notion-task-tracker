package core_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"updesk/internal/core/coretest"
)

// A refused UpTeam form comes back as it was typed.
func TestRefusedTeamFormsKeepTheText(t *testing.T) {
	env := coretest.New(t)
	env.AddProject("Alpha")
	beta := env.AddProject("Beta")

	for name, c := range map[string]struct {
		path string
		form url.Values
		want []string
	}{
		"add a person": {"/team/people", url.Values{"name": {"Priya Test"}, "email": {"mira@example.com"}, "role": {"admin"}},
			[]string{"already on the team", `value="Priya Test"`, `value="mira@example.com"`, `value="admin" selected`}},
		"edit a person": {"/team/people/" + id(env.Member), url.Values{"name": {"Mira Renamed"}, "email": {"omar@example.com"}, "role": {"admin"}},
			[]string{"already on the team", "<h1>Mira Member</h1>", `value="Mira Renamed"`, `value="omar@example.com"`, `value="admin" selected`}},
		"edit yourself": {"/team/people/" + id(env.Admin), url.Values{"name": {"Asha Typed"}, "email": {"new@example.com"}, "role": {"member"}},
			[]string{"Ask another admin", `value="Asha Typed"`, `value="admin@example.com" required maxlength="254" readonly`, `value="admin" selected`}},
		"add a project": {"/team/projects", url.Values{"name": {"alpha"}},
			[]string{"already exists", `name="name" value="alpha"`}},
		"rename a project": {"/team/projects/" + itoa(beta), url.Values{"name": {"ALPHA"}},
			[]string{"already exists", `value="ALPHA"`, `value="Alpha"`}},
	} {
		res := env.Post(env.Admin, c.path, c.form)
		if res.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, res.Code)
		}
		for _, want := range c.want {
			if !strings.Contains(res.Body.String(), want) {
				t.Errorf("%s: no %q", name, want)
			}
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
