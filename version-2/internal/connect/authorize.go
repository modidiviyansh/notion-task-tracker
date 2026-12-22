package connect

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
)

// The only clients there are (no registration, no fetching of client metadata).
const (
	claudeClient   = "https://claude.ai/oauth/mcp-oauth-client-metadata"
	claudeRedirect = "https://claude.ai/api/mcp/auth_callback"
	codeClient     = "https://claude.ai/oauth/claude-code-client-metadata"
)

const (
	codeLife   = 60 * time.Second
	maxQuery   = 4096
	maxState   = 1024
	expiredMsg = "That page had expired. Start the connection again from Claude."
)

type client struct {
	name    string
	allows  func(redirect string) bool
	origins []string // extra origins the consent form may be redirected to
}

var clients = map[string]client{
	claudeClient: {
		name:    "Claude",
		allows:  func(u string) bool { return u == claudeRedirect },
		origins: []string{"https://claude.ai", "https://claude.com"},
	},
	codeClient: {name: "Claude Code", allows: loopback},
}

// Claude Code listens on this computer, on whatever port was free.
var loopbackRE = regexp.MustCompile(`^http://(?:localhost|127\.0\.0\.1):([1-9][0-9]{0,4})/callback$`)

func loopback(u string) bool {
	m := loopbackRE.FindStringSubmatch(u)
	if m == nil {
		return false
	}
	port, err := strconv.Atoi(m[1])
	return err == nil && port <= 65535
}

// challengeRE is base64url of a SHA-256, which is what S256 produces.
var challengeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (s *service) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.resource,
		"authorization_servers":    []string{s.app.Config.BaseURL},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "UpDesk",
	})
}

func (s *service) serverMetadata(w http.ResponseWriter, r *http.Request) {
	base := s.app.Config.BaseURL
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         base,
		"authorization_endpoint":                         base + "/oauth/authorize",
		"token_endpoint":                                 base + "/oauth/token",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// authRequest is a checked authorization request.
type authRequest struct {
	ClientID, RedirectURI, State, Challenge, Resource string
}

// parseAuthorize checks an authorization request. A non-empty fatal means the
// client or redirect address cannot be trusted: show it, never redirect.
// Otherwise a non-empty code is an OAuth error to send back to the redirect.
func (s *service) parseAuthorize(v url.Values) (req authRequest, fatal, code string) {
	for _, name := range []string{"client_id", "redirect_uri"} {
		if len(v[name]) != 1 {
			return req, "This connection request is incomplete.", ""
		}
	}
	for _, name := range []string{"response_type", "state", "code_challenge", "code_challenge_method", "resource", "scope"} {
		if len(v[name]) > 1 {
			return req, "This connection request repeats a setting.", ""
		}
	}
	req.ClientID, req.RedirectURI = v.Get("client_id"), v.Get("redirect_uri")
	c, ok := clients[req.ClientID]
	if !ok {
		return req, "UpDesk only connects to Claude and Claude Code. This request came from something else.", ""
	}
	if !c.allows(req.RedirectURI) {
		return req, "The return address in this request is not one " + c.name + " uses, so nothing was sent to it.", ""
	}
	req.State = v.Get("state")
	// Printable ASCII only (RFC 6749): a form round trip must not change it.
	if len(req.State) > maxState || strings.ContainsFunc(req.State, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
		return req, "This connection request cannot be read.", ""
	}
	if v.Get("response_type") != "code" {
		return req, "", "unsupported_response_type"
	}
	req.Challenge = v.Get("code_challenge")
	if v.Get("code_challenge_method") != "S256" || !challengeRE.MatchString(req.Challenge) {
		return req, "", "invalid_request"
	}
	req.Resource = s.resource
	if v.Has("resource") && v.Get("resource") != s.resource {
		return req, "", "invalid_target"
	}
	return req, "", ""
}

// back returns the browser to the client. redirect must already be validated.
func (s *service) back(w http.ResponseWriter, r *http.Request, req authRequest, params url.Values) {
	params.Set("iss", s.app.Config.BaseURL)
	if req.State != "" {
		params.Set("state", req.State)
	}
	http.Redirect(w, r, req.RedirectURI+"?"+params.Encode(), http.StatusSeeOther)
}

// csrf ties a consent form to this person, this session and exactly this request.
func (s *service) csrf(r *http.Request, u *core.User, req authRequest) string {
	session := ""
	if c, err := r.Cookie(s.app.SessionCookieName()); err == nil {
		session = c.Value
	}
	mac := hmac.New(sha256.New, s.csrfKey)
	mac.Write([]byte(strings.Join([]string{session, strconv.FormatInt(u.ID, 10),
		req.ClientID, req.RedirectURI, req.State, req.Challenge, req.Resource}, "\x00")))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *service) slowDown(w http.ResponseWriter, r *http.Request, u *core.User) bool {
	if s.app.Allow("oauth-authorize:"+strconv.FormatInt(u.ID, 10), 30, time.Minute) {
		return false
	}
	s.app.Fail(w, r, u, http.StatusTooManyRequests, "Too many connection requests. Wait a minute and try again.")
	return true
}

type consentData struct {
	authRequest
	ClientName, Host, CSRF string
	Local                  bool
}

// consent shows who is asking. Nothing is granted by a GET.
func (s *service) consent(w http.ResponseWriter, r *http.Request, u *core.User) {
	if s.slowDown(w, r, u) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(r.URL.RawQuery) > maxQuery {
		s.app.BadRequest(w, r, u, "This connection request cannot be read.")
		return
	}
	req, fatal, code := s.parseAuthorize(q)
	if fatal != "" {
		s.app.BadRequest(w, r, u, fatal)
		return
	}
	if code != "" {
		s.back(w, r, req, url.Values{"error": {code}})
		return
	}
	c := clients[req.ClientID]
	to, err := url.Parse(req.RedirectURI)
	if err != nil {
		s.app.ServerError(w, r, err)
		return
	}
	// The browser applies form-action to the redirect that answers the form.
	if len(c.origins) > 0 {
		core.SetFormAction(w, c.origins...)
	} else {
		core.SetFormAction(w, to.Scheme+"://"+to.Host)
	}
	s.views.Render(w, r, u, "consent.html", core.Page{Title: "Connect " + c.name, Nav: "connect", Bare: true,
		Data: consentData{authRequest: req, ClientName: c.name, Host: to.Host, CSRF: s.csrf(r, u, req),
			Local: req.ClientID == codeClient}})
}

// decide is the answer to the consent form: a code, or "access_denied".
func (s *service) decide(w http.ResponseWriter, r *http.Request, u *core.User) {
	if s.slowDown(w, r, u) {
		return
	}
	req, fatal, code := s.parseAuthorize(r.PostForm)
	if fatal != "" {
		s.app.BadRequest(w, r, u, fatal)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(s.csrf(r, u, req))) != 1 {
		s.app.Fail(w, r, u, http.StatusForbidden, expiredMsg)
		return
	}
	if code != "" {
		s.back(w, r, req, url.Values{"error": {code}})
		return
	}
	switch r.PostForm.Get("decision") {
	case "allow":
	case "deny":
		s.back(w, r, req, url.Values{"error": {"access_denied"}})
		return
	default:
		s.app.BadRequest(w, r, u, "Choose Allow or Cancel.")
		return
	}
	grantCode, now := secret(), s.app.Now()
	err := s.app.Tx(r.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_codes WHERE expires_at <= ?`, core.Stamp(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(r.Context(), `INSERT INTO oauth_codes
			(code_hash, client_id, user_id, redirect_uri, challenge, resource, expires_at) VALUES (?,?,?,?,?,?,?)`,
			hashed(grantCode), req.ClientID, u.ID, req.RedirectURI, req.Challenge, req.Resource, core.Stamp(now.Add(codeLife)))
		return err
	})
	if err != nil {
		s.app.ServerError(w, r, err)
		return
	}
	s.back(w, r, req, url.Values{"code": {grantCode}})
}
