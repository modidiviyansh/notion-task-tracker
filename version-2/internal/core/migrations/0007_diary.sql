-- The daily diary. Additive only: the live database already holds data.

-- Time that belongs to no task: standups, meetings and other work.
CREATE TABLE other_time (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id),
  day        TEXT NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  kind       TEXT NOT NULL CHECK (kind IN ('standup','meeting','other')),
  project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  minutes    INTEGER NOT NULL CHECK (minutes BETWEEN 1 AND 1440),
  note       TEXT NOT NULL CHECK (trim(note) <> ''),
  created_at TEXT NOT NULL
);
CREATE INDEX other_time_user ON other_time(user_id, day);
CREATE INDEX other_time_day ON other_time(day);

-- One person's day. No row means an open draft. Submitted and approved days are
-- locked. A lead decides a week's submitted days together.
CREATE TABLE diary_days (
  user_id      INTEGER NOT NULL REFERENCES users(id),
  day          TEXT NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  status       TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','approved','sent_back')),
  blockers     TEXT NOT NULL DEFAULT '',
  note         TEXT NOT NULL DEFAULT '', -- why it was sent back
  submitted_at TEXT,
  decided_by   INTEGER REFERENCES users(id),
  decided_at   TEXT,
  PRIMARY KEY (user_id, day)
) WITHOUT ROWID;
CREATE INDEX diary_days_status ON diary_days(status, day);

-- Weeks submitted or decided before days existed keep their state. The
-- timesheets table is no longer used.
INSERT INTO diary_days (user_id, day, status, note, submitted_at, decided_by, decided_at)
SELECT DISTINCT e.user_id, e.day, CASE s.status WHEN 'rejected' THEN 'sent_back' ELSE s.status END,
  s.note, s.submitted_at, s.decided_by, s.decided_at
FROM time_entries e
JOIN timesheets s ON s.user_id = e.user_id AND s.week_start = date(e.day, 'weekday 0', '-6 days');

-- Every hour a person wrote down, whether or not it was for a task. Read totals
-- from here; write to time_entries or other_time.
CREATE VIEW all_time AS
  SELECT e.id, e.user_id, e.task_id, t.project_id, 'task' AS kind, e.day, e.minutes, e.note, e.created_at
  FROM time_entries e JOIN tasks t ON t.id = e.task_id
  UNION ALL
  SELECT id, user_id, NULL, project_id, kind, day, minutes, note, created_at FROM other_time;
