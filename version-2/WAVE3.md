# UpDesk wave 3

The owner picked seven improvements. The work is split so that nothing on screen
is built before the owner has chosen the new design.

| Pick | What |
|---|---|
| 1 | A calm task list: one line per task, click a value to change it, groups, 3 tabs, multi-select |
| 2 | New look, 5-item menu, no banners on working pages, a real phone layout |
| 3 | Home shows your day first |
| 4 | One box adds a task with subtasks, project and notes |
| 6 | Project pages with progress, tasks and docs |
| 8 | Repeating tasks and task templates |
| 10 | A morning summary in Google Chat |

## Part A: behind the screens (no templates, CSS or JS)

Rules that do not change: Go + SQLite, no new dependencies, 100 MB, members see
only what `internal/store` visibility allows, anything else is "not found".
Migrations are additive only, because the live database holds data.

### Migration `internal/core/migrations/0004_wave3.sql`

- `tasks.repeat`: `''`, `daily`, `weekdays`, `weekly` or `monthly`. Default `''`.
- `tasks.repeat_next`: the id of the copy this task created when it was done, or NULL.
- `projects.description` (default `''`) and `projects.target_date` (NULL or `YYYY-MM-DD`).
- `task_templates`: name (unique, not blank), title, body, priority, project,
  the subtask titles (one per line), created_by, created_at.

### Repeating tasks (pick 8)

- Setting a repeat is part of the task patch, on top-level tasks only.
- When a repeating task becomes `done`, the next one is created in the same
  transaction: same title, body, project, priority and assignees, with its
  subtasks reset to `todo`. It carries the repeat; the finished one loses it, so
  it can never fire twice.
- The next due date is counted from the old due date (from today if it had
  none) and is always after today. `weekdays` skips Saturday and Sunday.
  `monthly` keeps the day of the month and clamps to the month's last day.
- Reopening the finished task deletes the copy and gives the repeat back, but
  only while the copy is untouched: not edited, no comments, no hours, not done.
- Archiving does not create a copy.

### Templates (pick 8)

- Admins and team managers make and delete templates, because a template is
  visible to everyone. Everyone can list them and create a task from one.
- "Save as template" takes a task's title, body, priority, project and subtask
  titles. Never comments, hours, dates or people.

### Store work for the new screens

- **Create a tree** (pick 4): a task and its subtasks in one transaction, all or
  nothing, with the same checks and alerts as today's create.
- **Bulk change** (pick 1): owner, due date, status, priority or project for up
  to 100 task ids in one transaction. Every task passes the same permission
  checks as a single change; if one fails, none change. It returns what is
  needed to undo. One Chat alert batch, not one per task.
- **Grouping** (pick 1): a pure function that groups tasks into Late, Today,
  Next 7 days, Later and No date, keeping their order.
- **Project summary** (pick 6): for one person, that project's visible tasks,
  counts by status, logged minutes on them, and docs that mention them.

### Morning summary (pick 10)

- Replaces the 9:00 weekday "urgent" alert: one Google Chat message with late
  tasks, tasks due today, tasks with no owner and who is away today.
- Names only for who is away: never the kind of leave or the reason.
- Nothing to say means no message. Same escaping and length limits as the other
  alerts. The Friday digest and the backup job stay as they are.

## Part B: the screens (after the design is chosen)

Picks 1, 2, 3, 4, 6 and the screen parts of 8. The design is the source of truth.
