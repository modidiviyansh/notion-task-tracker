// Package jobs: the scheduler, Chat alerts, backups and the GitHub webhook.
package jobs

import (
	"net/http"

	"updesk/internal/core"
)

// Register starts the scheduler with the server and adds the GitHub webhook,
// which stays off while GITHUB_WEBHOOK_SECRET is unset.
func Register(app *core.App) {
	s := newScheduler(app)
	app.Background(s.run)

	if app.Config.GitHubWebhookSecret == "" {
		app.Public("POST /hooks/github", http.NotFound)
		return
	}
	app.Public("POST /hooks/github", githubHook(app))
}
