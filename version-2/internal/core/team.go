package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// roleManager is the third choice of role in UpTeam. It is stored as a member
// with is_manager set.
const roleManager = "manager"

// RoleChoice is the person's role as UpTeam names it: "admin", "manager" or
// "member".
func (u User) RoleChoice() string {
	if u.IsManager && !u.IsAdmin() {
		return roleManager
	}
	return u.Role
}

// setChoice sets Role and IsManager from a role choice. Anything that is not a
// choice is kept as the Role, for the caller to refuse.
func (u *User) setChoice(choice string) {
	u.Role, u.IsManager = choice, choice == roleManager
	if u.IsManager {
		u.Role = RoleMember
	}
}

// UpTeam: people and projects, admins only. CSV import and export
// (/team/import, /team/export) belong to the importer package.

type project struct {
	ID         int64
	Name, Slug string
	Archived   bool
}

type teamData struct {
	People   []User
	Projects []project
	Pager    Pager
	// After a refusal: why, and what had been typed.
	Error, NewProject string
	Add               User
}

type personData struct {
	Person User
	Typed  User // what the edit form holds
	Self   bool // the admin looking is this person
	Listed bool // named in UPDESK_ADMIN_EMAILS
	Error  string
}

// refusal is a message for the admin, not a fault.
type refusal string

func (e refusal) Error() string { return string(e) }

const maxName = 80

// cleanName returns "" for a name that is empty or too long.
func cleanName(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)), " ")
	if len([]rune(s)) > maxName {
		return ""
	}
	return s
}

func (a *App) registerTeam() {
	a.AdminPage("GET /team", a.teamPage)
	a.AdminPage("POST /team/people", a.addPerson)
	a.AdminPage("GET /team/people/{id}", a.personPage)
	a.AdminPage("POST /team/people/{id}", a.editPerson)
	a.AdminPage("POST /team/people/{id}/deactivate", a.deactivate)
	a.AdminPage("POST /team/people/{id}/activate", a.activate)
	a.AdminPage("POST /team/projects", a.addProject)
	a.AdminPage("POST /team/projects/{id}", a.renameProject)
	a.AdminPage("POST /team/projects/{id}/archive", a.archiveProject)
}

func (a *App) teamPage(w http.ResponseWriter, r *http.Request, u *User) {
	a.showTeam(w, r, u, teamData{})
}

// showTeam renders UpTeam. d carries a refused form, if there was one.
func (a *App) showTeam(w http.ResponseWriter, r *http.Request, u *User, d teamData) {
	ctx := r.Context()
	rows, err := a.RDB.QueryContext(ctx, `SELECT id, email, name, role, active, is_manager FROM users
		ORDER BY active DESC, name COLLATE NOCASE, id LIMIT ? OFFSET ?`, PageSize+1, (PageNumber(r)-1)*PageSize)
	if err != nil {
		a.ServerError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var p User
		if err := rows.Scan(&p.ID, &p.Email, &p.Name, &p.Role, &p.Active, &p.IsManager); err != nil {
			a.ServerError(w, r, err)
			return
		}
		d.People = append(d.People, p)
	}
	if err := rows.Err(); err != nil {
		a.ServerError(w, r, err)
		return
	}
	d.Pager = NewPager(r, len(d.People) > PageSize)
	d.People = d.People[:min(len(d.People), PageSize)]

	prows, err := a.RDB.QueryContext(ctx, `SELECT id, name, slug, archived FROM projects
		ORDER BY archived, name COLLATE NOCASE LIMIT 200`)
	if err != nil {
		a.ServerError(w, r, err)
		return
	}
	defer prows.Close()
	for prows.Next() {
		var p project
		if err := prows.Scan(&p.ID, &p.Name, &p.Slug, &p.Archived); err != nil {
			a.ServerError(w, r, err)
			return
		}
		if d.Error != "" && p.ID == pathID(r) {
			p.Name = r.PostFormValue("name") // a refused rename
		}
		d.Projects = append(d.Projects, p)
	}
	if err := prows.Err(); err != nil {
		a.ServerError(w, r, err)
		return
	}
	a.ui.Render(w, r, u, "team.html", Page{Title: "UpTeam", Nav: "team", Data: d, Status: refusedStatus(d.Error)})
}

func refusedStatus(why string) int {
	if why == "" {
		return http.StatusOK
	}
	return http.StatusBadRequest
}

// teamDone reports the outcome of a change and goes back.
func (a *App) teamDone(w http.ResponseWriter, r *http.Request, u *User, back, ok string, err error) {
	var no refusal
	switch {
	case err == nil:
		a.Flash(w, "ok", ok)
	case errors.As(err, &no):
		a.Flash(w, "error", string(no))
	case errors.Is(err, sql.ErrNoRows):
		a.NotFound(w, r, u)
		return
	default:
		a.ServerError(w, r, err)
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (a *App) person(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id int64) (User, error) {
	var p User
	err := q.QueryRowContext(ctx, `SELECT id, email, name, role, active, is_manager FROM users WHERE id = ?`, id).
		Scan(&p.ID, &p.Email, &p.Name, &p.Role, &p.Active, &p.IsManager)
	return p, err
}

func (a *App) listed(email string) bool {
	return slices.Contains(a.Config.AdminEmails, strings.ToLower(email))
}

// personForm reads and checks name, email and role.
func personForm(r *http.Request) (User, error) {
	var p User
	if p.Name = cleanName(r.PostFormValue("name")); p.Name == "" {
		return p, refusal("Enter a name of up to 80 characters.")
	}
	email, ok := cleanEmail(r.PostFormValue("email"))
	if !ok {
		return p, refusal("That is not an email address.")
	}
	p.Email = email
	p.setChoice(r.PostFormValue("role"))
	if p.Role != RoleAdmin && p.Role != RoleMember {
		return p, refusal("Choose a role.")
	}
	return p, nil
}

const emailTaken = refusal("Someone with that email is already on the team.")

func (a *App) addPerson(w http.ResponseWriter, r *http.Request, u *User) {
	p, err := personForm(r)
	if err == nil {
		_, err = a.DB.ExecContext(r.Context(), `INSERT INTO users (email, name, role, is_manager, active, created_at) VALUES (?,?,?,?,1,?)`,
			p.Email, p.Name, p.Role, p.IsManager, Stamp(a.Now()))
		if IsUnique(err) {
			err = emailTaken
		}
	}
	var no refusal
	if errors.As(err, &no) {
		add := User{Name: r.PostFormValue("name"), Email: r.PostFormValue("email")}
		add.setChoice(r.PostFormValue("role"))
		a.showTeam(w, r, u, teamData{Error: string(no), Add: add})
		return
	}
	a.teamDone(w, r, u, "/team", p.Name+" is on the team. They can sign in now.", err)
}

func (a *App) personPage(w http.ResponseWriter, r *http.Request, u *User) {
	a.showPerson(w, r, u, "")
}

// showPerson renders one person. why is set when an edit was refused, and the
// form then holds what was typed, except where it may not be changed.
func (a *App) showPerson(w http.ResponseWriter, r *http.Request, u *User, why string) {
	p, err := a.person(r.Context(), a.RDB, pathID(r))
	if errors.Is(err, sql.ErrNoRows) {
		a.NotFound(w, r, u)
		return
	}
	if err != nil {
		a.ServerError(w, r, err)
		return
	}
	d := personData{Person: p, Typed: p, Self: p.ID == u.ID, Listed: a.listed(p.Email), Error: why}
	if why != "" {
		d.Typed.Name = r.PostFormValue("name")
		if !d.Self && !d.Listed {
			d.Typed.Email = r.PostFormValue("email")
			d.Typed.setChoice(r.PostFormValue("role"))
		}
	}
	a.ui.Render(w, r, u, "person.html", Page{Title: p.Name, Nav: "team", Data: d, Status: refusedStatus(why)})
}

func (a *App) editPerson(w http.ResponseWriter, r *http.Request, u *User) {
	id := pathID(r)
	ctx := r.Context()
	p, err := personForm(r)
	if err == nil {
		err = a.Tx(ctx, func(tx *sql.Tx) error {
			old, err := a.person(ctx, tx, id)
			if err != nil {
				return err
			}
			changed := !strings.EqualFold(old.Email, p.Email)
			if (changed || old.Role != p.Role) && old.ID == u.ID {
				return refusal("Ask another admin to change your own email or role.")
			}
			if (changed || p.Role != RoleAdmin) && a.listed(old.Email) {
				return refusal("This admin is set in the server configuration; their email and role are fixed.")
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET name = ?, role = ?, is_manager = ? WHERE id = ?`,
				p.Name, p.Role, p.IsManager, id); err != nil {
				return err
			}
			if changed {
				// The new address may be a different person: end the old access first.
				if err := a.endAccess(ctx, tx, id); err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, `UPDATE users SET email = ? WHERE id = ?`, p.Email, id)
				if IsUnique(err) {
					return emailTaken
				}
				if err != nil {
					return err
				}
			}
			return keepAnAdmin(ctx, tx)
		})
	}
	var no refusal
	if errors.As(err, &no) {
		a.showPerson(w, r, u, string(no))
		return
	}
	a.teamDone(w, r, u, "/team/people/"+strconv.FormatInt(id, 10), "Saved.", err)
}

// keepAnAdmin stops two admins from removing each other at the same moment.
func keepAnAdmin(ctx context.Context, tx *sql.Tx) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE role = 'admin' AND active = 1`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return refusal("The team needs at least one active admin.")
	}
	return nil
}

func (a *App) deactivate(w http.ResponseWriter, r *http.Request, u *User) {
	id := pathID(r)
	ctx := r.Context()
	err := a.Tx(ctx, func(tx *sql.Tx) error {
		p, err := a.person(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.ID == u.ID {
			return refusal("You cannot deactivate yourself.")
		}
		if a.listed(p.Email) {
			return refusal("This admin is set in the server configuration and cannot be deactivated here.")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = ?`, id); err != nil {
			return err
		}
		if err := a.endAccess(ctx, tx, id); err != nil {
			return err
		}
		return keepAnAdmin(ctx, tx)
	})
	a.teamDone(w, r, u, "/team", "Deactivated. They are signed out and their Claude is disconnected.", err)
}

func (a *App) activate(w http.ResponseWriter, r *http.Request, u *User) {
	res, err := a.DB.ExecContext(r.Context(), `UPDATE users SET active = 1 WHERE id = ?`, pathID(r))
	a.teamDone(w, r, u, "/team", "Welcome back: they can sign in again.", changedOne(res, err))
}

// changedOne turns an update that matched nothing into sql.ErrNoRows.
func changedOne(res sql.Result, err error) error {
	if IsUnique(err) {
		return refusal("A project with a name like that already exists.")
	}
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

func projectForm(r *http.Request) (name, slug string, err error) {
	name = cleanName(r.PostFormValue("name"))
	if slug = Slug(name); slug == "" {
		return "", "", refusal("Give the project a name of up to 80 characters, with a letter or number in it.")
	}
	return name, slug, nil
}

func (a *App) addProject(w http.ResponseWriter, r *http.Request, u *User) {
	name, slug, err := projectForm(r)
	if err == nil {
		var res sql.Result
		res, err = a.DB.ExecContext(r.Context(), `INSERT INTO projects (name, slug, created_at) VALUES (?,?,?)`,
			name, slug, Stamp(a.Now()))
		err = changedOne(res, err)
	}
	var no refusal
	if errors.As(err, &no) {
		a.showTeam(w, r, u, teamData{Error: string(no), NewProject: r.PostFormValue("name")})
		return
	}
	a.teamDone(w, r, u, "/team", "Project added. Tag tasks with #"+slug+".", err)
}

func (a *App) renameProject(w http.ResponseWriter, r *http.Request, u *User) {
	name, slug, err := projectForm(r)
	if err == nil {
		var res sql.Result
		res, err = a.DB.ExecContext(r.Context(), `UPDATE projects SET name = ?, slug = ? WHERE id = ?`, name, slug, pathID(r))
		err = changedOne(res, err)
	}
	var no refusal
	if errors.As(err, &no) {
		a.showTeam(w, r, u, teamData{Error: string(no)})
		return
	}
	a.teamDone(w, r, u, "/team", "Project renamed.", err)
}

func (a *App) archiveProject(w http.ResponseWriter, r *http.Request, u *User) {
	archived, done := 0, "Project restored."
	if r.PostFormValue("archived") == "1" {
		archived, done = 1, "Project archived."
	}
	res, err := a.DB.ExecContext(r.Context(), `UPDATE projects SET archived = ? WHERE id = ?`, archived, pathID(r))
	a.teamDone(w, r, u, "/team", done, changedOne(res, err))
}
