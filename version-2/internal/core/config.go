// Package core is the platform every UpDesk feature stands on: configuration,
// the database, sign-in, page rendering, email, Chat and UpTeam.
package core

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Config is read from the environment (PLAN.md "Running").
type Config struct {
	BaseURL             string   // scheme://host[:port], no trailing slash
	AdminEmails         []string // lower case; always active admins
	DataDir             string
	Port                string
	ResendAPIKey        string
	MailFrom            string
	ChatWebhookURL      string
	GitHubWebhookSecret string
	Dev                 bool // logs codes, allows plain-HTTP cookies
}

// LoadConfig reads the settings through getenv (normally os.Getenv).
func LoadConfig(getenv func(string) string) (Config, error) {
	env := func(k string) string { return strings.TrimSpace(getenv(k)) }
	c := Config{
		BaseURL:             strings.TrimRight(env("UPDESK_BASE_URL"), "/"),
		DataDir:             env("UPDESK_DATA_DIR"),
		Port:                env("PORT"),
		ResendAPIKey:        env("RESEND_API_KEY"),
		MailFrom:            env("UPDESK_MAIL_FROM"),
		ChatWebhookURL:      env("GOOGLE_CHAT_WEBHOOK_URL"),
		GitHubWebhookSecret: env("GITHUB_WEBHOOK_SECRET"),
	}
	if c.DataDir == "" {
		c.DataDir = ".local"
	}
	if c.Port == "" {
		c.Port = "8080"
	}
	if n, err := strconv.Atoi(c.Port); err != nil || n < 0 || n > 65535 {
		return c, fmt.Errorf("PORT %q is not a port number", c.Port)
	}
	switch v := strings.ToLower(env("UPDESK_DEV")); v {
	case "", "0", "false", "no":
	case "1", "true", "yes":
		c.Dev = true
	default:
		return c, fmt.Errorf("UPDESK_DEV %q: use 1 or 0", v)
	}
	if c.BaseURL == "" {
		if !c.Dev {
			return c, errors.New("UPDESK_BASE_URL is required, such as https://desk.example.com (UPDESK_DEV=1 runs locally without it)")
		}
		c.BaseURL = "http://localhost:" + c.Port
	}
	for _, e := range strings.Split(env("UPDESK_ADMIN_EMAILS"), ",") {
		if strings.TrimSpace(e) == "" {
			continue
		}
		addr, ok := cleanEmail(e)
		if !ok {
			return c, errors.New("UPDESK_ADMIN_EMAILS holds something that is not an email address")
		}
		c.AdminEmails = append(c.AdminEmails, addr)
	}
	if c.ResendAPIKey != "" && c.MailFrom == "" {
		return c, errors.New("UPDESK_MAIL_FROM is required with RESEND_API_KEY")
	}
	return c, c.check()
}

func (c Config) check() error {
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("UPDESK_BASE_URL %q must look like https://host", c.BaseURL)
	}
	if c.Dev && u.Scheme == "https" {
		return errors.New("UPDESK_DEV is refused when UPDESK_BASE_URL is https")
	}
	return nil
}
