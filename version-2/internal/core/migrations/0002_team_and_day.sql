-- Team managers and each person's picks for the day. Additive only: the live
-- database already holds data.

ALTER TABLE users ADD COLUMN is_manager INTEGER NOT NULL DEFAULT 0 CHECK (is_manager IN (0,1));

-- The completed_at that a reopen cleared, so that Undo can put it back. Any
-- later change of status forgets it.
ALTER TABLE tasks ADD COLUMN reopened_from TEXT;

-- A task a person picked to work on. It counts while the task is open.
CREATE TABLE day_plan (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  day     TEXT NOT NULL CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'),
  PRIMARY KEY (user_id, task_id)
) WITHOUT ROWID;
CREATE INDEX day_plan_task ON day_plan(task_id);
