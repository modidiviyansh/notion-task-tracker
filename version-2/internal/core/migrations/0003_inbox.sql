-- Inbox notifications for task assignments, comments/mentions, leave, hours and notices.
-- Additive only: the live database already holds data.

CREATE TABLE inbox (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  actor_id   INTEGER REFERENCES users(id) ON DELETE SET NULL,
  kind       TEXT NOT NULL CHECK (kind IN (
    'task_assigned', 'task_comment', 'task_mention',
    'leave_asked', 'leave_approved', 'leave_rejected',
    'hours_submitted', 'hours_approved', 'hours_rejected',
    'notice'
  )),
  task_id    INTEGER REFERENCES tasks(id) ON DELETE CASCADE,
  leave_id   INTEGER REFERENCES leave_requests(id) ON DELETE CASCADE,
  notice_id  INTEGER REFERENCES notices(id) ON DELETE CASCADE,
  week_start TEXT CHECK (week_start IS NULL OR week_start GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  week_user  INTEGER REFERENCES users(id) ON DELETE CASCADE,
  read_at    TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX inbox_user ON inbox(user_id, read_at, id DESC);
CREATE INDEX inbox_user_id ON inbox(user_id, id DESC);
