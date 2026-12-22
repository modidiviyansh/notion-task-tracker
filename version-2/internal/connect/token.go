package connect

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"updesk/internal/core"
)

const (
	accessLife   = time.Hour
	refreshLife  = 30 * 24 * time.Hour
	maxTokenForm = 16 << 10
)

// errGrant is every way a code or refresh token can be no good. The client
// learns nothing about which.
var errGrant = errors.New("invalid_grant")

var verifierRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

type tokens struct {
	Access  string `json:"access_token"`
	Type    string `json:"token_type"`
	Expires int    `json:"expires_in"`
	Refresh string `json:"refresh_token"`
}

func tokenError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// token exchanges a code, or a refresh token, for tokens. No cookies are read.
func (s *service) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Pragma", "no-cache")
	if !s.app.Allow("oauth-token:"+s.app.ClientIP(r), 120, time.Minute) {
		w.Header().Set("Retry-After", "60")
		tokenError(w, http.StatusTooManyRequests, "temporarily_unavailable")
		return
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/x-www-form-urlencoded" {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenForm)
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	form := r.PostForm // the body only: secrets do not belong in the address
	for _, values := range form {
		if len(values) != 1 {
			tokenError(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	var out tokens
	var err error
	switch form.Get("grant_type") {
	case "authorization_code":
		if form.Get("code") == "" || form.Get("client_id") == "" || form.Get("redirect_uri") == "" || form.Get("code_verifier") == "" {
			tokenError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		out, err = s.exchange(r.Context(), form)
	case "refresh_token":
		if form.Get("refresh_token") == "" || form.Get("client_id") == "" {
			tokenError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		out, err = s.refresh(r.Context(), form)
	default:
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	switch {
	case errors.Is(err, errGrant):
		tokenError(w, http.StatusBadRequest, "invalid_grant")
	case err != nil:
		s.app.Log.Error("token", "error", err)
		tokenError(w, http.StatusInternalServerError, "server_error")
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

// exchange spends a code. The code is gone after the first try, right or wrong.
func (s *service) exchange(ctx context.Context, form url.Values) (tokens, error) {
	var out tokens
	ok := false
	now := s.app.Now()
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		var clientID, redirect, challenge, resource, expires string
		var user int64
		err := tx.QueryRowContext(ctx, `DELETE FROM oauth_codes WHERE code_hash = ?
			RETURNING client_id, user_id, redirect_uri, challenge, resource, expires_at`, hashed(form.Get("code"))).
			Scan(&clientID, &user, &redirect, &challenge, &resource, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// From here, returning nil commits: a failed try still uses up the code.
		verifier := form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		proof := base64.RawURLEncoding.EncodeToString(sum[:])
		c, known := clients[clientID]
		if !known || expires <= core.Stamp(now) || form.Get("client_id") != clientID ||
			form.Get("redirect_uri") != redirect || resource != s.resource ||
			(form.Has("resource") && form.Get("resource") != resource) ||
			!verifierRE.MatchString(verifier) || subtle.ConstantTimeCompare([]byte(proof), []byte(challenge)) != 1 {
			return nil
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT active FROM users WHERE id = ?`, user).Scan(&active); err != nil || !active {
			return ignoreNoRows(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE expires_at <= ?`, core.Stamp(now)); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO oauth_grants (user_id, client_id, client_name, created_at) VALUES (?,?,?,?)`,
			user, clientID, c.name, core.Stamp(now))
		if err != nil {
			return err
		}
		grant, err := res.LastInsertId()
		if err != nil {
			return err
		}
		out, err = s.issue(ctx, tx, grant, resource)
		ok = err == nil
		return err
	})
	if err == nil && !ok {
		err = errGrant
	}
	return out, err
}

// refresh rotates a refresh token. A spent one turning up again means it was
// copied, so everything from that approval is revoked.
func (s *service) refresh(ctx context.Context, form url.Values) (tokens, error) {
	var out tokens
	ok := false
	now := s.app.Now()
	hash := hashed(form.Get("refresh_token"))
	err := s.app.Tx(ctx, func(tx *sql.Tx) error {
		var grant int64
		var clientID, resource, expires string
		var spent, revoked, active bool
		err := tx.QueryRowContext(ctx, `
			SELECT t.grant_id, t.resource, t.expires_at, t.used_at IS NOT NULL, g.client_id, g.revoked_at IS NOT NULL, u.active
			FROM oauth_tokens t JOIN oauth_grants g ON g.id = t.grant_id JOIN users u ON u.id = g.user_id
			WHERE t.token_hash = ? AND t.kind = 'refresh'`, hash).
			Scan(&grant, &resource, &expires, &spent, &clientID, &revoked, &active)
		if err != nil {
			return ignoreNoRows(err)
		}
		if spent {
			s.app.Log.Warn("a spent refresh token was used again; access revoked", "grant", grant)
			return revoke(ctx, tx, grant, core.Stamp(now))
		}
		if revoked || !active || expires <= core.Stamp(now) || form.Get("client_id") != clientID ||
			resource != s.resource || (form.Has("resource") && form.Get("resource") != resource) {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_tokens SET used_at = ? WHERE token_hash = ?`, core.Stamp(now), hash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE grant_id = ? AND expires_at <= ?`, grant, core.Stamp(now)); err != nil {
			return err
		}
		out, err = s.issue(ctx, tx, grant, resource)
		ok = err == nil
		return err
	})
	if err == nil && !ok {
		err = errGrant
	}
	return out, err
}

func ignoreNoRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// issue stores a new pair of tokens for a grant, hashed.
func (s *service) issue(ctx context.Context, tx *sql.Tx, grant int64, resource string) (tokens, error) {
	now := s.app.Now()
	out := tokens{Access: secret(), Type: "Bearer", Expires: int(accessLife / time.Second), Refresh: secret()}
	_, err := tx.ExecContext(ctx, `INSERT INTO oauth_tokens (token_hash, kind, grant_id, resource, expires_at)
		VALUES (?,'access',?,?,?), (?,'refresh',?,?,?)`,
		hashed(out.Access), grant, resource, core.Stamp(now.Add(accessLife)),
		hashed(out.Refresh), grant, resource, core.Stamp(now.Add(refreshLife)))
	return out, err
}

// revoke ends a grant and destroys its tokens.
func revoke(ctx context.Context, tx *sql.Tx, grant int64, now string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE oauth_grants SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, now, grant); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM oauth_tokens WHERE grant_id = ?`, grant)
	return err
}
