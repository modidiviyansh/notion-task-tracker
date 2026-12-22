# UpDesk

The Uplift Co's internal team app: tasks, docs, hours, leave and notices, with a
Claude connector. One Go program, one SQLite file, one container.
[PLAN.md](PLAN.md) is the specification.

## Run it locally

```sh
cd version-2
UPDESK_DEV=1 UPDESK_ADMIN_EMAILS=admin@example.com go run ./cmd/updesk
```

Open http://localhost:8080, enter the address, and copy the 6-digit code from the
log (dev mode writes it there instead of sending email).

## Commands

| Command | Does |
|---|---|
| `updesk` or `updesk serve` | run the server |
| `updesk backup` | write a copy of the database to `<data>/backups/` (keeps 28) |
| `updesk import file.csv` | import a Notion export |
| `updesk seed-demo` | fill an empty database with made-up data |

`import` and `seed-demo` are provided by feature packages.

## Settings (environment)

| Variable | Default | Notes |
|---|---|---|
| `UPDESK_BASE_URL` | | required: the public address, no path. With `UPDESK_DEV=1` it defaults to `http://localhost:$PORT` |
| `UPDESK_ADMIN_EMAILS` | | comma separated; always active admins |
| `UPDESK_DATA_DIR` | `.local` | `/data` in the image |
| `PORT` | `8080` | |
| `RESEND_API_KEY` | | needed to send sign-in codes |
| `UPDESK_MAIL_FROM` | | required with the key, e.g. `UpDesk <desk@example.com>` |
| `GOOGLE_CHAT_WEBHOOK_URL` | | alerts off when unset |
| `GITHUB_WEBHOOK_SECRET` | | `/hooks/github` off when unset |
| `UPDESK_DEV` | | `1` logs codes and allows plain HTTP; refused with an https base URL |

## Check

```sh
gofmt -l . && go vet ./... && go test ./...
```

## Load test

Against a throw-away server only: it fills and changes the database.

```sh
UPDESK_DEV=1 UPDESK_ADMIN_EMAILS=admin@example.com go run ./cmd/updesk seed-demo
UPDESK_DEV=1 UPDESK_ADMIN_EMAILS=admin@example.com go run ./cmd/updesk &
go run ./cmd/upload -base http://localhost:8080 -tokens .local/demo-tokens.json -duration 60s
```

The proof in PLAN.md is the same run against the image started with
`--memory=100m --memory-swap=100m`, taking a backup during the run.
Run `seed-demo` with the same `UPDESK_BASE_URL` as the server: the Claude tokens
it writes are bound to that address.

## Layout

`cmd/updesk` starts the program. `internal/core` is the platform (config,
database, sign-in, layout, UpTeam); `internal/core/coretest` helps feature tests.
Every other package under `internal/` is one feature and exposes
`Register(app *core.App)`.

## Deploying

A push to `master` that touches `version-2/` is tested, built into a container
image and deployed by `.github/workflows/updesk.yml`. Back up the `/data` volume.
