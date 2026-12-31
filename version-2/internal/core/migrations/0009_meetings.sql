-- A standup or meeting that more than one person was in. Each person's hours stay
-- their own row in other_time; this ties those rows together and holds the one
-- set of minutes. The meeting's length sets each person's hours. Additive only: the live database holds data.
CREATE TABLE meetings (
  id         INTEGER PRIMARY KEY,
  kind       TEXT NOT NULL CHECK (kind IN ('standup','meeting')),
  day        TEXT NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  minutes    INTEGER NOT NULL CHECK (minutes BETWEEN 1 AND 1440),
  title      TEXT NOT NULL CHECK (trim(title) <> ''),
  project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  -- The minutes of the meeting, shared by everyone in it.
  actionables TEXT NOT NULL DEFAULT '',
  learnings   TEXT NOT NULL DEFAULT '',
  created_by INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL
);

-- Who was in it, its creator too. skipped means "not for my hours".
CREATE TABLE meeting_people (
  meeting_id INTEGER NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
  user_id    INTEGER NOT NULL REFERENCES users(id),
  skipped    INTEGER NOT NULL DEFAULT 0 CHECK (skipped IN (0,1)),
  PRIMARY KEY (meeting_id, user_id)
) WITHOUT ROWID;
CREATE INDEX meeting_people_user ON meeting_people(user_id, skipped);

ALTER TABLE other_time ADD COLUMN meeting_id INTEGER REFERENCES meetings(id) ON DELETE SET NULL;
CREATE INDEX other_time_meeting ON other_time(meeting_id);
