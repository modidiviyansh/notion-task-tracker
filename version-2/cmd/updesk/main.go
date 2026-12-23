// Command updesk is The Uplift Co's team desk: one program, one SQLite file.
//
//	updesk [serve] | backup | import <csv> | seed-demo
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"updesk/internal/analytics"
	"updesk/internal/connect"
	"updesk/internal/core"
	"updesk/internal/docs"
	"updesk/internal/home"
	"updesk/internal/hours"
	"updesk/internal/importer"
	"updesk/internal/inbox"
	"updesk/internal/jobs"
	"updesk/internal/leave"
	"updesk/internal/projects"
	"updesk/internal/search"
	"updesk/internal/tasks"
)

func register(app *core.App) {
	tasks.Register(app)
	projects.Register(app)
	docs.Register(app)
	hours.Register(app)
	leave.Register(app)
	home.Register(app)
	analytics.Register(app)
	connect.Register(app)
	jobs.Register(app)
	importer.Register(app)
	inbox.Register(app)
	search.Register(app)
}

func run(ctx context.Context, args []string) error {
	cfg, err := core.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}
	app, err := core.New(cfg)
	if err != nil {
		return err
	}
	defer app.Close()
	register(app)
	return app.Run(ctx, args)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "updesk:", err)
		stop()
		os.Exit(1)
	}
}
