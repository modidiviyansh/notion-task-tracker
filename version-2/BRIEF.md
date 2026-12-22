# Task manager: build brief

What the current Notion + WASP system does, written so it can be rebuilt as one application.

## Purpose

An internal tool for a small team to capture work, give it an owner and a date, move it to done, and see what is slipping. Members work day to day; admins watch the overview.

## Core data

**Task**

| Field | Notes |
|---|---|
| Title | Required. Capture should need nothing else. |
| Status | Backlog, To Do, In Progress, In Review, Done, Archived |
| Priority | P1 Urgent, P2 High, P3 Medium, P4 Low |
| Assignees | One or more team members |
| Due date | The date promised. Do not overwrite it when work slips. |
| Completed at | Set automatically on Done, cleared on reopen |
| Parent task | Gives subtasks |
| Description | Template: Done looks like / Next step / Links |
| Carried over | True once a task has missed its date |
| Created at / by, updated at / by | Automatic |

**Member:** name, email, role (member or admin), chat identity.

Worked out, never typed: **Delivery** (No due date, On track, N days overdue, On time, N days late).

The old system had about 29 fields. Leave these out unless someone asks: category, team, complexity, estimated and actual hours, reviewer, "action required by", Eisenhower quadrant, end date.

## Screens

1. **Focus:** open tasks, most urgent first.
2. **My work:** my open tasks.
3. **Board:** drag between statuses.
4. **Calendar:** by due date.
5. **Slipping:** past due and not done.
6. **Needs an owner:** open and unassigned.
7. **Shipped:** done, newest first, with Delivery.
8. **Task detail:** fields, description, subtasks, comments.
9. **Admin overview:** counts for Slipping, Need an owner, Open, Shipped this week; open work by priority; workload per person; delivery record.

## Automations (times in IST)

| When | What |
|---|---|
| Daily 03:00 | Open tasks past due (not Done, Archived or Backlog) move to Backlog, are marked carried over, and a summary goes to Google Chat |
| Weekdays 09:00 | Alert in Google Chat listing open P1 tasks |
| Friday 17:00 | Weekly digest in Google Chat |

Consider flagging overdue tasks instead of moving them to Backlog: moving them loses where the work had got to.

## Ways to create a task

- **In the app:** title, priority, assignee, due date, notes.
- **Google Chat bot:** a message opens a form (title, priority, complexity, due date defaulting to two days ahead, notes) and creates the task.
- **AI breakdown (optional):** Gemini drafts subtasks from a task's title and notes; the user reviews them before they are created.

## Urgency ranking (optional)

The old score for open tasks, by days since creation:

| Priority | Score | Extra when overdue |
|---|---|---|
| P1 | 500 + 10 per day | +100 |
| P2 | 250 + 5 per day | +75 |
| P3 | 100 + 2 per day | +50 |
| P4 | 25 + 0.5 per day | +25 |

500 or more was Critical, 250 High, 100 Elevated, below that Stable. A simpler start: sort by priority, then due date.

## Access

Internal only. The team chose light security: sign in by email, limited to an allowed list. An emailed sign-in link costs little more and stops anyone who merely knows an address.

## Look

The Uplift Co (theupliftco.com): deep navy `#050a1f`, electric blue, yellow `#ffc531`; Bricolage Grotesque for text, Instrument Serif italic for accents, JetBrains Mono for small labels. Modern, fast, professional.

## Suggested first version

Tasks, members, sign-in, Focus, My work, Board, task detail, and automatic Completed at. Add automations, the chat bot, the admin overview and AI breakdown after the team is using it.

## Moving the data

Import the tasks from the Notion "Tasks" database, keeping title, status, priority, assignees, due date (first date of a range), completed at (old End Date if filled, otherwise Completed At), parent task and description. Older completion dates are unreliable: several tasks were closed in bulk on the same day.

## What made the old one complex

Logic was spread over Notion formulas, a Python command-line tool, GitHub Actions, Google Apps Script and a separate static website. Build one app with one database, one backend and one scheduler.
