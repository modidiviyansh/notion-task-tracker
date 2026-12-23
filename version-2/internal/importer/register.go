// Package importer: Notion CSV import, CSV export and the demo data.
package importer

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html
var templates embed.FS

type importer struct {
	app   *core.App
	store *store.Store
	views *core.Views
}

// Register adds /team/import, /team/export and the "import" and "seed-demo"
// commands.
func Register(app *core.App) {
	im := &importer{app: app, store: store.New(app), views: app.Views(templates, "templates/*.html")}
	im.forgetPending()
	app.AdminPage("GET /team/import", im.form)
	app.AdminPage("POST /team/import", im.upload)
	app.AdminPage("GET /team/export", im.export)
	app.RegisterCommand("import", im.command)
	app.RegisterCommand("seed-demo", im.seedDemo)
}

// command is "updesk import file.csv". It acts as an admin and applies at once.
func (im *importer) command(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: updesk import <file.csv>")
	}
	f, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer f.Close()
	u, err := im.actingAdmin(ctx)
	if err != nil {
		return err
	}
	p, err := im.plan(ctx, f)
	if err != nil {
		return err
	}
	res, err := im.store.Import(ctx, u, p.rows, true)
	if err != nil {
		return err
	}
	p.unlinked(res.Unlinked)
	fmt.Printf("Imported %d rows: %d new, %d updated.\n", p.Read, res.Created, res.Updated)
	for _, g := range p.Groups() {
		fmt.Printf("%s: %d\n", g.Kind, g.Count)
		for _, n := range g.Examples {
			fmt.Printf("  row %d %s\n", n.Row, strings.TrimSpace(n.Detail))
		}
	}
	for _, m := range p.Unmatched {
		fmt.Printf("Nobody on the team is called %q (%d tasks)\n", m.Name, m.Count)
	}
	return nil
}

// actingAdmin is who command-line imports are recorded as: the first configured
// admin, else the longest-standing active one.
func (im *importer) actingAdmin(ctx context.Context) (*core.User, error) {
	first := ""
	if len(im.app.Config.AdminEmails) > 0 {
		first = im.app.Config.AdminEmails[0]
	}
	u := &core.User{}
	err := im.app.RDB.QueryRowContext(ctx, `SELECT id, email, name, role, active, is_manager FROM users
		WHERE role = 'admin' AND active = 1 ORDER BY email = ? DESC, id LIMIT 1`, first).
		Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager)
	if err != nil {
		return nil, fmt.Errorf("no admin to import as (set UPDESK_ADMIN_EMAILS): %w", err)
	}
	return u, nil
}
