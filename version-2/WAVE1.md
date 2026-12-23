# Wave 1: the team and the day

The specification for the first redesign wave (see [REDESIGN.md](REDESIGN.md)). The rules in [PLAN.md](PLAN.md) still apply: server-rendered Go templates, small vanilla JavaScript, no new dependencies, pages work without JavaScript, 100 MB limit, no real names or task data in the repository.

The live database already holds real data. Every schema change is additive, in a new migration `0002_*.sql`. Never edit `0001_init.sql`, never rebuild a table.

## 1. Team manager

- `users.is_manager INTEGER NOT NULL DEFAULT 0 CHECK (is_manager IN (0,1))`. The `role` column is unchanged.
- The role choice in UpTeam reads Member, Team manager, Admin. Choosing Admin clears `is_manager`.
- `User.IsLead()` is true for admins and team managers. `app.LeadPage` guards pages for leads.
- A lead sees every task (in `store.Visible`, so the web app and Claude agree), assigns tasks, uses the person filter and "Needs an owner", sees team analytics, and sees all hours on a task.
- A team manager approves or sends back the hours and leave of **members only**: never their own, never an admin's. The check is made inside the write transaction, not only in the page. They see the leave kind and reason of the requests they can decide.
- Admin only, as before: people and roles, projects, import and export (including the hours CSV), deleting tasks and documents, notices, app links.
- Admins behave exactly as before.
- The Claude consent page warns leads that their connection covers every task.

## 2. Editing from a list

- `POST /tasks/{id}/set` with `field` (`status`, `priority`, `due`, `assignee`, `today`), `value` and `next` (a local path only). It goes through the store, so the same visibility and validation rules apply.
- `assignee` replaces the owner with one person (empty means nobody). A task with several owners is shown as such and edited on its own page, so none are lost.
- After a change the page shows a short message with an **Undo** button that restores the previous value.
- `today` picks a task for the signed-in person's day, or removes it: table `day_plan(user_id, task_id, day)`, primary key `(user_id, task_id)`. A pick stays until the task is done or the person removes it.
- Enhancement: a form marked `data-quick` submits on change with `fetch` and swaps `<main>` with the returned page, keeping scroll position and focus. Without JavaScript the same form has a submit button and reloads.
- Task rows on UpTasks, and cards on UpBoard, let you change status, owner, due date and priority without opening the task, and tick it done.
- Leads get a person filter control on the task lists.

## 3. Home (`/`)

The menu name stays UpNext. A lead lands on **Team today**; a member lands on **My day**. A lead switches with `/?view=mine`. A member asking for the team view gets My day.

Both show, without pushing the work down: notices as short lines (title, date, link to read) and the app links as a slim strip near the top.

**Team today**
- **Needs you**: pending leave this lead may decide (person, dates, reason, who else is off then, Approve and Reject); submitted weeks this lead may decide (person, week, total, Approve, and a link to review or send back); open tasks with no owner (count, the first five with an owner picker).
- **People**: one row per active person: doing now (tasks in progress), open, late, due in the next 7 days, hours this week, away today or soon. A name or count opens that person's tasks. A last row counts unassigned tasks.
- **Late**: the ten most overdue open tasks across the team, with owner and inline date change.

**My day**
- A one-line "add a task for today" box. It uses the normal quick-add parsing; with no `@name` the task is assigned to you, and it is picked for today.
- Your open tasks in groups, each task once, first match wins: **Late**, **Today** (due today or picked), **This week** (next 7 days), **No date**, **Later**. Subtasks show their parent's title.
- Each row: tick done, Start (moves to In progress), pick or unpick for today, change date, open.
- Hours this week and who is away stay, compactly.

"All caught up" appears only when there is truly nothing: for a lead, nothing needs them and no task is late.

## 4. Subtasks

- After adding a subtask the cursor is back in the subtask box, with and without JavaScript swapping.
- Marking a task done while it has open subtasks asks first: finish anyway, or cancel. This holds for the tick, the status menu, the task page and board drag.

## 5. Look

Closer to theupliftco.com, using the existing tokens: gold primary buttons with ink text in both themes, a bolder ink header block, rounder cards (about 16px), bigger page headings and numbers. Text contrast stays at least 4.5:1. No custom cursor, scroll effects or marquees. Respect reduced motion.

## Proof

- Tests for every permission rule in section 1, including the refusals.
- A test that opens a `0001` database holding data with the new code and finds the data intact.
- `gofmt`, `go vet`, `go test ./...`, `go test -race ./...` and the `linux/amd64` build pass.
- The load test stays within 100 MB.
