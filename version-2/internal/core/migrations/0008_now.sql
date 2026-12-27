-- The task each person says they are on. "This week" needs no table of its own:
-- it is the picks in day_plan. Additive only: the live database holds data.
CREATE TABLE focus (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  task_id INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
  since   TEXT NOT NULL,
  stuck   TEXT NOT NULL DEFAULT '' -- why it is not moving, "" while it is
);
CREATE INDEX focus_task ON focus(task_id);
