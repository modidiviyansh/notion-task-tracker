package core

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const themeCookie = "updesk_theme"

func theme(r *http.Request) string {
	if c, err := r.Cookie(themeCookie); err == nil && (c.Value == "dark" || c.Value == "auto") {
		return c.Value
	}
	return "light"
}

func (a *App) setTheme(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.BadRequest(w, r, nil, "That form could not be read.")
		return
	}
	switch v := r.PostFormValue("theme"); v {
	case "dark", "auto":
		http.SetCookie(w, a.cookie(themeCookie, v, "/", 365*24*time.Hour))
	default:
		http.SetCookie(w, a.cookie(themeCookie, "", "/", -1))
	}
	http.Redirect(w, r, localPath(r.PostFormValue("next")), http.StatusSeeOther)
}

func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	var one int
	if err := a.RDB.QueryRowContext(r.Context(), "SELECT 1").Scan(&one); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok\n"))
}

// serveRoot serves a PWA file that has to live at the top level.
func (a *App) serveRoot(file, contentType string) {
	data, err := coreFiles.ReadFile("static/" + file)
	if err != nil {
		panic(err)
	}
	// Filled in on the first request: by then every package has added its files.
	body := sync.OnceValue(func() []byte {
		return []byte(strings.ReplaceAll(string(data), "__VERSION__", a.assetsVersion()))
	})
	a.Public("GET /"+file, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(body())
	})
}

// assetsVersion changes whenever any static file does.
func (a *App) assetsVersion() string {
	var tags []string
	for name, tag := range a.assets {
		tags = append(tags, name+tag)
	}
	sort.Strings(tags)
	sum := sha256.Sum256([]byte(strings.Join(tags, "|")))
	return hex.EncodeToString(sum[:6])
}

func (a *App) registerCore() {
	static, err := fs.Sub(coreFiles, "static")
	if err != nil {
		panic(err)
	}
	a.Static("core", static)
	a.ui = a.Views(coreFiles, "templates/pages/*.html")

	a.serveRoot("manifest.webmanifest", "application/manifest+json")
	a.serveRoot("sw.js", "text/javascript; charset=utf-8")
	a.serveRoot("speculation.json", "application/speculationrules+json")

	a.Public("GET /healthz", a.healthz)
	a.Public("GET /login", a.loginForm)
	a.Public("POST /login", a.sendCode)
	a.Public("GET /login/code", a.codeForm)
	a.Public("POST /login/code", a.checkCode)
	a.Public("POST /logout", a.logout)
	a.Public("POST /theme", a.setTheme)
	// Anything no one else claims. Features own "GET /{$}" and the rest.
	a.Public("/", func(w http.ResponseWriter, r *http.Request) {
		a.NotFound(w, r, a.CurrentUser(r))
	})
	a.registerTeam()
}
