package jobs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	maxPayload = 1 << 20
	maxLinks   = 50 // per delivery: each is a write
)

// ghEvent holds the parts of push and pull_request payloads that are used.
type ghEvent struct {
	Ref     string `json:"ref"` // push: "refs/heads/<branch>"
	Commits []struct {
		Message  string `json:"message"`
		URL      string `json:"url"`
		Distinct bool   `json:"distinct"`
	} `json:"commits"`
	PullRequest *struct {
		URL         string `json:"html_url"`
		Title       string `json:"title"`
		Body        string `json:"body"`
		Association string `json:"author_association"`
		Head        struct {
			Ref string `json:"ref"`
		} `json:"head"`
	} `json:"pull_request"`
}

type ghLink struct {
	task             int64
	kind, url, title string
}

// signed checks X-Hub-Signature-256 over the raw body.
func signed(secret, header string, body []byte) bool {
	given, ok := strings.CutPrefix(header, "sha256=")
	if !ok || secret == "" {
		return false
	}
	sum, err := hex.DecodeString(given)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(sum, mac.Sum(nil))
}

// branchRefs finds task keys in a branch name, in any case.
func branchRefs(name string) []int64 {
	return core.TaskRefs(strings.ReplaceAll(strings.ToUpper(name), "_", " "))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// links turns an event into the links to record. Pull requests are accepted
// only from people who belong to the repository: anyone can open one on a public
// repository. Pushing needs write access already.
func links(event string, e ghEvent) []ghLink {
	var out []ghLink
	add := func(kind, link, title string, ids []int64) {
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			if len(out) < maxLinks {
				out = append(out, ghLink{id, kind, link, title})
			}
		}
	}
	switch event {
	case "push":
		branch, ok := strings.CutPrefix(e.Ref, "refs/heads/")
		if !ok {
			return nil
		}
		for _, c := range e.Commits {
			ids := core.TaskRefs(c.Message)
			// A commit already on another branch is not this branch's work.
			if c.Distinct {
				ids = append(ids, branchRefs(branch)...)
			}
			add("commit", c.URL, firstLine(c.Message), ids)
		}
	case "pull_request":
		p := e.PullRequest
		if p == nil || !slices.Contains([]string{"OWNER", "MEMBER", "COLLABORATOR"}, p.Association) {
			return nil
		}
		ids := append(core.TaskRefs(p.Title), core.TaskRefs(p.Body)...)
		add("pr", p.URL, p.Title, append(ids, branchRefs(p.Head.Ref)...))
	}
	return out
}

// githubHook is POST /hooks/github. Nothing is looked at before the signature
// has been checked.
func githubHook(app *core.App) http.HandlerFunc {
	st := store.New(app)
	secret := app.Config.GitHubWebhookSecret
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPayload))
		if err != nil {
			var big *http.MaxBytesError
			if errors.As(err, &big) {
				http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "unreadable", http.StatusBadRequest)
			}
			return
		}
		if !signed(secret, r.Header.Get("X-Hub-Signature-256"), body) {
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		// GitHub offers both content types when the webhook is set up.
		if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/x-www-form-urlencoded" {
			form, err := url.ParseQuery(string(body))
			if err != nil {
				http.Error(w, "unreadable", http.StatusBadRequest)
				return
			}
			body = []byte(form.Get("payload"))
		}
		event := r.Header.Get("X-GitHub-Event")
		if event != "push" && event != "pull_request" {
			w.WriteHeader(http.StatusNoContent) // "ping" and anything else
			return
		}
		var e ghEvent
		if err := json.Unmarshal(body, &e); err != nil {
			http.Error(w, "not JSON", http.StatusBadRequest)
			return
		}
		if err := record(r.Context(), st, links(event, e)); err != nil {
			app.Log.Error("github webhook", "error", err)
			http.Error(w, "could not record", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func record(ctx context.Context, st *store.Store, found []ghLink) error {
	for _, l := range found {
		_, err := st.AddLink(ctx, l.task, l.kind, l.url, l.title)
		var refused store.InputError // not a github.com address
		if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.As(err, &refused) {
			return err
		}
	}
	return nil
}
