# UpDesk: what is wrong, and how to fix it

23 December 2026. Draft for the owner. Nothing here is built yet.

Based on a hands-on walk through UpDesk as a first-time user (desktop and phone), a check of the code against the original requirements, and the public help pages of other task, time and leave apps.

## The shortcomings, worst first

1. **No team picture.** Home shows only your own urgent or late tasks. An admin sees "All caught up" while others have late work or a leave request waiting. No screen answers "who is doing what this week".
2. **No Team Manager.** Only Admin and Member exist, so the manager cannot see the team's work, assign it or approve anything.
3. **No daily flow.** There is nowhere to pick today's work. Undated tasks, and tasks due in two days, never reach home.
4. **Nobody is told anything.** Being assigned a task, getting a comment, asking for leave and being approved are all silent. New people get no invite.
5. **Every change is a form and a page reload.** Task rows cannot be edited, unsaved changes are lost without warning, and finishing a task on a phone means open, change, save.
6. **Subtasks are clumsy.** The cursor is lost after each one, and a parent can be closed while its subtasks are still open, with no warning or undo.
7. **Logging hours is a chore.** One long unsorted task list, one entry at a time, and entries cannot be edited.
8. **Capture relies on knowing the typing rules.** No date or person pickers. "Next week", "end of month" and "this weekend" are ignored.
9. **Too many places.** Eleven menu items for four people, with three of them overlapping. On a phone, app links sit below the first screen.
10. **Thin features.** A project is only a label. Docs are a plain text box. From Claude you can only list and add tasks. The look misses much of theupliftco.com.

## What other apps already solve

| Idea | Seen in | What it gives you |
|---|---|---|
| One row per person: open, late, unassigned | Todoist, ClickUp | The manager's whole team on one screen |
| Task opens in a side panel; fields save as you change them | Plane, Linear | No more open, edit, save, back |
| Walk through yesterday's leftovers, then pick today | Sunsama, TickTick | A realistic day for each person |
| End of day: hours prefilled, you confirm | Sunsama | Hour logging in one step |
| Paste a list, get one task per line | Todoist | Breaking down a job in seconds |
| One button moves all late tasks to a new date | Todoist | No permanent red pile |
| Inbox of "assigned to you, mentioned, review this" | Linear | Handoffs without chat messages |
| "Send back with a comment" as well as "Approve" | Asana | A real sign-off |
| See who else is off while approving leave | Timetastic | No clashing holidays |

**Not copying:** capacity planning, project status reports, idle tracking, AI that moves your dates on its own, and dense symbol commands.

## Proposed build order

Each wave goes live when it is ready.

**Wave 1: the team and the day**
- Team Manager role.
- "Team today" screen with a "Needs you" box (leave, hours, tasks with no owner).
- "My day": Late, Today, This week, No date; pick for today; tick to finish; undo.
- Change status, person, date and priority straight from the list.
- Fix the subtask cursor and warn before closing a parent.
- Closer theupliftco.com look: gold main buttons, ink header, rounder cards, bigger headings.

**Wave 2: speed and awareness**
- Side panel for tasks, with comments.
- Inbox in the app, and Google Chat for the important alerts.
- Paste-to-subtasks, date and person pickers, more date phrases.
- One-screen daily hours.
- Fewer menu items, one search (Ctrl+K), bottom bar on phones.

**Wave 3: depth**
- Project pages with progress.
- Easier docs.
- Claude can finish tasks, log hours and ask for leave.
- Leave calendar, repeating tasks.

## What stays as you decided

Same Go and SQLite app within 100 MB. Members see only their own work. Hours are approved, leave has no balances. Outside alerts go to Google Chat only (the webhook is not set yet).
