# Daily Diary: one screen, one submit, no hours no Done

The specification, with the owner's answers: days lock on submit, and a lead approves a week at once. The rules in [PLAN.md](PLAN.md) still apply.

## The point

Each person writes their day once. That one record is the timesheet, the standup and the proof behind a finished task, and it follows one path: **write, submit, approve**.

Nothing is typed twice. Whatever UpDesk already knows is filled in.

## One screen: My day diary

UpTime's day screen becomes the diary. It is the only place a day is submitted.

**Entries.** Every row is a kind, hours and one required line, "What did you do?".

| Kind | Task | How it gets there |
|---|---|---|
| Task | Required | Picked, in progress and finished-today tasks are already listed; "+ Task" for others |
| Standup | None | "+ Standup" adds 15 minutes in one click |
| Meeting | None, project optional | "+ Meeting" |
| Other | None, project optional | "+ Other" |

**Standup, under the entries.**
- *Done* is written from the entries. Nobody types it.
- *Blockers* is one optional box.
- *Tomorrow* is a tap on your open tasks. It fills the same picks as My day.

**Two buttons.** Save keeps a draft. **Submit and lock day** locks it, with no approval needed first. A "How this works" link, here and beside Log time on a task, opens the UpDocs page titled "FAQ: Logging hours" when there is one.

## Meetings and standups with others

Whoever logs a standup or meeting says **how long** it was and ticks the **participants**.

- The minutes (MoM) have three parts: **Actionables**, **Key learnings** and **Participants**. Everyone in the meeting can fill them, also after their day is locked. If two people write at once, both texts are kept.
- Each participant gets a sign: on that day, on its chip in the week strip, in the Inbox and on the bell. **Add to my hours** puts it in their day; **Leave out** drops the sign. Nobody's hours are written for them.
- The length sets everyone's hours. A participant cannot type a different one. If whoever logged it corrects it, open days follow; submitted and approved days keep what they were locked with.
- A day with a meeting still waiting cannot be submitted.
- Any participant can add more people. Someone who has added it to their hours stays in it.
- Removing the last hours logged against a meeting removes the meeting.
- A meeting with nobody else and no minutes is an ordinary row.

Data: additive migration `0009_meetings.sql` (`meetings`, `meeting_people`, and `other_time.meeting_id`).

## Locking and approval

A day locks; a lead decides a week.

| Day | Who can change it |
|---|---|
| Draft | The person |
| Submitted (locked) | The person can reopen it until it is approved |
| Approved (locked) | Nobody. A lead can send it back |
| Sent back, with a note | The person fixes and submits again |

- Each person logs, submits and reopens **only their own** hours. Nobody writes for anyone else.
- A lead sees one row per person and week. **Approve** approves every submitted day in it. Days submitted afterwards show up as that week again.
- **Send back** returns the week's submitted and approved days with a note.
- A decision is refused if a day was submitted again after the lead opened the page.
- Who may approve whom is unchanged.
- There is no "submit week". The week view is a read-only summary.
- The time box on a task page and the finish screen write into the same day. There is one ledger.

## No hours, no Done

- A **main task** cannot become Done until it has at least one time entry, its own or on a subtask.
- **Subtasks tick freely.**
- No lead override. If the person who did the work is away, the task waits, or is archived if it was cancelled.

Finishing a main task with no hours opens one screen, from the tick, the status menu, the task page and board drag alike: hours, what you did, day, **Log and finish**. Both are saved together. Open subtasks are warned about on the same screen.

If the chosen day is submitted, the screen says so and offers to reopen it.

The check lives in the store, where every status change already passes.

| Case | What happens |
|---|---|
| New task created directly as Done | Refused for main tasks: add it, then finish it |
| Bulk change to Done | If any main task lacks hours, none change, and they are listed |
| Removing the only entry of a finished task | Refused: reopen the task first, or edit the entry |
| Undo of a reopen | Allowed, it restores an earlier finish |
| Repeating task | Each copy needs its own hours |
| Tasks already Done, and imports | Left alone |
| Claude connector | Cannot finish tasks, so it is not a way round |

## Reminder

A line on UpNext (My day, and the team view a lead lands on) when the last working day is not submitted, and from 5 pm when today is not. Weekends and approved leave are skipped, and so are days before the person joined.

## What a lead learns

A **Team** tab on UpTime, one day at a time:
- who has submitted, and who has nothing logged or is on leave;
- each person's hours, split into task work and meetings;
- all blockers in one place;
- main tasks that have gone past their expected hours;
- what each person picked for tomorrow.

Uplytics adds hours by project and the share of time spent in meetings, by week.

A member sees only their own diary.

## Data

One additive migration, `0007_diary.sql`. No table is rebuilt.

- `other_time`: standups, meetings and other work (person, day, kind, optional project, minutes, note).
- `diary_days`: one row per person and day (status, blockers, submitted and decided details).
- `all_time`: a view joining `time_entries` and `other_time`, so totals, export and analytics count both.

The old `timesheets` table stays, unused: no hours were ever logged, so there is nothing to move.

## Build order

1. The diary screen: entry kinds, required line, standup block, Submit and lock day, daily approval.
2. No hours, no Done, with the finish screen and every guard above.
3. Team tab, reminder, Uplytics additions.

All three go live together, so the rule never arrives without the easy way to satisfy it.

## How we know it works (check after two weeks)

- Working days submitted, per person: 80% or more.
- Submitted days approved within two working days: 90% or more.
- Main tasks in In Progress or In Review for over a week: not higher than before. A rise means people are avoiding the finish screen.

## Proof

- Tests for every lock state and every row of the finish table, on each route.
- Tests that a member never sees another person's diary.
- `gofmt`, `go vet`, `go test ./...` pass.

## Not doing

Timers, activity tracking, calendar sync, logging hours for someone else, rich text. A Claude `log_hours` tool can come later.
