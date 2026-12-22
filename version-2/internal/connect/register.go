// Package connect is UpConnect, how a person's Claude works in UpDesk: a small
// OAuth 2.1 authorization server, the protected resource metadata, the MCP
// endpoint with its tools, and the /connect page.
//
// It is the most exposed part of the app. The rules that keep it safe: only two
// hardcoded clients with exact redirect addresses, PKCE S256 on every code,
// secrets stored hashed, single-use codes, rotated refresh tokens, and the
// acting person always taken from the token.
package connect

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"io/fs"
	"sync"

	"updesk/internal/core"
	"updesk/internal/store"
)

//go:embed templates/*.html static
var files embed.FS

type service struct {
	app      *core.App
	store    *store.Store
	views    *core.Views
	resource string // "<base>/mcp", what every token is for
	csrfKey  []byte // signs consent forms; a restart voids open consent pages
	adding   sync.Mutex
}

// Register adds the routes of UpConnect.
func Register(app *core.App) {
	s := &service{
		app:      app,
		store:    store.New(app),
		views:    app.Views(files, "templates/*.html"),
		resource: app.Config.BaseURL + "/mcp",
		csrfKey:  make([]byte, 32),
	}
	rand.Read(s.csrfKey) // crypto/rand never fails

	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	app.Static("connect", static)

	app.Page("GET /connect", s.page)
	app.Page("POST /connect/{id}/disconnect", s.disconnect)

	app.Public("GET /.well-known/oauth-protected-resource", s.resourceMetadata)
	app.Public("GET /.well-known/oauth-protected-resource/mcp", s.resourceMetadata)
	app.Public("GET /.well-known/oauth-authorization-server", s.serverMetadata)
	app.Page("GET /oauth/authorize", s.consent)
	app.Page("POST /oauth/authorize", s.decide)
	app.Public("POST /oauth/token", s.token)

	app.Public("/mcp", s.mcpHandler())
}

// secret is 256 random bits, for codes and tokens.
func secret() string {
	raw := make([]byte, 32)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// hashed is how codes and tokens are stored.
func hashed(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
