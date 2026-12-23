package importer

// Demo data for the load test ("updesk seed-demo", dev mode only). Everything is
// made up.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

type seedSize struct{ tasks, docs, users int }

var demoSize = seedSize{tasks: 20_000, docs: 500, users: 10}

// demoUser is one entry of the tokens file that cmd/upload reads.
type demoUser struct {
	Email   string `json:"email"`
	Role    string `json:"role"`
	Session string `json:"session"` // the session cookie's value
	Bearer  string `json:"bearer"`  // an access token for POST /mcp
}

type demoTokens struct {
	Users []demoUser `json:"users"`
}

const demoClient = "https://claude.ai/oauth/claude-code-client-metadata"

var demoWords = strings.Fields(`plan review send draft call check update build fix order print
	budget invoice site page report meeting school library fees payment notice banner
	design proposal client schedule backup server form results exam uniform transport`)

// seedDemo is "updesk seed-demo [tokens.json]".
func (im *importer) seedDemo(ctx context.Context, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: updesk seed-demo [tokens.json]")
	}
	path := filepath.Join(im.app.Config.DataDir, "demo-tokens.json")
	if len(args) == 1 {
		path = args[0]
	}
	if err := im.seed(ctx, demoSize, path); err != nil {
		return err
	}
	fmt.Printf("Seeded %d tasks, %d documents and %d people. Tokens are in %s\n",
		demoSize.tasks, demoSize.docs, demoSize.users, path)
	return nil
}

func secretToken() string {
	raw := make([]byte, 32)
	rand.Read(raw) // crypto/rand never fails
	return base64.RawURLEncoding.EncodeToString(raw)
}

// hashed is how sessions and OAuth tokens are stored.
func hashed(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// seeder inserts through one transaction and keeps the first error.
type seeder struct {
	ctx context.Context
	tx  *sql.Tx
	st  map[string]*sql.Stmt
	err error
	rnd *mrand.Rand
}

func (s *seeder) insert(query string, args ...any) int64 {
	if s.err != nil {
		return 0
	}
	stmt := s.st[query]
	if stmt == nil {
		if stmt, s.err = s.tx.PrepareContext(s.ctx, query); s.err != nil {
			return 0
		}
		s.st[query] = stmt
	}
	res, err := stmt.ExecContext(s.ctx, args...)
	if err != nil {
		s.err = err
		return 0
	}
	id, err := res.LastInsertId()
	s.err = err
	return id
}

func (s *seeder) words(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = demoWords[s.rnd.IntN(len(demoWords))]
	}
	return strings.Join(out, " ")
}

// batches runs fn for 0..n-1, committing every 2,000 so the write-ahead log
// stays small.
func (im *importer) batches(ctx context.Context, rnd *mrand.Rand, n int, fn func(s *seeder, i int)) error {
	const size = 2000
	for from := 0; from < n; from += size {
		err := im.app.Tx(ctx, func(tx *sql.Tx) error {
			s := &seeder{ctx: ctx, tx: tx, st: map[string]*sql.Stmt{}, rnd: rnd}
			for i := from; i < min(n, from+size) && s.err == nil; i++ {
				fn(s, i)
			}
			return s.err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (im *importer) seed(ctx context.Context, size seedSize, path string) error {
	if !im.app.Config.Dev {
		return errors.New("seed-demo only runs with UPDESK_DEV=1")
	}
	var tasks int
	if err := im.app.RDB.QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&tasks); err != nil {
		return err
	}
	if tasks > 0 {
		return errors.New("seed-demo needs an empty database; this one has tasks")
	}
	now := im.app.Now()
	stamp := core.Stamp(now)
	day := func(offset int) string { return core.Day(now.AddDate(0, 0, offset)) }
	ago := func(d time.Duration) string { return core.Stamp(now.Add(-d)) }
	rnd := mrand.New(mrand.NewPCG(1, 2))

	// People, each with a session and a connected Claude.
	var people []int64
	var out demoTokens
	err := im.batches(ctx, rnd, size.users, func(s *seeder, i int) {
		u := demoUser{Email: fmt.Sprintf("demo%02d@example.com", i+1), Role: core.RoleMember,
			Session: secretToken(), Bearer: secretToken()}
		if i < 2 {
			u.Role = core.RoleAdmin
		}
		id := s.insert(`INSERT INTO users (email, name, role, is_manager, active, created_at) VALUES (?,?,?,?,1,?)`,
			u.Email, fmt.Sprintf("Demo%02d Person", i+1), u.Role, i == 2, stamp) // one team manager
		s.insert(`INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?,?,?,?)`,
			hashed(u.Session), id, core.Stamp(now.Add(30*24*time.Hour)), stamp)
		grant := s.insert(`INSERT INTO oauth_grants (user_id, client_id, client_name, created_at) VALUES (?,?,?,?)`,
			id, demoClient, "Claude Code", stamp)
		// Longer than a real access token, so a test can follow the seeding later.
		s.insert(`INSERT INTO oauth_tokens (token_hash, kind, grant_id, resource, expires_at) VALUES (?,'access',?,?,?)`,
			hashed(u.Bearer), grant, im.app.Config.BaseURL+"/mcp", core.Stamp(now.Add(7*24*time.Hour)))
		people = append(people, id)
		out.Users = append(out.Users, u)
	})
	if err != nil {
		return err
	}
	person := func(s *seeder) int64 { return people[s.rnd.IntN(len(people))] }

	var projects []int64
	err = im.batches(ctx, rnd, 8, func(s *seeder, i int) {
		projects = append(projects, s.insert(`INSERT INTO projects (name, slug, created_at) VALUES (?,?,?)`,
			fmt.Sprintf("Demo project %d", i+1), fmt.Sprintf("demo-project-%d", i+1), stamp))
	})
	if err != nil {
		return err
	}

	var ids, parents []int64
	statuses := []struct {
		name string
		upTo int // out of 100
	}{{"done", 60}, {"archived", 65}, {"backlog", 75}, {"todo", 87}, {"doing", 95}, {"review", 100}}
	err = im.batches(ctx, rnd, size.tasks, func(s *seeder, i int) {
		roll, status := s.rnd.IntN(100), ""
		for _, c := range statuses {
			if roll < c.upTo {
				status = c.name
				break
			}
		}
		age := time.Duration(s.rnd.IntN(360*24)) * time.Hour
		var due, completed, parent any
		if s.rnd.IntN(5) > 0 {
			// Open work is due around now; finished work was due around its age.
			if status == "done" || status == "archived" {
				due = day(-int(age/(24*time.Hour)) + s.rnd.IntN(20) - 5)
			} else {
				due = day(s.rnd.IntN(120) - 30)
			}
		}
		if status == "done" {
			completed = ago(time.Duration(s.rnd.Int64N(int64(age) + 1)))
		}
		if len(parents) > 0 && s.rnd.IntN(100) < 15 {
			parent = parents[s.rnd.IntN(len(parents))]
		}
		creator := person(s)
		id := s.insert(`INSERT INTO tasks (project_id, parent_id, title, body, status, priority, due_date, completed_at,
				created_by, updated_by, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
			projects[s.rnd.IntN(len(projects))], parent, s.words(3+s.rnd.IntN(5)),
			store.BodyTemplate+s.words(20+s.rnd.IntN(60)), status, s.rnd.IntN(5), due, completed,
			creator, creator, ago(age), ago(age/2))
		ids = append(ids, id)
		if parent == nil {
			parents = append(parents, id)
		}
		if s.rnd.IntN(20) > 0 { // one in twenty needs an owner
			first := s.rnd.IntN(len(people))
			s.insert(`INSERT INTO task_assignees (task_id, user_id) VALUES (?,?)`, id, people[first])
			if len(people) > 1 && s.rnd.IntN(5) == 0 {
				s.insert(`INSERT INTO task_assignees (task_id, user_id) VALUES (?,?)`, id, people[(first+1)%len(people)])
			}
		}
		if s.rnd.IntN(4) == 0 {
			s.insert(`INSERT INTO comments (task_id, user_id, body, created_at) VALUES (?,?,?,?)`,
				id, person(s), s.words(5+s.rnd.IntN(20)), ago(age/2))
		}
		if s.rnd.IntN(3) == 0 {
			worked := s.rnd.IntN(90)
			s.insert(`INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at) VALUES (?,?,?,?,?,?)`,
				person(s), id, day(-worked), 15*(1+s.rnd.IntN(12)), s.words(4), ago(time.Duration(worked)*24*time.Hour))
		}
	})
	if err != nil {
		return err
	}

	var docs []int64
	err = im.batches(ctx, rnd, size.docs, func(s *seeder, i int) {
		var parent any
		if len(docs) > 10 && s.rnd.IntN(10) < 7 {
			parent = docs[s.rnd.IntN(10+len(docs)/10)%len(docs)]
		}
		title, author := fmt.Sprintf("%s %d", s.words(3), i+1), person(s)
		var mentioned int64
		body := "## " + s.words(3) + "\n\n" + s.words(150+s.rnd.IntN(200)) + "\n"
		if len(ids) > 0 {
			mentioned = ids[s.rnd.IntN(len(ids))]
			body += "\nSee " + core.Key(mentioned) + " for the work.\n"
		}
		id := s.insert(`INSERT INTO docs (parent_id, title, body, created_by, updated_by, created_at, updated_at)
			VALUES (?,?,?,?,?,?,?)`, parent, title, body, author, author, stamp, stamp)
		s.insert(`INSERT INTO doc_revisions (doc_id, title, body, user_id, created_at) VALUES (?,?,?,?,?)`,
			id, title, body, author, stamp)
		if mentioned != 0 {
			s.insert(`INSERT INTO doc_tasks (doc_id, task_id) VALUES (?,?)`, id, mentioned)
		}
		docs = append(docs, id)
	})
	if err != nil {
		return err
	}

	// A little of everything else, so that no page of the test is empty.
	err = im.batches(ctx, rnd, 30, func(s *seeder, i int) {
		from := s.rnd.IntN(40) - 10
		status := []string{"approved", "approved", "pending"}[i%3]
		s.insert(`INSERT INTO leave_requests (user_id, kind, start_date, end_date, status, created_at) VALUES (?,'casual',?,?,?,?)`,
			person(s), day(from), day(from+s.rnd.IntN(3)), status, stamp)
		if i < 5 {
			s.insert(`INSERT INTO notices (title, body, created_by, created_at, updated_at) VALUES (?,?,?,?,?)`,
				"Demo notice: "+s.words(3), s.words(25), people[0], stamp, stamp)
		}
	})
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
