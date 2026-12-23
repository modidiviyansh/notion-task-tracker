package core_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"updesk/internal/core"
	"updesk/internal/core/coretest"
)

func TestTeamManagerRole(t *testing.T) {
	env := coretest.New(t)
	choice := func(email string) string {
		t.Helper()
		var role string
		var manager bool
		if err := env.RDB.QueryRow(`SELECT role, is_manager FROM users WHERE email = ?`, email).Scan(&role, &manager); err != nil {
			t.Fatal(err)
		}
		if manager {
			return role + "+manager"
		}
		return role
	}
	env.Post(env.Admin, "/team/people", url.Values{"name": {"Tara"}, "email": {"tara@example.com"}, "role": {"manager"}})
	if got := choice("tara@example.com"); got != "member+manager" {
		t.Fatalf("added: %s", got)
	}
	path := "/team/people/" + id(env.Member)
	edit := func(role string) {
		t.Helper()
		res := env.Post(env.Admin, path, url.Values{"name": {"Mira Member"}, "email": {env.Member.Email}, "role": {role}})
		if res.Code != http.StatusSeeOther {
			t.Fatalf("edit to %s: %d", role, res.Code)
		}
	}
	for role, want := range map[string]string{"manager": "member+manager", "member": "member"} {
		edit(role)
		if got := choice(env.Member.Email); got != want {
			t.Errorf("%s: %s", role, got)
		}
	}
	edit("manager")
	page := env.Get(env.Admin, path).Body.String()
	if !strings.Contains(page, `<option value="manager" selected>Team manager</option>`) {
		t.Error("the form does not show the manager choice")
	}
	if list := env.Get(env.Admin, "/team").Body.String(); !strings.Contains(list, `<span class="pill pill-info">Team manager</span>`) {
		t.Error("the list does not name the manager")
	}
	edit("admin") // choosing Admin clears is_manager
	if got := choice(env.Member.Email); got != "admin" {
		t.Errorf("admin: %s", got)
	}
}

// People and roles, import and export, stay with admins.
func TestTeamManagersAreNotAdmins(t *testing.T) {
	env := coretest.New(t)
	lead := env.AddManager("Tara Lead", "tara@example.com")
	if !lead.IsLead() || lead.IsAdmin() || !env.Admin.IsLead() || env.Member.IsLead() || (*core.User)(nil).IsLead() {
		t.Fatal("IsLead is wrong")
	}
	if got := env.Get(lead, "/team").Code; got != http.StatusForbidden {
		t.Errorf("GET /team: %d", got)
	}
	for _, path := range []string{"/team/people", "/team/people/" + id(env.Member), "/team/people/" + id(lead),
		"/team/people/" + id(env.Member) + "/deactivate", "/team/projects"} {
		form := url.Values{"name": {"x"}, "email": {"x@example.com"}, "role": {"admin"}}
		if got := env.Post(lead, path, form).Code; got != http.StatusForbidden {
			t.Errorf("POST %s: %d", path, got)
		}
	}
	env.LeadPage("GET /lead-only", func(w http.ResponseWriter, _ *http.Request, _ *core.User) {})
	for u, want := range map[*core.User]int{env.Admin: 200, lead: 200, env.Member: 403, nil: 303} {
		if got := env.Get(u, "/lead-only").Code; got != want {
			t.Errorf("lead page: %d, want %d", got, want)
		}
	}
}

func TestDecides(t *testing.T) {
	env := coretest.New(t)
	lead := env.AddManager("Tara Lead", "tara@example.com")
	other := env.AddManager("Uma Lead", "uma@example.com")
	may := func(u *core.User) (names string) {
		t.Helper()
		cond, args := core.Decides(u, "p")
		if err := env.RDB.QueryRow(`SELECT COALESCE(group_concat(name, ',' ORDER BY id), '') FROM users p WHERE `+cond,
			args...).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	if got := may(env.Admin); got != "Asha Admin,Mira Member,Omar Other,Tara Lead,Uma Lead" {
		t.Errorf("admin: %s", got)
	}
	if got := may(lead); got != "Mira Member,Omar Other" { // not themselves, an admin or another manager
		t.Errorf("manager: %s", got)
	}
	if got := may(env.Member) + may(nil); got != "" {
		t.Errorf("member: %s", got)
	}
	// What they are now counts, not what they were when the request began.
	if _, err := env.DB.Exec(`UPDATE users SET is_manager = 0 WHERE id = ?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if got := may(other); got != "" {
		t.Errorf("demoted: %s", got)
	}
}
