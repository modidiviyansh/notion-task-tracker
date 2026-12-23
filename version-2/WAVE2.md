# Wave 2: speed and awareness

The second redesign wave (see [REDESIGN.md](REDESIGN.md)), built on top of [WAVE1.md](WAVE1.md). The rules in [PLAN.md](PLAN.md) still apply: server-rendered Go templates, small vanilla JavaScript, no new dependencies, every page works without JavaScript, 100 MB limit, no real names or task data in the repository. Schema changes are additive, in a new migration `0003_*.sql`.

## 1. Task side panel

- Clicking a task on UpTasks, UpBoard or home opens it in a panel beside the list. On a phone, and without JavaScript, it is the full page as today.
- The panel holds title, status, priority, owner, due date, description, subtasks, comments and time. Each field saves as it is changed, with Undo. Title and description are edited where they are read.
- Escape closes it. The address bar follows, so a task can be linked and Back works.

## 2. Capture

- Several lines pasted into the subtask box make one subtask each.
- UpAdd has date, owner and priority pickers beside the typed syntax, "Add another", and a confirmation that links to the new task.
- The full New task form reads the title the same way as UpAdd.

## 3. Date phrases

Today in these examples is Wednesday 23 December 2026. Times are never stored.

| Typed | Means |
|---|---|
| next week | Monday 28 Dec |
| this week, end of week, eow | Friday 25 Dec (the coming Friday) |
| end of month | 31 Dec |
| next month | 1 Jan 2027 |
| this weekend | Saturday 26 Dec |
| on the 30th, by the 30th | the next 30th |
| fri, mon, tue, thu as the last word | that weekday, as the full name does |
| eod | today |

- A time or part of day next to a date (`friday 5pm`, `tomorrow morning`, `at 3pm`) leaves the title along with the date.
- `urgent` or `asap` as the last word sets priority 1. Elsewhere it stays in the title.
- `for @name` leaves no dangling "for".
- `Cut budget by 1/2` is not read as 1 February.
- When unsure, keep the words in the title.

## 4. One-screen daily hours

- UpHours opens on today: the person's tasks that are picked for today, in progress, or already logged today, subtasks under their parents, each with an hours box and a note, and **one Save**.
- Another task can be added from a list of the person's own tasks only.
- Entries can be edited. Yesterday and earlier days are one click away. The week view and submitting stay.

## 5. Inbox and alerts

- A bell with an unread count, and `/inbox`.
- Events: a task is assigned to you; a comment on your task or one that mentions `@you`; leave asked (to those who can decide it) and decided; hours submitted, approved or sent back; a new notice. Nobody is told about their own action.
- Each item links to what it is about. Mark one or all as read.
- A person only ever sees their own items, and never the title of a task they can no longer see.
- Google Chat (only when the webhook is set) gets two things: a new leave request (name and dates, never the reason) and an urgent task being assigned (key, title, owner).

## 6. Fewer places, one search, phones

- Main menu: UpNext, UpTasks (List, Board and Calendar are views of it), UpDocs, UpHours, UpLeave, and for leads UpTeam (people for admins, approvals, Uplytics). UpNotices, UpLinks and UpConnect sit in a small second group, as does a member's own Uplytics.
- `Ctrl+K` / `Cmd+K` searches tasks, documents, app links and (for leads) people, usable by keyboard. It respects task visibility.
- On a phone: a bottom bar with Home, Tasks, Add, Hours, Menu. The menu has a close button.
- An "Install app" button where the browser offers it, and app shortcuts for "Add a task" and "Log hours".

## Proof

As in wave 1: tests for every permission rule, a migration test on a populated database, `gofmt`, `go vet`, `go test`, `go test -race`, the `linux/amd64` build and the 100 MB load test.
