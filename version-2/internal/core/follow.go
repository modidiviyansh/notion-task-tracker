package core

import (
	"net/http"
	"net/url"
	"strings"
)

// quickHeader marks a form that app.js sends without leaving the page.
const quickHeader = "Updesk-Quick"

// follow answers such a form with the page its redirect leads to, naming it in
// Updesk-Location. The browser would fetch that page next anyway, and the
// server is far enough from the people for the extra trip to be felt.
func follow(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get(quickHeader) == "" {
			next.ServeHTTP(w, r)
			return
		}
		held := &redirectHolder{ResponseWriter: w}
		next.ServeHTTP(held, r)
		if !held.held {
			return
		}
		h := w.Header()
		location := h.Get("Location")
		to, err := url.Parse(location)
		if err != nil || to.Scheme != "" || to.Host != "" || !strings.HasPrefix(to.Path, "/") {
			w.WriteHeader(http.StatusSeeOther) // somewhere else: the browser goes itself
			return
		}
		h.Del("Location")
		h.Del("Content-Type")
		h.Set("Updesk-Location", location)

		page := r.Clone(r.Context())
		page.Method = http.MethodGet
		page.URL = &url.URL{Path: to.Path, RawPath: to.RawPath, RawQuery: to.RawQuery}
		page.RequestURI = page.URL.RequestURI()
		page.Body, page.ContentLength = http.NoBody, 0
		page.Form, page.PostForm, page.MultipartForm = nil, nil, nil
		for _, name := range []string{"Content-Type", "Content-Length", quickHeader} {
			page.Header.Del(name)
		}
		withCookies(page, h["Set-Cookie"])
		next.ServeHTTP(w, page)
	})
}

// withCookies gives r the cookies the browser would hold after set, so that the
// page shows the message the change has just queued.
func withCookies(r *http.Request, set []string) {
	if len(set) == 0 {
		return
	}
	held := map[string]string{}
	var names []string
	keep := func(name, value string) {
		if _, ok := held[name]; !ok {
			names = append(names, name)
		}
		held[name] = value
	}
	for _, c := range r.Cookies() {
		keep(c.Name, c.Value)
	}
	for _, line := range set {
		c, err := http.ParseSetCookie(line)
		if err != nil {
			continue
		}
		if c.MaxAge < 0 {
			c.Value = ""
		}
		keep(c.Name, c.Value)
	}
	r.Header.Del("Cookie")
	for _, name := range names {
		if held[name] != "" {
			r.AddCookie(&http.Cookie{Name: name, Value: held[name]})
		}
	}
}

// redirectHolder keeps back a 303 and passes everything else straight through.
type redirectHolder struct {
	http.ResponseWriter
	wrote, held bool
}

func (h *redirectHolder) WriteHeader(code int) {
	if !h.wrote && code == http.StatusSeeOther {
		h.wrote, h.held = true, true
		return
	}
	h.wrote = true
	h.ResponseWriter.WriteHeader(code)
}

func (h *redirectHolder) Write(b []byte) (int, error) {
	if h.held {
		return len(b), nil
	}
	h.wrote = true
	return h.ResponseWriter.Write(b)
}

func (h *redirectHolder) Unwrap() http.ResponseWriter { return h.ResponseWriter }
