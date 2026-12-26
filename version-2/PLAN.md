# UpDesk: build plan

The Uplift Co's internal team app. Version 2 of the Notion system described in [BRIEF.md](BRIEF.md). Address: `https://updesk.theupliftco.com`.

## Decisions (from the owner)

| Topic | Decision |
|---|---|
| Name | UpDesk. Menu names use "up": UpNext, UpBoard, UpTasks, UpDocs, UpHours, UpLeave, Uplytics, UpNotices, UpLinks, UpConnect, UpTeam |
| Sign-in | 6-digit code emailed through Resend. Only addresses added by an admin |
| Roles | Member, Team manager, Admin. Stored as `role` (`admin`, `member`) plus `is_manager` |
| Visibility | A member sees only their own work; a lead (admin or team manager) sees all. Documents are shared |
| Hours | Written in a daily diary (tasks, standups, meetings, other). A day locks when submitted; an admin or a team manager approves a week at once. A main task needs hours to be Done. See [DIARY.md](DIARY.md) |
| Leave | Request, then an admin or a team manager approves or rejects. No balances |
| Google Chat | Alerts and notices only. No task form in Chat |
| Claude | All staff connect their own Claude and sign in; tasks carry their name |
| Limit | 10 concurrent users, app container under 100 MB RAM |

Not built: balances, file uploads, chat, live co-editing, habits, calendar sync, timers, AI drafting inside the app.

## Rules for every part

- Simple beats clever. No feature that is not listed here.
- One Go program (module `updesk`, `CGO_ENABLED=0`), one SQLite file, one container.
- Dependencies, and no others: `modernc.org/sqlite`, `github.com/yuin/goldmark`, `github.com/modelcontextprotocol/go-sdk` (v1.9.x).
- Server-rendered `html/template` pages. Small vanilla JavaScript only: no frameworks, no third-party scripts, no build step. Every page works without JavaScript except drag and drop and the live date preview.
- No inline `<script>` and no `on...=` attributes (the content security policy forbids them).
- The repository is public: no real names, emails, keys or task data in code, tests or docs. Use `example.com`.
- Times and dates are Asia/Kolkata. Dates are stored `YYYY-MM-DD`; timestamps RFC 3339 UTC. Numeric dates typed by people are day first.
- Paginate every list (50 per page). Cap request bodies (1 MB; 5 MB for CSV import).
- Every page is usable on a phone.

## Layout

```
version-2/
  go.mod  Dockerfile  .dockerignore  README.md
  cmd/updesk/        main: serve | import <csv> | seed-demo | backup
  cmd/upload/        load test
  internal/core/     config, database, migrations, auth, email, chat, web rendering, layout, CSS, markdown, UpTeam (members), PWA
  internal/core/coretest/   test helpers
  internal/store/    tasks, projects, comments: the only place task visibility is decided
  internal/dates/    smart date and token parsing
  internal/tasks/    UpBoard, UpTasks, task page, quick add, calendar
  internal/docs/     UpDocs
  internal/hours/    UpHours
  internal/leave/    UpLeave
  internal/home/     UpNext, UpNotices, UpLinks
  internal/analytics/  Uplytics
  internal/connect/  UpConnect: OAuth and MCP
  internal/jobs/     scheduler, Chat alerts, backups, GitHub webhook
  internal/importer/ Notion CSV import and CSV export
```

Each feature package exposes `Register(app *core.App)`, embeds its own templates and static files, and imports only `core`, `store`, `dates` and the standard library (plus its allowed dependency). A feature package never imports another feature package.

## Core contract

`core.App` holds config, a writer pool (`DB`, one connection, immediate transactions), a reader pool (`RDB`, four), the mux, the IST location and an overridable `Now`.

- `app.Page(pattern, func(w, r, *core.User))` requires sign-in; `app.LeadPage(...)` requires a lead; `app.AdminPage(...)` requires admin; `app.Public(pattern, http.HandlerFunc)`.
- `User.IsLead()` is true for admins and team managers. `core.Decides(u, alias)` is the SQL condition for whose hours and leave u may approve; writes check it inside their transaction.
- `app.Flash` queues a message; `app.FlashUndo` one with an Undo button (a task field, through `POST /tasks/{id}/set`).
- `app.Views(fsys, "page.html", ...)` parses pages against the shared layout; `views.Render(w, r, user, "page.html", core.Page{Title, Nav, Data})`. A page defines `content`, and may define `head`.
- `app.Static("tasks", fsys)` serves embedded files at `/static/tasks/`.
- `app.Markdown(src) template.HTML`: goldmark, raw HTML off, `UP-12` linked to `/tasks/12`, unsafe link schemes removed.
- `app.Chat(ctx, text)`: posts to the Google Chat webhook if configured; errors are logged, never fatal.
- `app.SendMail(ctx, to, subject, text, html)`: Resend HTTP API. In dev mode without a key it logs the message.
- `http.CrossOriginProtection` guards everything except `/mcp`, `/oauth/token`, `/oauth/register` and `/hooks/`, which never use cookies.

## Data

Migrations live in core, so feature packages add none. The live database holds real data: every change is a new, additive migration; never edit an old one or rebuild a table.

```sql
users(id, email UNIQUE NOCASE, name, role admin|member, active, created_at, is_manager 0|1)
day_plan(user_id, task_id, day, PK(user_id, task_id))           -- picked for the day; counts while the task is open
login_codes(email PK NOCASE, code_hash, expires_at, attempts, sent_at)
sessions(token_hash PK, user_id, expires_at, created_at)
projects(id, name UNIQUE NOCASE, slug UNIQUE NOCASE, archived, created_at)
tasks(id AUTOINCREMENT, project_id NULL, parent_id NULL, title, body, status, priority 0..4, due_date NULL,
      completed_at NULL, created_by, updated_by, created_at, updated_at, source web|claude|import, external_id UNIQUE NULL,
      reopened_from NULL)  -- the completed_at a reopen cleared, for its Undo
  -- status: backlog, todo, doing, review, done, archived.  priority 0 = none, 1 = urgent.
task_assignees(task_id, user_id)
comments(id, task_id, user_id, body, created_at)
task_links(id, task_id, kind pr|commit, url, title, created_at, UNIQUE(task_id,url))
docs(id, parent_id NULL, title, body, version, archived, created_by, updated_by, created_at, updated_at)
doc_revisions(id, doc_id, title, body, user_id, created_at)      -- keep 20 per doc
doc_tasks(doc_id, task_id)
docs_fts, tasks_fts                                              -- FTS5 with triggers
time_entries(id, user_id, task_id, day, minutes 1..1440, note, created_at)
timesheets(user_id, week_start, ...)                             -- retired; replaced by diary_days
other_time(id, user_id, day, kind standup|meeting|other, project_id NULL, minutes, note, created_at)
diary_days(user_id, day, status draft|submitted|approved|sent_back, blockers, note, submitted_at, decided_by, decided_at, PK(user_id, day))
all_time                                                         -- view: time_entries and other_time together
leave_requests(id, user_id, kind casual|sick|other, start_date, end_date, half_day, reason, status pending|approved|rejected|cancelled, decided_by, decided_note, decided_at, created_at)
notices(id, title, body, pinned, expires_on NULL, created_by, created_at, updated_at)
app_links(id, name, url, description, position)
oauth_grants(id, user_id, client_id, client_name, created_at, last_used_at, revoked_at)
oauth_codes(code_hash PK, client_id, user_id, redirect_uri, challenge, resource, expires_at)
oauth_tokens(token_hash PK, kind access|refresh, grant_id, resource, expires_at, used_at)
job_runs(job, run_key, ran_at, PK(job, run_key))
```

Derived, never stored: subtask progress, hours rolled up to the parent, and Delivery (No due date, On track, N days overdue, On time, N days late).

## Visibility (in `store` only)

- Admin and team manager: everything.
- Member: a task they created or are assigned to, or whose parent they created or are assigned to. Anything else returns "not found", everywhere: pages, search, documents' task links, hours, analytics, Claude.
- A member assigned only to a subtask sees the parent's key and title as plain text.
- Members can edit, comment on and log hours on any task they can see. Only admins delete, and only admins manage projects.
- A lead assigns tasks, filters by person, sees "Needs an owner", team analytics and all hours on a task.
- A team manager approves or sends back the hours and leave of members only: never their own, another manager's or an admin's.
- Admin only: people and roles, projects, import and export (with the hours CSV), deleting tasks and documents, notices, app links.
- Hours: the owner and leads. Leave kind and reason: the owner and whoever may decide the request. Approved leave shows name and dates (never the reason or kind) to everyone.

## Screens

- **Shell:** dark ink sidebar (logo on a white tile): UpNext, UpBoard, UpTasks, UpDocs, UpHours, UpLeave, Uplytics, UpNotices, UpLinks; admins also see UpTeam; bottom: UpConnect, theme switch, sign out. A search box and an "UpAdd" button on every page. Phone: top bar with a menu.
- **UpNext** (`/`): greeting, notices and app links, then **Team today** for leads (what needs them, each person's load, the most overdue tasks) or **My day** (open tasks in groups, add a task for today, hours, who is away). A lead switches with `/?view=mine`. See [WAVE1.md](WAVE1.md).
- **UpBoard** (`/board`): columns Backlog, To Do, In Progress, In Review, Done (last 14 days). Drag between columns; a status menu on each card for touch. Filter by project; leads also by person.
- **UpTasks** (`/tasks`): tabs Focus (open, by priority then due date), My work, Upcoming (month calendar by due date), Slipping, Needs an owner (leads), Shipped (with Delivery), All. Search and project filter.
- **Task** (`/tasks/{id}`): title, status, priority, assignees, due date, project, description (new tasks start with "Done looks like / Next step / Links"), subtasks with add-in-place (marking a task done while some are open asks first), comments, hours, GitHub links, documents that mention it.
- **UpAdd:** Ctrl/Cmd+K or N opens a one-line box. Smart parsing with a live preview: dates ("tomorrow", "next fri", "5 jan", "05/01", "in 3 days", "eow", "eom"), priority ("p1", "!urgent"), person ("@name"), project ("#slug"). Nothing is invented: no date or priority unless typed. Assignee defaults to the creator.
- **UpDocs** (`/docs`): page tree, Markdown editor with preview, full-text search, revisions, warning when someone else saved first. Mentioning `UP-12` links doc and task both ways.
- **UpHours** (`/hours`): the daily diary. One screen for the day's hours (tasks, standups, meetings, other, each with a "What did you do?" line), blockers and tomorrow's picks; Save or Submit day, which locks it. A week view summarises. Leads: a Team view by day, and approve or send back a week. Admins: CSV export by date range. See [DIARY.md](DIARY.md).
- **UpLeave** (`/leave`): request (kind, from, to, half day, reason), my history, cancel while pending; who is away. Leads: the pending queue they may decide. Overlapping requests are refused.
- **Uplytics** (`/analytics`): for members, their own open, slipping and shipped counts, on-time rate, hours by week and by task. For leads, also the team: Slipping, Needs an owner, Open, Shipped this week; open work by priority; workload and hours per person; delivery record; hours per project. Bars are HTML and CSS; no chart library.
- **UpNotices** (`/notices`): admins post, pin, expire and delete; optional "also post to Google Chat" (on by default).
- **UpLinks** (`/links`): admins add, order and remove. Seeded: The Uplift Co (theupliftco.com), GCM Convent School (www.gcmconventschool.in), Smart Pay (pay.gcmconventschool.in), uLib (ulib.gcmconventschool.in), GCM Notified (notify.gcmconventschool.in).
- **UpTeam** (`/team`): admins add people (name, email, role: Member, Team manager or Admin), edit, deactivate (ends their sessions and Claude access), manage projects, import and export CSV.
- **UpConnect** (`/connect`): how to add the connector to Claude, and the person's connected apps with Disconnect.

## Sign-in

`/login` asks for the email, `/login/code` for the 6 digits. Code valid 10 minutes, 5 attempts, stored hashed; a new code at most once a minute and 5 an hour per address, 30 an hour per IP. The response is the same whether or not the address is known. Session: random 32 bytes, stored hashed, 30 days, `HttpOnly`, `Secure`, `SameSite=Lax`. Addresses in `UPDESK_ADMIN_EMAILS` are created as active admins at start-up. `next=` redirects accept local paths only.

## UpConnect (Claude)

- `POST /mcp`: official Go SDK, Streamable HTTP, `Stateless: true`, `JSONResponse: true`, also accepting older protocol versions. Reject a foreign `Origin` (allow none, the base URL, `https://claude.ai`, `https://claude.com`). Without a valid token: 401 with `WWW-Authenticate: Bearer resource_metadata="<base>/.well-known/oauth-protected-resource/mcp"`.
- `GET /.well-known/oauth-protected-resource` and `.../mcp`: `resource` is exactly `<base>/mcp`.
- `GET /.well-known/oauth-authorization-server`: issuer, `/oauth/authorize`, `/oauth/token`, `code_challenge_methods_supported:["S256"]`, `token_endpoint_auth_methods_supported:["none"]`, `client_id_metadata_document_supported:true`, `grant_types_supported:["authorization_code","refresh_token"]`, `response_types_supported:["code"]`, `authorization_response_iss_parameter_supported:true`.
- Only these client IDs, hardcoded (no fetching, no registration):
  `https://claude.ai/oauth/mcp-oauth-client-metadata` with redirect `https://claude.ai/api/mcp/auth_callback`, and
  `https://claude.ai/oauth/claude-code-client-metadata` with redirect `http://localhost:<any>/callback` or `http://127.0.0.1:<any>/callback`.
- `/oauth/authorize` uses the web session (sign in first, then return), shows a consent screen naming the client and redirect host; the Allow button is a POST. This page's CSP `form-action` must also allow `https://claude.ai` and the validated localhost origin, or the redirect is blocked.
- Codes: single use, 60 seconds, bound to client, redirect URI, PKCE challenge and resource. Access token 1 hour, refresh token 30 days and rotated; reusing a spent refresh token revokes the whole grant. Tokens stored hashed. Token errors use `invalid_grant`. Deactivated users fail at once.
- Tools (each with a title and hints; the acting person always comes from the token): `whoami` (name, today's date, timezone), `list_projects`, `list_people` (names only), `find_tasks` (visible open tasks: key, title, project, status; no descriptions), `add_task` (title, project?, description?, due_date? YYYY-MM-DD, priority? 1-4, assignees? names; defaults to self), `add_subtask` (parent key, title, due_date?, priority?, assignees?). No update or delete. Never invent a date or priority. 30 writes a minute per person; an identical title by the same person within 60 seconds returns the existing task. `source = claude`.

## Jobs, Chat, GitHub, backups

- Weekdays 09:00: one Chat message listing open urgent (P1) tasks, if any. Friday 17:00: digest (shipped this week, slipping, needs an owner). Each run is claimed by inserting into `job_runs`, so overlapping containers send once. A job more than 6 hours late is skipped.
- Overdue tasks stay where they are and show "N days late". Nothing moves them.
- Every 6 hours: `VACUUM INTO` `<data>/backups/`, keep the newest 28.
- `POST /hooks/github`: verify `X-Hub-Signature-256` with `GITHUB_WEBHOOK_SECRET` (endpoint off when unset); `UP-12` in commit messages, pull request titles, bodies or branch names adds a link to that task. Accept only `https://github.com/` URLs; for pull requests accept authors whose association is OWNER, MEMBER or COLLABORATOR.

## Import

Admin upload on UpTeam (preview, then apply) and `updesk import file.csv`. Source: the Notion export (`Task Name, Status, Priority, Assignee, Due Date, End Date, Completed At, Parent Task, Task Details, ..., Page Notes, Notion ID`, UTF-8 with BOM). Keyed on Notion ID, so re-running updates rather than duplicates. Due date is the first date of a range (`a to b`). For Done tasks, completed_at is End Date, else Completed At. Priority `P1 - Urgent` is 1. Body is Task Details plus Page Notes. Parent is matched by title. Assignees match members by name (case-insensitive, then first name); unmatched names are reported. Blank titles are skipped and reported. CSV export neutralises cells beginning with `= + - @`.

## Look

From theupliftco.com. Tokens: ink `#050a1f`, ink-2 `#0b1335`, navy `#0329a6`, blue `#0a2cf0`, sky `#4e97e4`, gold `#ffc531`, paper `#f3efe6`, paper-2 `#e9e3d6`, white. Fonts from Google Fonts: Bricolage Grotesque (interface; headings 800 with tight tracking), Instrument Serif italic (one accent word in a page heading), JetBrains Mono (keys, dates, hours, small uppercase kickers with a gold dot).

- Light: page paper, cards white, text ink, muted `#565c70`, primary button gold with ink text.
- Dark: page ink, cards ink-2, muted `#9ea3b8`, primary button gold with ink text, links sky.
- Gold is never text on a light background (use `#8a5d00`); blue is never text on dark.
- Ink header block. Pill buttons and chips, 16px cards, 6px inputs, 14px body, dense rows, tabular numbers, 150 to 200 ms transitions with `cubic-bezier(.22,1,.36,1)`, respect reduced motion.
- Voice: short, confident, plain. "Built to rise." Empty states are friendly and use "up" words where natural ("All caught up").
- Theme follows the device; the switch stores a cookie.

## Running

Environment: `UPDESK_BASE_URL`, `UPDESK_ADMIN_EMAILS`, `UPDESK_DATA_DIR` (default `.local`, `/data` in the image), `PORT` (8080), `RESEND_API_KEY`, `UPDESK_MAIL_FROM`, `GOOGLE_CHAT_WEBHOOK_URL`, `GITHUB_WEBHOOK_SECRET`, `UPDESK_DEV` (logs codes, allows plain HTTP cookies; refused when the base URL is https).

Memory: `GOMEMLIMIT=50MiB`; SQLite `journal_mode=WAL`, `foreign_keys=ON`, `busy_timeout=5000`, `synchronous=FULL`, `cache_size=-1024`, `mmap_size=0`, `soft_heap_limit=16777216`; bounded request bodies and lists. SQLite memory is outside the Go heap, so the proof is the container, not Go's numbers.

Proof: in Docker with `--memory=100m --memory-swap=100m`, seed 20,000 tasks and 500 documents, run `cmd/upload` with 10 concurrent users across pages, search, writes and Claude calls, with a backup during the run. Pass: anonymous memory under 80 MB at peak, no out-of-memory kill, 95th percentile under 300 ms.

Image: build stage `golang:1.26-alpine`, run stage Alpine, non-root, volume `/data`, `HEALTHCHECK` with `wget` on `/healthz`.

## Going live

GitHub builds and deploys. The server only downloads the finished image and nothing is run in a server terminal.

1. DNS A record `updesk.theupliftco.com` to the Coolify server (done).
2. `.github/workflows/updesk.yml`: every push to `master` that touches `version-2/` is formatted, vetted and tested, built into `ghcr.io/modidiviyansh/updesk`, pushed, and Coolify is told to redeploy. A failing test stops the deploy.
3. Coolify, through its web pages: new project `UpDesk` with a Docker Image application, domain, port 8080, volume `/data`, memory limit 100 MB, environment variables. Existing Coolify projects are not touched.
4. The owner types the secret values: `COOLIFY_TOKEN` (deploy permission only) into GitHub; `RESEND_API_KEY` and `GOOGLE_CHAT_WEBHOOK_URL` into Coolify.
5. Add members, import the CSV, add the connector in Claude.
6. After sign-off: turn off version 1's scheduled jobs, old dashboard and Apps Script.
