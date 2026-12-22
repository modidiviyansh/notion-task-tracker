-- UpDesk schema. Days are 'YYYY-MM-DD' (Asia/Kolkata); timestamps are RFC 3339 UTC.
-- Never use INSERT OR REPLACE on tasks or docs: it skips the delete triggers and
-- corrupts the search index. Use ON CONFLICT ... DO UPDATE.

CREATE TABLE users (
  id         INTEGER PRIMARY KEY,
  email      TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (email <> ''),
  name       TEXT NOT NULL CHECK (trim(name) <> ''),
  role       TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin','member')),
  active     INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0,1)),
  created_at TEXT NOT NULL
);

CREATE TABLE login_codes (
  email      TEXT NOT NULL PRIMARY KEY COLLATE NOCASE,
  code_hash  TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  sent_at    TEXT NOT NULL
);

CREATE TABLE sessions (
  token_hash TEXT NOT NULL PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX sessions_user ON sessions(user_id);
CREATE INDEX sessions_expiry ON sessions(expires_at);

CREATE TABLE projects (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (trim(name) <> ''),
  slug       TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (slug <> ''),
  archived   INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0,1)),
  created_at TEXT NOT NULL
);

CREATE TABLE tasks (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id   INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  parent_id    INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
  title        TEXT NOT NULL CHECK (trim(title) <> '' AND length(title) <= 1000),
  body         TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'todo' CHECK (status IN ('backlog','todo','doing','review','done','archived')),
  priority     INTEGER NOT NULL DEFAULT 0 CHECK (priority BETWEEN 0 AND 4),
  due_date     TEXT CHECK (due_date IS NULL OR due_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  completed_at TEXT,
  created_by   INTEGER NOT NULL REFERENCES users(id),
  updated_by   INTEGER NOT NULL REFERENCES users(id),
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  source       TEXT NOT NULL DEFAULT 'web' CHECK (source IN ('web','claude','import')),
  external_id  TEXT UNIQUE,
  CHECK (parent_id IS NULL OR parent_id <> id)
);
CREATE INDEX tasks_status ON tasks(status, priority, due_date);
CREATE INDEX tasks_due ON tasks(due_date);
CREATE INDEX tasks_completed ON tasks(completed_at);
CREATE INDEX tasks_parent ON tasks(parent_id);
CREATE INDEX tasks_project ON tasks(project_id);
CREATE INDEX tasks_creator ON tasks(created_by);

CREATE TABLE task_assignees (
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  user_id INTEGER NOT NULL REFERENCES users(id),
  PRIMARY KEY (task_id, user_id)
) WITHOUT ROWID;
CREATE INDEX task_assignees_user ON task_assignees(user_id, task_id);

CREATE TABLE comments (
  id         INTEGER PRIMARY KEY,
  task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  user_id    INTEGER NOT NULL REFERENCES users(id),
  body       TEXT NOT NULL CHECK (trim(body) <> ''),
  created_at TEXT NOT NULL
);
CREATE INDEX comments_task ON comments(task_id, id);

CREATE TABLE task_links (
  id         INTEGER PRIMARY KEY,
  task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  kind       TEXT NOT NULL CHECK (kind IN ('pr','commit')),
  url        TEXT NOT NULL,
  title      TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  UNIQUE (task_id, url)
);

CREATE TABLE docs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  parent_id  INTEGER REFERENCES docs(id) ON DELETE SET NULL,
  title      TEXT NOT NULL CHECK (trim(title) <> ''),
  body       TEXT NOT NULL DEFAULT '',
  version    INTEGER NOT NULL DEFAULT 1,
  archived   INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0,1)),
  created_by INTEGER NOT NULL REFERENCES users(id),
  updated_by INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  CHECK (parent_id IS NULL OR parent_id <> id)
);
-- Covers the page tree, which must not read through long bodies to draw itself.
CREATE INDEX docs_parent ON docs(parent_id, title, archived, updated_at);

CREATE TABLE doc_revisions (
  id         INTEGER PRIMARY KEY,
  doc_id     INTEGER NOT NULL REFERENCES docs(id) ON DELETE CASCADE,
  title      TEXT NOT NULL,
  body       TEXT NOT NULL,
  user_id    INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL
);
CREATE INDEX doc_revisions_doc ON doc_revisions(doc_id, id);

CREATE TABLE doc_tasks (
  doc_id  INTEGER NOT NULL REFERENCES docs(id) ON DELETE CASCADE,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  PRIMARY KEY (doc_id, task_id)
) WITHOUT ROWID;
CREATE INDEX doc_tasks_task ON doc_tasks(task_id);

CREATE VIRTUAL TABLE tasks_fts USING fts5(title, body, content='tasks', content_rowid='id', tokenize='unicode61 remove_diacritics 2');
CREATE TRIGGER tasks_fts_insert AFTER INSERT ON tasks BEGIN
  INSERT INTO tasks_fts(rowid, title, body) VALUES (new.id, new.title, new.body);
END;
CREATE TRIGGER tasks_fts_delete AFTER DELETE ON tasks BEGIN
  INSERT INTO tasks_fts(tasks_fts, rowid, title, body) VALUES ('delete', old.id, old.title, old.body);
END;
CREATE TRIGGER tasks_fts_update AFTER UPDATE OF id, title, body ON tasks BEGIN
  INSERT INTO tasks_fts(tasks_fts, rowid, title, body) VALUES ('delete', old.id, old.title, old.body);
  INSERT INTO tasks_fts(rowid, title, body) VALUES (new.id, new.title, new.body);
END;

CREATE VIRTUAL TABLE docs_fts USING fts5(title, body, content='docs', content_rowid='id', tokenize='unicode61 remove_diacritics 2', prefix='2 3');
CREATE TRIGGER docs_fts_insert AFTER INSERT ON docs BEGIN
  INSERT INTO docs_fts(rowid, title, body) VALUES (new.id, new.title, new.body);
END;
CREATE TRIGGER docs_fts_delete AFTER DELETE ON docs BEGIN
  INSERT INTO docs_fts(docs_fts, rowid, title, body) VALUES ('delete', old.id, old.title, old.body);
END;
CREATE TRIGGER docs_fts_update AFTER UPDATE OF id, title, body ON docs BEGIN
  INSERT INTO docs_fts(docs_fts, rowid, title, body) VALUES ('delete', old.id, old.title, old.body);
  INSERT INTO docs_fts(rowid, title, body) VALUES (new.id, new.title, new.body);
END;

-- RESTRICT: logged hours (and approved weeks) must not vanish with a task.
CREATE TABLE time_entries (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id),
  task_id    INTEGER NOT NULL REFERENCES tasks(id) ON DELETE RESTRICT,
  day        TEXT NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  minutes    INTEGER NOT NULL CHECK (minutes BETWEEN 1 AND 1440),
  note       TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX time_entries_user ON time_entries(user_id, day);
CREATE INDEX time_entries_task ON time_entries(task_id);
CREATE INDEX time_entries_day ON time_entries(day);

CREATE TABLE timesheets (
  user_id      INTEGER NOT NULL REFERENCES users(id),
  week_start   TEXT NOT NULL CHECK (week_start GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  status       TEXT NOT NULL CHECK (status IN ('submitted','approved','rejected')),
  note         TEXT NOT NULL DEFAULT '',
  submitted_at TEXT NOT NULL,
  decided_by   INTEGER REFERENCES users(id),
  decided_at   TEXT,
  PRIMARY KEY (user_id, week_start)
) WITHOUT ROWID;
CREATE INDEX timesheets_status ON timesheets(status, week_start);

CREATE TABLE leave_requests (
  id           INTEGER PRIMARY KEY,
  user_id      INTEGER NOT NULL REFERENCES users(id),
  kind         TEXT NOT NULL CHECK (kind IN ('casual','sick','other')),
  start_date   TEXT NOT NULL CHECK (start_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  end_date     TEXT NOT NULL CHECK (end_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  half_day     INTEGER NOT NULL DEFAULT 0 CHECK (half_day IN (0,1)),
  reason       TEXT NOT NULL DEFAULT '',
  status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected','cancelled')),
  decided_by   INTEGER REFERENCES users(id),
  decided_note TEXT NOT NULL DEFAULT '',
  decided_at   TEXT,
  created_at   TEXT NOT NULL,
  CHECK (end_date >= start_date),
  CHECK (half_day = 0 OR start_date = end_date)
);
CREATE INDEX leave_user ON leave_requests(user_id, start_date);
CREATE INDEX leave_status ON leave_requests(status, start_date);

CREATE TABLE notices (
  id         INTEGER PRIMARY KEY,
  title      TEXT NOT NULL CHECK (trim(title) <> ''),
  body       TEXT NOT NULL DEFAULT '',
  pinned     INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0,1)),
  expires_on TEXT,
  created_by INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX notices_order ON notices(pinned, created_at);

CREATE TABLE app_links (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL CHECK (trim(name) <> ''),
  url         TEXT NOT NULL CHECK (url LIKE 'https://%' OR url LIKE 'http://%'),
  description TEXT NOT NULL DEFAULT '',
  position    INTEGER NOT NULL DEFAULT 0
);
INSERT INTO app_links (name, url, description, position) VALUES
  ('The Uplift Co',      'https://theupliftco.com',            'Company website', 1),
  ('GCM Convent School', 'https://www.gcmconventschool.in',    'School website',  2),
  ('Smart Pay',          'https://pay.gcmconventschool.in',    '',                3),
  ('uLib',               'https://ulib.gcmconventschool.in',   '',                4),
  ('GCM Notified',       'https://notify.gcmconventschool.in', '',                5);

CREATE TABLE oauth_grants (
  id           INTEGER PRIMARY KEY,
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  client_id    TEXT NOT NULL,
  client_name  TEXT NOT NULL,
  created_at   TEXT NOT NULL,
  last_used_at TEXT,
  revoked_at   TEXT
);
CREATE INDEX oauth_grants_user ON oauth_grants(user_id);

CREATE TABLE oauth_codes (
  code_hash    TEXT NOT NULL PRIMARY KEY,
  client_id    TEXT NOT NULL,
  user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  redirect_uri TEXT NOT NULL,
  challenge    TEXT NOT NULL,
  resource     TEXT NOT NULL,
  expires_at   TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE oauth_tokens (
  token_hash TEXT NOT NULL PRIMARY KEY,
  kind       TEXT NOT NULL CHECK (kind IN ('access','refresh')),
  grant_id   INTEGER NOT NULL REFERENCES oauth_grants(id) ON DELETE CASCADE,
  resource   TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  used_at    TEXT
) WITHOUT ROWID;
CREATE INDEX oauth_tokens_grant ON oauth_tokens(grant_id);

CREATE TABLE job_runs (
  job     TEXT NOT NULL,
  run_key TEXT NOT NULL,
  ran_at  TEXT NOT NULL,
  PRIMARY KEY (job, run_key)
) WITHOUT ROWID;
