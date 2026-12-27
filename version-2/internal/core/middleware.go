package core

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
)

const (
	maxBody   = 1 << 20
	maxImport = 5<<20 + 64<<10 // a 5 MB CSV plus the multipart wrapping
)

func csp(formAction string) string {
	return "default-src 'self'; script-src 'self'; " +
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
		"font-src https://fonts.gstatic.com; img-src 'self' data:; " +
		"object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action " + formAction
}

// SetFormAction lets one response post (and be redirected) to extra origins,
// such as https://claude.ai from the OAuth consent page. Anything that is not a
// bare scheme://host[:port] is ignored. Call it before writing the response.
func SetFormAction(w http.ResponseWriter, origins ...string) {
	allowed := "'self'"
	for _, o := range origins {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			o != u.Scheme+"://"+u.Host || strings.ContainsAny(o, " ;,'\"*") {
			continue
		}
		allowed += " " + o
	}
	w.Header().Set("Content-Security-Policy", csp(allowed))
}

// Handler is the whole application with its middleware.
func (a *App) Handler() http.Handler {
	cop := http.NewCrossOriginProtection()
	if err := cop.AddTrustedOrigin(a.Config.BaseURL); err != nil {
		a.Log.Warn("base URL is not usable as a trusted origin", "error", err)
	}
	// These never use cookies, so there is nothing for another site to ride on.
	for _, p := range []string{"/mcp", "/oauth/token", "/oauth/register", "/hooks/"} {
		cop.AddInsecureBypassPattern(p)
	}
	return a.logRequests(a.recoverPanics(a.secureHeaders(limitBody(cop.Handler(follow(a.Mux))))))
}

func (a *App) secureHeaders(next http.Handler) http.Handler {
	https := strings.HasPrefix(a.Config.BaseURL, "https://")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp("'self'"))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cache-Control", "no-store") // static files override this
		if https {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		// Chrome loads a menu's page as the pointer reaches it (speculation.json).
		// A change drops what was loaded early, so it is never shown stale.
		h.Set("Speculation-Rules", `"/speculation.json"`)
		if r.Method == http.MethodPost {
			h.Set("Clear-Site-Data", `"prefetchCache"`)
		}
		// A page loaded early would use up the message meant for the next one.
		if strings.HasPrefix(r.Header.Get("Sec-Purpose"), "prefetch") {
			if _, err := r.Cookie(a.FlashCookieName()); err == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(maxBody)
		if r.URL.Path == "/team/import" || strings.HasPrefix(r.URL.Path, "/team/import/") {
			limit = maxImport
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// logRequests records method, path, status and time. Never the query string,
// headers, cookies or bodies: they can hold codes, tokens and private text.
func (a *App) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if r.URL.Path == "/healthz" && sw.status < 400 {
			return
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		a.Log.Info("request", "method", r.Method, "path", r.URL.Path, "status", status, "ms", time.Since(start).Milliseconds())
	})
}

func (a *App) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := w.(*statusWriter)
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			a.Log.Error("panic", "path", r.URL.Path, "value", p, "stack", string(debug.Stack()))
			if sw.status == 0 {
				http.Error(w, "Something went wrong.", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ClientIP is the key to rate-limit a caller by, behind one reverse proxy: the
// last X-Forwarded-For hop, trusted only when the connection itself comes from a
// private or loopback address (where the proxy is). An IPv4 caller is its
// address; an IPv6 caller is its /64, since one person holds all of it.
func (a *App) ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 && (peer.IsPrivate() || peer.IsLoopback()) {
		hops := strings.Split(values[len(values)-1], ",")
		if ip, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-1])); err == nil {
			return limitKey(ip)
		}
	}
	return limitKey(peer)
}

func limitKey(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}
