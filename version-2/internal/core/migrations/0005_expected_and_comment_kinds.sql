-- Expected effort on a task, and a type on each comment. Additive only: the live
-- database already holds data.

-- 0 means none was given.
ALTER TABLE tasks ADD COLUMN expected_minutes INTEGER NOT NULL DEFAULT 0 CHECK (expected_minutes BETWEEN 0 AND 600000);

ALTER TABLE comments ADD COLUMN kind TEXT NOT NULL DEFAULT 'update' CHECK (kind IN ('update','blocker','link','client','feedback','notice'));
