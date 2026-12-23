package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	codeLife    = 10 * time.Minute
	codeTries   = 5
	sessionLife = 30 * 24 * time.Hour
	loginCookie = "updesk_login" // remembers the address and next= between the two steps
	badCode     = "That code didn't work. Check it, or go back and ask for a new one."
	maxResend   = 100 // fields of a signed-out form shown again
)

func cleanEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > 254 {
		return "", false
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || !strings.Contains(s, "@") || strings.ContainsFunc(s, unicode.IsSpace) {
		return "", false
	}
	return s, true
}

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// localPath returns p if it is a path on this site, else "/".
func localPath(p string) string {
	if p == "" || len(p) > 2500 || p[0] != '/' || strings.HasPrefix(p, "//") ||
		strings.ContainsRune(p, '\\') || strings.ContainsFunc(p, unicode.IsControl) {
		return "/"
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return p
}

// SafeNext is where to go after sign-in: a local path, never the sign-in pages.
func SafeNext(next string) string {
	next = localPath(next)
	u, err := url.Parse(next)
	if err != nil || u.Path == "/login" || strings.HasPrefix(u.Path, "/login/") || u.Path == "/logout" {
		return "/"
	}
	return next
}

// SessionCookieName is "__Host-" prefixed outside dev mode, so no sibling
// subdomain can plant one.
func (a *App) SessionCookieName() string {
	if a.Config.Dev {
		return "updesk_session"
	}
	return "__Host-updesk_session"
}

func (a *App) cookie(name, value, path string, life time.Duration) *http.Cookie {
	c := &http.Cookie{
		Name: name, Value: value, Path: path,
		HttpOnly: true, Secure: !a.Config.Dev, SameSite: http.SameSiteLaxMode,
		MaxAge: int(life / time.Second),
	}
	if life <= 0 {
		c.MaxAge = -1
	}
	return c
}

func newSession(ctx context.Context, tx *sql.Tx, userID int64, now time.Time) (string, error) {
	raw := make([]byte, 32)
	rand.Read(raw) // crypto/rand never fails
	token := base64.RawURLEncoding.EncodeToString(raw)
	_, err := tx.ExecContext(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?,?,?,?)`,
		hashHex(token), userID, Stamp(now.Add(sessionLife)), Stamp(now))
	return token, err
}

// StartSession makes a session for a user and returns its cookie.
func (a *App) StartSession(ctx context.Context, userID int64) (*http.Cookie, error) {
	var token string
	err := a.Tx(ctx, func(tx *sql.Tx) (err error) {
		token, err = newSession(ctx, tx, userID, a.Now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return a.cookie(a.SessionCookieName(), token, "/", sessionLife), nil
}

// session returns the signed-in user, or nil when there is none.
func (a *App) session(r *http.Request) (*User, error) {
	c, err := r.Cookie(a.SessionCookieName())
	if err != nil || c.Value == "" {
		return nil, nil
	}
	u := &User{}
	err = a.RDB.QueryRowContext(r.Context(), `
		SELECT u.id, u.email, u.name, u.role, u.active, u.is_manager FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ? AND u.active = 1`,
		hashHex(c.Value), Stamp(a.Now())).Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Active, &u.IsManager)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

// CurrentUser is the signed-in user or nil, for Public routes that care.
func (a *App) CurrentUser(r *http.Request) *User {
	u, err := a.session(r)
	if err != nil {
		a.Log.Error("session", "error", err)
		return nil
	}
	return u
}

func (a *App) toLogin(w http.ResponseWriter, r *http.Request) {
	to := "/login"
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.RequestURI() != "/" {
		to += "?next=" + url.QueryEscape(r.URL.RequestURI())
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// signedOut answers a signed-out request to a page. A form sent after its
// session ended would be lost in a redirect, so what was typed is shown again,
// ready to send after signing in. Nothing is saved.
func (a *App) signedOut(w http.ResponseWriter, r *http.Request) {
	// Only for a form a browser posted as a page: a script's fetch does not ask
	// for HTML. A consent holds nothing typed, and only its own page may send it.
	if r.Method != http.MethodPost || !strings.Contains(r.Header.Get("Accept"), "text/html") ||
		strings.HasPrefix(r.URL.Path, "/oauth/") {
		a.toLogin(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody) // nobody signed out needs the import's size
	err := parseForm(r)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	d := resendData{Action: r.URL.RequestURI(), Multipart: r.MultipartForm != nil}
	for _, name := range slices.Sorted(maps.Keys(r.PostForm)) {
		for _, v := range r.PostForm[name] {
			// Anything that reads as writing is shown; ids and the like are not.
			long := len(v) > 60 || strings.ContainsAny(v, " \r\n")
			d.Fields = append(d.Fields, resendField{name, v, long})
		}
	}
	if err != nil || len(d.Fields) == 0 || len(d.Fields) > maxResend {
		a.toLogin(w, r)
		return
	}
	a.ui.Render(w, r, nil, "resend.html", Page{Title: "Sign in again", Data: d, Status: http.StatusUnauthorized})
}

type resendData struct {
	Action    string
	Multipart bool
	Fields    []resendField
}

type resendField struct {
	Name, Value string
	Long        bool
}

type loginData struct {
	Email, Next, Error string
}

func (a *App) showLogin(w http.ResponseWriter, r *http.Request, page string, status int, d loginData) {
	a.ui.Render(w, r, nil, page, Page{Title: "Sign in", Data: d, Status: status})
}

func (a *App) loginForm(w http.ResponseWriter, r *http.Request) {
	next := SafeNext(r.URL.Query().Get("next"))
	if a.CurrentUser(r) != nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	a.showLogin(w, r, "login.html", http.StatusOK, loginData{Next: next})
}

// sendCode is step one. Known and unknown addresses get the same response, the
// same rate limits and the same database work; only the email differs, and it
// is sent after the response so timing tells nothing either.
func (a *App) sendCode(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.BadRequest(w, r, nil, "That form could not be read.")
		return
	}
	next := SafeNext(r.PostFormValue("next"))
	email, ok := cleanEmail(r.PostFormValue("email"))
	if !ok {
		a.showLogin(w, r, "login.html", http.StatusBadRequest, loginData{Next: next, Error: "Enter your work email address."})
		return
	}
	now := a.Now()
	if !a.limits.allow(now, "login-ip:"+a.ClientIP(r), rule{30, time.Hour}) {
		a.Fail(w, r, nil, http.StatusTooManyRequests, "Too many sign-in requests from here. Try again in an hour.")
		return
	}
	if a.limits.allow(now, "login-mail:"+email, rule{1, time.Minute}, rule{5, time.Hour}) {
		if err := a.issueCode(r.Context(), email); err != nil {
			a.ServerError(w, r, err)
			return
		}
	}
	value := base64.RawURLEncoding.EncodeToString([]byte(email + "\n" + next))
	http.SetCookie(w, a.cookie(loginCookie, value, "/login", 15*time.Minute))
	http.Redirect(w, r, "/login/code", http.StatusSeeOther)
}

func (a *App) issueCode(ctx context.Context, email string) error {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	now := a.Now()
	known := false
	err = a.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_codes WHERE expires_at < ?`, Stamp(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO login_codes (email, code_hash, expires_at, attempts, sent_at) VALUES (?,?,?,0,?)
			ON CONFLICT(email) DO UPDATE SET code_hash=excluded.code_hash, expires_at=excluded.expires_at, attempts=0, sent_at=excluded.sent_at`,
			email, hashHex(email+":"+code), Stamp(now.Add(codeLife)), Stamp(now)); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email = ? AND active = 1)`, email).Scan(&known)
	})
	if err != nil || !known {
		return err
	}
	a.sends.Add(1)
	go func() {
		defer a.sends.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		text := "Your UpDesk sign-in code is " + code + ". It works for 10 minutes.\n\nIf you did not ask for it, ignore this email."
		html := `<p>Your UpDesk sign-in code is</p><p style="font:700 32px monospace;letter-spacing:6px">` + code +
			`</p><p>It works for 10 minutes. If you did not ask for it, ignore this email.</p>`
		if err := a.SendMail(ctx, email, "Your UpDesk sign-in code", text, html); err != nil {
			a.Log.Error("sign-in email not sent", "error", err)
		}
	}()
	return nil
}

func (a *App) pending(r *http.Request) (email, next string, ok bool) {
	c, err := r.Cookie(loginCookie)
	if err != nil {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return "", "", false
	}
	email, next, _ = strings.Cut(string(raw), "\n")
	email, ok = cleanEmail(email)
	return email, SafeNext(next), ok
}

func (a *App) codeForm(w http.ResponseWriter, r *http.Request) {
	email, next, ok := a.pending(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	a.showLogin(w, r, "code.html", http.StatusOK, loginData{Email: email, Next: next})
}

func (a *App) checkCode(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.BadRequest(w, r, nil, "That form could not be read.")
		return
	}
	email, next, ok := a.pending(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Every check writes to the database, so limit them before it is touched.
	if !a.limits.allow(a.Now(), "code-ip:"+a.ClientIP(r), rule{60, time.Hour}) {
		a.Fail(w, r, nil, http.StatusTooManyRequests, "Too many sign-in attempts from here. Try again in an hour.")
		return
	}
	code := strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return -1
		}
		return c
	}, r.PostFormValue("code"))
	token, err := a.redeem(r.Context(), email, code)
	if err != nil {
		a.ServerError(w, r, err)
		return
	}
	if token == "" {
		a.showLogin(w, r, "code.html", http.StatusUnauthorized, loginData{Email: email, Next: next, Error: badCode})
		return
	}
	http.SetCookie(w, a.cookie(a.SessionCookieName(), token, "/", sessionLife))
	http.SetCookie(w, a.cookie(loginCookie, "", "/login", -1))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// redeem checks a code and, if right, spends it and returns a session token.
// It returns "" for every kind of failure.
func (a *App) redeem(ctx context.Context, email, code string) (token string, err error) {
	now := a.Now()
	err = a.Tx(ctx, func(tx *sql.Tx) error {
		var hash, expires string
		var tries int
		err := tx.QueryRowContext(ctx, `SELECT code_hash, expires_at, attempts FROM login_codes WHERE email = ?`, email).
			Scan(&hash, &expires, &tries)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if tries >= codeTries || expires <= Stamp(now) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE login_codes SET attempts = attempts + 1 WHERE email = ?`, email); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(hash), []byte(hashHex(email+":"+code))) != 1 {
			return nil // commit: the attempt counts
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_codes WHERE email = ?`, email); err != nil {
			return err
		}
		var id int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ? AND active = 1`, email).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, Stamp(now)); err != nil {
			return err
		}
		token, err = newSession(ctx, tx, id, now)
		return err
	})
	return token, err
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(a.SessionCookieName()); err == nil {
		if _, err := a.DB.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash = ?`, hashHex(c.Value)); err != nil {
			a.ServerError(w, r, err)
			return
		}
	}
	http.SetCookie(w, a.cookie(a.SessionCookieName(), "", "/", -1))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func nameFromEmail(email string) string {
	local, _, _ := strings.Cut(email, "@")
	words := strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '_' || r == '-' || r == '+' })
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	if len(words) == 0 {
		return email
	}
	return strings.Join(words, " ")
}

// bootstrapAdmins makes every configured address an active admin. This is also
// the way back in if the last admin is lost.
func (a *App) bootstrapAdmins(ctx context.Context) error {
	for _, email := range a.Config.AdminEmails {
		if _, err := a.DB.ExecContext(ctx, `
			INSERT INTO users (email, name, role, active, created_at) VALUES (?,?,'admin',1,?)
			ON CONFLICT(email) DO UPDATE SET role = 'admin', is_manager = 0, active = 1`,
			email, nameFromEmail(email), Stamp(a.Now())); err != nil {
			return err
		}
	}
	return nil
}

// endAccess signs a person out everywhere and disconnects their Claude.
func (a *App) endAccess(ctx context.Context, tx *sql.Tx, userID int64) error {
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id = ?1`,
		`DELETE FROM login_codes WHERE email = (SELECT email FROM users WHERE id = ?1)`,
		`DELETE FROM oauth_codes WHERE user_id = ?1`,
		`DELETE FROM oauth_tokens WHERE grant_id IN (SELECT id FROM oauth_grants WHERE user_id = ?1)`,
	} {
		if _, err := tx.ExecContext(ctx, q, userID); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE oauth_grants SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		Stamp(a.Now()), userID)
	return err
}
