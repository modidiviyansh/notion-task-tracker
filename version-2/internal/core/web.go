package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

//go:embed templates static
var coreFiles embed.FS

// Page is what a handler gives Render.
type Page struct {
	Title  string
	Nav    string // highlights the menu: next board tasks docs hours leave analytics notices links team connect
	Data   any
	Status int  // HTTP status; 0 means 200
	Bare   bool // no sidebar or toolbar (consent screens)
}

// ViewData is the dot inside a page's "content" and "head" templates.
type ViewData struct {
	Title, Nav string
	User       *User // nil on public pages
	Data       any   // Page.Data
	Bare       bool
	Flash      *Flash
	Theme      string // "light", "dark" or "auto"
	Path       string // request path
	URL        string // request path and query, for "return here" fields
	Search     string // the toolbar search box
	Unread     int    // unread inbox items
}

// Views is a set of pages sharing the layout.
type Views struct {
	app   *App
	frags *template.Template // layout and partials, for Fragment
	pages map[string]*template.Template
}

// Views parses page files against the shared layout. Patterns are fs.Glob
// patterns. A file whose name starts with "_" is a partial, visible to all the
// pages; every other file is a page, known by its base name, that defines
// "content" and may define "head". It panics on a bad template (at start-up).
// Embed with a file pattern (//go:embed templates/*.html): embedding the bare
// directory silently leaves out files starting with "_".
func (a *App) Views(fsys fs.FS, patterns ...string) *Views {
	return a.ViewsFunc(fsys, nil, patterns...)
}

// ViewsFunc is Views with extra template functions.
func (a *App) ViewsFunc(fsys fs.FS, funcs template.FuncMap, patterns ...string) *Views {
	all := a.funcs()
	maps.Copy(all, funcs)
	base := template.Must(template.New("base").Funcs(all).ParseFS(coreFiles, "templates/layout.html", "templates/rows.html"))
	var pages []string
	for _, p := range patterns {
		names, err := fs.Glob(fsys, p)
		if err != nil || len(names) == 0 {
			panic("core: no template matches " + p)
		}
		for _, n := range names {
			if strings.HasPrefix(path.Base(n), "_") {
				template.Must(base.ParseFS(fsys, n))
			} else {
				pages = append(pages, n)
			}
		}
	}
	// Clone before anything executes: html/template cannot clone afterwards.
	v := &Views{app: a, frags: template.Must(base.Clone()), pages: map[string]*template.Template{}}
	for _, n := range pages {
		v.pages[path.Base(n)] = template.Must(template.Must(base.Clone()).ParseFS(fsys, n))
	}
	return v
}

// Render writes a whole page. u may be nil.
func (v *Views) Render(w http.ResponseWriter, r *http.Request, u *User, name string, p Page) {
	t := v.pages[name]
	if t == nil {
		v.app.ServerError(w, r, &missingTemplate{name})
		return
	}
	d := ViewData{
		Title: p.Title, Nav: p.Nav, User: u, Data: p.Data, Bare: p.Bare,
		Theme: theme(r), Path: r.URL.Path, URL: r.URL.RequestURI(), Flash: v.app.readFlash(r),
	}
	if u != nil && !p.Bare {
		d.Unread = v.app.unreadInbox(r.Context(), u.ID)
	}
	if r.URL.Path == "/tasks" {
		d.Search = r.URL.Query().Get("q")
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", d); err != nil {
		v.app.Log.Error("render", "page", name, "error", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	if d.Flash != nil {
		http.SetCookie(w, v.app.cookie(v.app.FlashCookieName(), "", "/", -1))
	}
	writeHTML(w, p.Status, buf.Bytes())
}

// Fragment writes one {{define}}d template from a partial, without the layout,
// for small pieces fetched by JavaScript.
func (v *Views) Fragment(w http.ResponseWriter, r *http.Request, define string, data any) {
	var buf bytes.Buffer
	if err := v.frags.ExecuteTemplate(&buf, define, data); err != nil {
		v.app.ServerError(w, r, err)
		return
	}
	writeHTML(w, http.StatusOK, buf.Bytes())
}

type missingTemplate struct{ name string }

func (e *missingTemplate) Error() string { return "no page template called " + e.name }

func writeHTML(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != 0 {
		w.WriteHeader(status)
	}
	w.Write(body)
}

// Flash is a one-time message shown on the next page.
type Flash struct {
	Kind, Message string // Kind: "ok" or "error"
	Undo          *Undo  // set when the change can be taken back
}

// Undo puts one field of a task back, through POST /tasks/{id}/set. From is what
// the change made it: if it is something else by then, nothing is undone.
type Undo struct {
	Task                     int64
	Field, Value, From, Next string
}

// FlashCookieName is "__Host-" prefixed outside dev mode, like the session's, as
// the message can carry an Undo button.
func (a *App) FlashCookieName() string {
	if a.Config.Dev {
		return "updesk_flash"
	}
	return "__Host-updesk_flash"
}

const maxFlashCookie = 3800 // keep name=value comfortably under the 4096-byte browser limit

func (u Undo) encodedQuery() string {
	return url.Values{
		"task":  {strconv.FormatInt(u.Task, 10)},
		"field": {u.Field},
		"value": {u.Value},
		"from":  {u.From},
		"next":  {u.Next},
	}.Encode()
}

func (a *App) flashEncodedLen(head, message string) int {
	if len(message) > 500 {
		message = strings.ToValidUTF8(message[:500], "")
	}
	return base64.RawURLEncoding.EncodedLen(len(head) + 1 + len(message))
}

// FlashUndoFits reports whether message and u fit inside the flash cookie.
func (a *App) FlashUndoFits(message string, u Undo) bool {
	return len(a.FlashCookieName())+1+a.flashEncodedLen("ok\t"+u.encodedQuery(), message) <= maxFlashCookie
}

// Flash queues a message for the next page this browser renders: set it, then
// redirect with 303.
func (a *App) Flash(w http.ResponseWriter, kind, message string) { a.flash(w, kind, message) }

// FlashUndo is Flash "ok" with an Undo button.
func (a *App) FlashUndo(w http.ResponseWriter, message string, u Undo) {
	head := "ok\t" + u.encodedQuery()
	if len(u.Next) > 1000 || len(a.FlashCookieName())+1+a.flashEncodedLen(head, message) > maxFlashCookie {
		u.Next = "" // too long for a cookie: Undo then lands on the task
		head = "ok\t" + u.encodedQuery()
	}
	if len(a.FlashCookieName())+1+a.flashEncodedLen(head, message) > maxFlashCookie {
		a.Flash(w, "ok", message)
		return
	}
	a.flash(w, head, message)
}

// flash stores the head (the kind, then a tab and the undo, if any), a new line
// and the message.
func (a *App) flash(w http.ResponseWriter, head, message string) {
	if len(message) > 500 {
		message = strings.ToValidUTF8(message[:500], "")
	}
	value := base64.RawURLEncoding.EncodeToString([]byte(head + "\n" + message))
	http.SetCookie(w, a.cookie(a.FlashCookieName(), value, "/", time.Minute))
}

func (a *App) readFlash(r *http.Request) *Flash {
	c, err := r.Cookie(a.FlashCookieName())
	if err != nil {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return nil
	}
	head, msg, ok := strings.Cut(string(raw), "\n")
	if !ok || msg == "" {
		return nil
	}
	kind, undo, _ := strings.Cut(head, "\t")
	if kind != "error" {
		kind = "ok"
	}
	f := &Flash{Kind: kind, Message: msg}
	if q, err := url.ParseQuery(undo); err == nil {
		if task, err := strconv.ParseInt(q.Get("task"), 10, 64); err == nil && task > 0 {
			f.Undo = &Undo{Task: task, Field: q.Get("field"), Value: q.Get("value"), From: q.Get("from"), Next: q.Get("next")}
		}
	}
	return f
}

type errorData struct {
	Status  int
	Message string
}

// Fail shows a friendly error page. u may be nil.
func (a *App) Fail(w http.ResponseWriter, r *http.Request, u *User, status int, message string) {
	a.ui.Render(w, r, u, "error.html", Page{Title: http.StatusText(status), Status: status, Data: errorData{status, message}})
}

// NotFound is also the answer for anything the person may not see.
func (a *App) NotFound(w http.ResponseWriter, r *http.Request, u *User) {
	a.Fail(w, r, u, http.StatusNotFound, "There is nothing here, or it isn't yours to see.")
}

// Forbidden refuses an admin-only action.
func (a *App) Forbidden(w http.ResponseWriter, r *http.Request, u *User) {
	a.Fail(w, r, u, http.StatusForbidden, "Only an admin can do that.")
}

// BadRequest explains what was wrong with the input; message is shown as is.
func (a *App) BadRequest(w http.ResponseWriter, r *http.Request, u *User, message string) {
	a.Fail(w, r, u, http.StatusBadRequest, message)
}

// ServerError logs err and shows a page that says nothing about it.
func (a *App) ServerError(w http.ResponseWriter, r *http.Request, err error) {
	// A query cut short because the person closed the page is not a fault, and
	// nobody is left to tell. 499 is the usual log status for it.
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		w.WriteHeader(499)
		return
	}
	a.Log.Error("server error", "method", r.Method, "path", r.URL.Path, "error", err)
	a.Fail(w, r, nil, http.StatusInternalServerError, "Something went wrong on our side. Try again.")
}

// PageSize is the length of every list.
const PageSize = 50

// PageNumber reads ?page=, starting at 1.
func PageNumber(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || n < 1 {
		return 1
	}
	return min(n, 100000)
}

// Pager feeds {{template "pager" .Data.Pager}}.
type Pager struct {
	Page       int
	Prev, Next string // links, empty when there is none
}

// NewPager keeps the other query parameters. Fetch PageSize+1 rows with
// OFFSET (PageNumber-1)*PageSize to learn hasNext.
func NewPager(r *http.Request, hasNext bool) Pager {
	p := Pager{Page: PageNumber(r)}
	link := func(n int) string {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(n))
		return (&url.URL{Path: r.URL.Path, RawQuery: q.Encode()}).String()
	}
	if p.Page > 1 {
		p.Prev = link(p.Page - 1)
	}
	if hasNext {
		p.Next = link(p.Page + 1)
	}
	return p
}

// Static serves the files at the root of fsys (use fs.Sub for a subdirectory)
// at /static/<name>/. In templates, {{asset "<name>/file.js"}} gives a URL that
// changes when the file does.
func (a *App) Static(name string, fsys fs.FS) {
	prefix := "/static/" + name + "/"
	etags := map[string]string{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		etags[p] = hex.EncodeToString(sum[:8])
		a.assets[name+"/"+p] = etags[p]
		return nil
	})
	if err != nil {
		panic("core: static files for " + name + ": " + err.Error())
	}
	a.Mux.HandleFunc("GET "+prefix+"{file...}", func(w http.ResponseWriter, r *http.Request) {
		file := r.PathValue("file")
		tag, ok := etags[file]
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"`+tag+`"`)
		if r.URL.Query().Get("v") == tag {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(data))
	})
}

func (a *App) assetURL(file string) string {
	if tag := a.assets[file]; tag != "" {
		return "/static/" + file + "?v=" + tag
	}
	return "/static/" + file
}
