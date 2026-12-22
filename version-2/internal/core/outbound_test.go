package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResendAndChatRequests(t *testing.T) {
	var auth, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		auth, body = r.Header.Get("Authorization"), string(b)
		if r.URL.Path == "/refuse" {
			http.Error(w, "nope", http.StatusForbidden)
		}
	}))
	defer srv.Close()
	old := resendURL
	resendURL = srv.URL
	defer func() { resendURL = old }()

	var logs bytes.Buffer
	a := &App{Config: Config{ResendAPIKey: "test-key", MailFrom: "desk@example.com"}, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	a.Deliver, a.PostChat = a.resendDeliver, a.postWebhook
	if err := a.SendMail(context.Background(), "to@example.com", "Hi", "text 123456", "<p>h</p>"); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(body), &sent); err != nil || auth != "Bearer test-key" || sent["from"] != "desk@example.com" || sent["subject"] != "Hi" {
		t.Fatal(auth, body, err)
	}
	if logs.Len() != 0 {
		t.Fatal("mail logged outside dev mode: " + logs.String())
	}

	// No key outside dev mode is an error, and the message is not logged.
	a.Config.ResendAPIKey = ""
	if err := a.SendMail(context.Background(), "to@example.com", "Hi", "text", ""); err == nil {
		t.Fatal("sent without a key")
	}

	// The webhook URL is a secret: it must not reach the log, whatever fails.
	for _, hook := range []string{srv.URL + "/refuse?token=SECRET", "http://127.0.0.1:1/?token=SECRET", "://SECRET"} {
		logs.Reset()
		a.Config.ChatWebhookURL = hook
		a.Chat(context.Background(), "hello")
		if logs.Len() == 0 || strings.Contains(logs.String(), "SECRET") {
			t.Errorf("%s: log %q", hook, logs.String())
		}
	}
}
