package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Mail is one email.
type Mail struct{ To, Subject, Text, HTML string }

var resendURL = "https://api.resend.com/emails"

var outbound = &http.Client{
	Timeout: 10 * time.Second,
	// Never follow a redirect with a key or a secret webhook URL.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// SendMail sends through Resend. In dev mode the message is also logged, and is
// only logged when there is no key.
func (a *App) SendMail(ctx context.Context, to, subject, text, html string) error {
	if a.Config.Dev {
		a.Log.Info("dev mail", "to", to, "subject", subject, "text", text)
	}
	return a.Deliver(ctx, Mail{To: to, Subject: subject, Text: text, HTML: html})
}

func (a *App) resendDeliver(ctx context.Context, m Mail) error {
	if a.Config.ResendAPIKey == "" {
		if a.Config.Dev {
			return nil
		}
		return errors.New("email is not configured (RESEND_API_KEY)")
	}
	return postJSON(ctx, resendURL, a.Config.ResendAPIKey, map[string]any{
		"from": a.Config.MailFrom, "to": []string{m.To},
		"subject": m.Subject, "text": m.Text, "html": m.HTML,
	})
}

// Chat posts text to the Google Chat space, if one is configured. Failures are
// logged and otherwise ignored. Pass user-typed parts through ChatEscape.
func (a *App) Chat(ctx context.Context, text string) {
	if err := a.PostChat(ctx, text); err != nil {
		a.Log.Error("google chat", "error", err)
	}
}

// ChatAsync posts text to the Google Chat space without blocking the caller.
// Pending posts are awaited by Flush, Close and Serve shutdown.
func (a *App) ChatAsync(text string) {
	a.sends.Add(1)
	go func() {
		defer a.sends.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		a.Chat(ctx, text)
	}()
}

// ChatEscape stops typed text from becoming a link or an @all mention.
func ChatEscape(s string) string {
	return strings.NewReplacer("<", "‹", ">", "›").Replace(s)
}

func (a *App) postWebhook(ctx context.Context, text string) error {
	if a.Config.ChatWebhookURL == "" {
		return nil
	}
	return postJSON(ctx, a.Config.ChatWebhookURL, "", map[string]string{"text": text})
}

// postJSON keeps URLs out of errors: the Chat webhook URL is itself a secret.
func postJSON(ctx context.Context, to, bearer string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(raw))
	if err != nil {
		return errors.New("the configured address is not a URL")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := outbound.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("request failed: %w", err)
	}
	defer res.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("status %d: %s", res.StatusCode, reply)
	}
	return nil
}
