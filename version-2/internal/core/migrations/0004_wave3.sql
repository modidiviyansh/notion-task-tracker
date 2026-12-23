-- Wave 3: repeating tasks, project metadata and task templates. Additive only:
-- the live database already holds data.

ALTER TABLE tasks ADD COLUMN repeat TEXT NOT NULL DEFAULT '' CHECK (repeat IN ('', 'daily', 'weekdays', 'weekly', 'monthly'));
ALTER TABLE tasks ADD COLUMN repeat_next INTEGER REFERENCES tasks(id) ON DELETE SET NULL;
CREATE INDEX tasks_repeat_next ON tasks(repeat_next);
-- The day of the month a monthly repeat aims for, so that a short month does not
-- move it for good. 0 means take it from the due date.
ALTER TABLE tasks ADD COLUMN repeat_anchor INTEGER NOT NULL DEFAULT 0 CHECK (repeat_anchor BETWEEN 0 AND 31);
-- 1 on a copy a repeat made and nobody has changed since.
ALTER TABLE tasks ADD COLUMN fresh INTEGER NOT NULL DEFAULT 0 CHECK (fresh IN (0,1));

ALTER TABLE projects ADD COLUMN description TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN target_date TEXT CHECK (target_date IS NULL OR target_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]');

CREATE TABLE task_templates (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE COLLATE NOCASE CHECK (trim(name) <> ''),
  title      TEXT NOT NULL CHECK (trim(title) <> '' AND length(title) <= 1000),
  body       TEXT NOT NULL DEFAULT '',
  priority   INTEGER NOT NULL DEFAULT 0 CHECK (priority BETWEEN 0 AND 4),
  project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  subtasks   TEXT NOT NULL DEFAULT '',
  created_by INTEGER NOT NULL REFERENCES users(id),
  created_at TEXT NOT NULL
);
