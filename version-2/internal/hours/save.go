package hours

// The diary's one form: add a row, remove a row, save the day or submit it.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

// saveDay handles every button of the diary.
func (h *handler) saveDay(w http.ResponseWriter, r *http.Request, u *core.User) {
	day, ok := parseDay(strings.TrimSpace(r.PostFormValue("day")))
	if !ok {
		h.done(w, r, u, "/hours", "", store.InputError("Choose a day."))
		return
	}
	dayStr, f := core.Day(day), r.PostForm
	switch {
	case dayStr > h.app.Today():
		h.done(w, r, u, dayURL(dayStr), "", store.InputError("That day has not happened yet."))
	case f.Get("remove") != "":
		h.remove(w, r, u, dayStr, f)
	case f.Get("join") != "" || f.Get("skip") != "":
		h.answer(w, r, u, dayStr, f)
	case f.Get("add") != "":
		h.addRow(w, r, u, dayStr, f)
	default:
		h.save(w, r, u, dayStr, f, f.Get("do") == "submit")
	}
}

// refuse shows the form again, still filled in, with what is wrong. A locked day
// has no form, so the message goes back with the reader.
func (h *handler) refuse(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, f url.Values, err error) {
	var no store.InputError
	if !errors.As(err, &no) {
		h.done(w, r, u, dayURL(dayStr), "", err)
		return
	}
	status, serr := store.DayStatus(r.Context(), h.app.RDB, u.ID, dayStr)
	switch {
	case serr != nil:
		h.app.ServerError(w, r, serr)
	case store.DayLocked(status):
		h.done(w, r, u, dayURL(dayStr), "", err)
	default:
		h.renderDay(w, r, u, dayStr, dayData{Error: string(no)}, f, http.StatusBadRequest)
	}
}

// addRow shows the form again with one more row. Nothing is saved.
func (h *handler) addRow(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, f url.Values) {
	ctx := r.Context()
	if err := store.OpenDay(ctx, h.app.RDB, u.ID, dayStr); err != nil {
		h.done(w, r, u, dayURL(dayStr), "", err)
		return
	}
	var d dayData
	switch kind := f.Get("add"); {
	case otherKind(kind):
		var last int64
		for _, key := range f["row"] {
			if k, n, ok := splitKey(key); ok && k == 'n' {
				last = max(last, n)
			}
		}
		d.Focus = "n" + strconv.FormatInt(last+1, 10)
		f.Add("row", d.Focus)
		f.Set("kind_"+d.Focus, kind)
		if kind == "standup" { // one click: nothing else to type
			f.Set("hours_"+d.Focus, "0:15")
			f.Set("note_"+d.Focus, "Daily standup")
		}
	case kind == "task":
		task := id(f.Get("add_task"))
		if task == 0 {
			h.renderDay(w, r, u, dayStr, dayData{Error: "Choose a task to add."}, f, http.StatusBadRequest)
			return
		}
		if ok, err := store.CanSee(ctx, h.app.RDB, u, task); err != nil {
			h.app.ServerError(w, r, err)
			return
		} else if !ok {
			h.app.NotFound(w, r, u)
			return
		}
		rows, err := h.savedRows(ctx, u, dayStr)
		if err != nil {
			h.app.ServerError(w, r, err)
			return
		}
		key := "s" + strconv.FormatInt(task, 10)
		if slices.Contains(f["row"], key) || slices.ContainsFunc(rows, func(r dayRow) bool { return r.TaskID == task }) {
			d.Notice = core.Key(task) + " is already listed."
		} else {
			f.Add("row", key)
			d.Focus = key
		}
		f.Del("add_task")
	default:
		h.app.NotFound(w, r, u)
		return
	}
	h.renderDay(w, r, u, dayStr, d, f, http.StatusOK)
}

// without drops a row from the form.
func without(f url.Values, key string) {
	f["row"] = slices.DeleteFunc(f["row"], func(k string) bool { return k == key })
}

// remove takes a row out: at once if it was saved, and the rest of the form
// stays as typed.
func (h *handler) remove(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, f url.Values) {
	ctx := r.Context()
	key := f.Get("remove")
	kind, n, ok := splitKey(key)
	if !ok {
		h.app.NotFound(w, r, u)
		return
	}
	without(f, key)
	if kind == 's' || kind == 'n' {
		if err := store.OpenDay(ctx, h.app.RDB, u.ID, dayStr); err != nil {
			h.done(w, r, u, dayURL(dayStr), "", err)
			return
		}
		h.renderDay(w, r, u, dayStr, dayData{}, f, http.StatusOK)
		return
	}
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.OpenDay(ctx, tx, u.ID, dayStr); err != nil {
			return err
		}
		if kind == 'o' {
			found, err := dropRow(ctx, tx, u, n, dayStr)
			if err == nil && !found {
				return errNotFound
			}
			return err
		}
		var task int64
		err := tx.QueryRowContext(ctx, `DELETE FROM time_entries WHERE id = ? AND user_id = ? AND day = ? RETURNING task_id`,
			n, u.ID, dayStr).Scan(&task)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		return stillProven(ctx, tx, u, task)
	})
	switch {
	case err != nil:
		h.refuse(w, r, u, dayStr, f, err)
	case unsaved(f):
		h.renderDay(w, r, u, dayStr, dayData{Notice: "Entry removed. The rest is not saved yet."}, f, http.StatusOK)
	default:
		h.done(w, r, u, dayURL(dayStr), "Entry removed.", nil)
	}
}

// stillProven is store.StillProven, without naming a task u can no longer see.
func stillProven(ctx context.Context, tx *sql.Tx, u *core.User, task int64) error {
	err := store.StillProven(ctx, tx, task)
	var no store.InputError
	if errors.As(err, &no) {
		ok, serr := store.CanSee(ctx, tx, u, task)
		if serr != nil {
			return serr
		}
		if !ok {
			return store.InputError("That is the only time on a finished task, so it stays.")
		}
	}
	return err
}

// named says which row a message is about.
func named(label string, err error) error {
	var no store.InputError
	if errors.As(err, &no) {
		return store.InputError(label + ": " + string(no))
	}
	return err
}

// line checks the hours and note of a row that is being written.
func line(hours, note string) (int, string, error) {
	note, err := store.CheckNote(note)
	if err != nil {
		return 0, "", err
	}
	minutes, ok := dates.ParseHours(hours)
	if !ok {
		return 0, "", badHours
	}
	return minutes, note, nil
}

// diaryWrite is one save of one person's day.
type diaryWrite struct {
	ctx     context.Context
	tx      *sql.Tx
	u       *core.User
	day     string
	f       url.Values
	stamp   string
	removed []int64 // tasks that lost an entry
	merged  bool    // someone else had written minutes meanwhile
}

// save writes the whole form in one transaction, and with submit locks the day.
func (h *handler) save(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, f url.Values, submit bool) {
	ctx := r.Context()
	var total int
	var merged bool
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.OpenDay(ctx, tx, u.ID, dayStr); err != nil {
			return err
		}
		s := &diaryWrite{ctx: ctx, tx: tx, u: u, day: dayStr, f: f, stamp: core.Stamp(h.app.Now())}
		seen := map[string]bool{}
		for _, key := range f["row"] {
			if seen[key] {
				continue
			}
			seen[key] = true
			kind, n, ok := splitKey(key)
			if !ok {
				return errNotFound
			}
			var err error
			switch kind {
			case 't':
				err = s.entry(key, n)
			case 'o':
				err = s.other(key, n)
			case 's':
				err = s.newTask(key, n)
			case 'n':
				err = s.newOther(key)
			}
			if err != nil {
				return err
			}
		}
		var rows int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(minutes),0) FROM all_time WHERE user_id = ? AND day = ?`,
			u.ID, dayStr).Scan(&rows, &total); err != nil {
			return err
		}
		if total > store.MaxDayMinutes {
			return store.InputError("A day holds 24 hours. Those entries total " + core.FormatMinutes(total) + ".")
		}
		// Checked last: an entry cleared and another written in one save is fine.
		for _, task := range s.removed {
			if err := stillProven(ctx, tx, u, task); err != nil {
				return err
			}
		}
		if err := s.blockers(); err != nil {
			return err
		}
		if err := s.picks(h.app.Today()); err != nil {
			return err
		}
		merged = s.merged
		if !submit {
			return nil
		}
		// A meeting u was tagged in is added or passed over before the day locks.
		waiting, err := h.app.MeetingWaiting(ctx, tx, u.ID, dayStr)
		if err != nil {
			return err
		}
		if waiting {
			return store.InputError("You were added to a meeting on this day. Add it to your hours or leave it out, then submit.")
		}
		if rows == 0 {
			return store.InputError("Log something before you submit the day.")
		}
		return h.lockDay(s)
	})
	if err != nil {
		h.refuse(w, r, u, dayStr, f, err)
		return
	}
	msg := "Saved."
	if total > 0 {
		msg = "Saved. " + core.FormatMinutes(total) + " logged."
	}
	if submit {
		msg = "Submitted " + core.FormatMinutes(total) + ". The day is locked while it waits for approval."
	}
	if merged {
		msg += " " + mergedNotice
	}
	h.done(w, r, u, dayURL(dayStr), msg, nil)
}

// lockDay submits the day and tells whoever may decide it, once for the week
// until they have read it.
func (h *handler) lockDay(s *diaryWrite) error {
	day, _ := core.ParseDay(s.day)
	start := monday(day)
	week, end := core.Day(start), core.Day(start.AddDate(0, 0, 6))
	// Each submission is later than any before it in the week, so that a
	// decision made on an older page is seen to be old.
	var last string
	if err := s.tx.QueryRowContext(s.ctx, `SELECT COALESCE(max(submitted_at),'') FROM diary_days
		WHERE user_id = ? AND day BETWEEN ? AND ?`, s.u.ID, week, end).Scan(&last); err != nil {
		return err
	}
	stamp := s.stamp
	if t, err := time.Parse(time.RFC3339, last); err == nil && last >= stamp {
		stamp = core.Stamp(t.Add(time.Second))
	}
	if _, err := s.tx.ExecContext(s.ctx, `INSERT INTO diary_days (user_id, day, status, submitted_at)
		VALUES (?,?,'submitted',?)
		ON CONFLICT (user_id, day) DO UPDATE SET status = 'submitted', note = '',
			submitted_at = excluded.submitted_at, decided_by = NULL, decided_at = NULL`,
		s.u.ID, s.day, stamp); err != nil {
		return err
	}
	if err := h.app.NotifyDeciders(s.ctx, s.tx, s.u.ID, core.InboxItem{
		Kind: "hours_submitted", WeekStart: week, WeekUser: s.u.ID,
	}); err != nil {
		return err
	}
	_, err := s.tx.ExecContext(s.ctx, `DELETE FROM inbox
		WHERE kind = 'hours_submitted' AND week_user = ?1 AND week_start = ?2 AND read_at IS NULL
			AND id NOT IN (SELECT min(id) FROM inbox
				WHERE kind = 'hours_submitted' AND week_user = ?1 AND week_start = ?2 AND read_at IS NULL
				GROUP BY user_id)`, s.u.ID, week)
	return err
}

// entry edits or clears a saved entry on a task.
func (s *diaryWrite) entry(key string, n int64) error {
	if !touched(s.f, key) {
		return nil
	}
	var task int64
	var minutes int
	var note string
	err := s.tx.QueryRowContext(s.ctx, `SELECT task_id, minutes, note FROM time_entries WHERE id = ? AND user_id = ? AND day = ?`,
		n, s.u.ID, s.day).Scan(&task, &minutes, &note)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	visible, err := store.CanSee(s.ctx, s.tx, s.u, task)
	if err != nil {
		return err
	}
	if was, ok := dates.ParseHours(s.f.Get("was_hours_" + key)); !ok || was != minutes || s.f.Get("was_note_"+key) != note {
		if !visible {
			return errNotFound
		}
		return store.InputError("Your hours for " + core.Key(task) + " changed since you opened this page. Reload to see the latest.")
	}
	hours := strings.TrimSpace(s.f.Get("hours_" + key))
	if hours == "" {
		s.removed = append(s.removed, task)
		_, err := s.tx.ExecContext(s.ctx, `DELETE FROM time_entries WHERE id = ? AND user_id = ?`, n, s.u.ID)
		return err
	}
	if !visible {
		return errNotFound
	}
	minutes, note, err = line(hours, s.f.Get("note_"+key))
	if err != nil {
		return named(core.Key(task), err)
	}
	_, err = s.tx.ExecContext(s.ctx, `UPDATE time_entries SET minutes = ?, note = ? WHERE id = ? AND user_id = ?`,
		minutes, note, n, s.u.ID)
	return err
}

// project checks the project a meeting or other row names. keep, the one it
// already has, may have been archived since.
func (s *diaryWrite) project(kind, key string, keep int64) (any, error) {
	project := id(s.f.Get("project_" + key))
	if project == 0 || kind == "standup" {
		return nil, nil
	}
	if project == keep {
		return project, nil
	}
	var one int
	err := s.tx.QueryRowContext(s.ctx, `SELECT 1 FROM projects WHERE id = ? AND archived = 0`, project).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.InputError("Choose a project from the list.")
	}
	return project, err
}

// other edits or clears a saved standup, meeting or other row.
func (s *diaryWrite) other(key string, n int64) error {
	if !touched(s.f, key) && !meetingTouched(s.f, key) {
		return nil
	}
	var kind, note string
	var minutes int
	var project int64
	err := s.tx.QueryRowContext(s.ctx, `SELECT kind, minutes, note, COALESCE(project_id,0) FROM other_time
		WHERE id = ? AND user_id = ? AND day = ?`, n, s.u.ID, s.day).Scan(&kind, &minutes, &note, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	if was, ok := dates.ParseHours(s.f.Get("was_hours_" + key)); !ok || was != minutes ||
		s.f.Get("was_note_"+key) != note || id(s.f.Get("was_project_"+key)) != project {
		return store.InputError("Your " + strings.ToLower(kindLabel(kind)) + " time changed since you opened this page. Reload to see the latest.")
	}
	hours := strings.TrimSpace(s.f.Get("hours_" + key))
	if hours == "" {
		_, err := dropRow(s.ctx, s.tx, s.u, n, s.day)
		return err
	}
	minutes, note, err = line(hours, s.f.Get("note_"+key))
	if err != nil {
		return named(kindLabel(kind), err)
	}
	chosen, err := s.project(kind, key, project)
	if err != nil {
		return named(kindLabel(kind), err)
	}
	// On someone else's meeting the hours are its length, whatever was sent.
	if length, err := s.length(n); err != nil {
		return err
	} else if length > 0 {
		minutes = length
	}
	if _, err = s.tx.ExecContext(s.ctx, `UPDATE other_time SET minutes = ?, note = ?, project_id = ? WHERE id = ? AND user_id = ?`,
		minutes, note, chosen, n, s.u.ID); err != nil {
		return err
	}
	return s.meeting(n, key, kind, minutes, note, chosen)
}

// newTask writes the first entry of the day on a task. A row left blank is
// nothing.
func (s *diaryWrite) newTask(key string, task int64) error {
	hours, note := strings.TrimSpace(s.f.Get("hours_"+key)), strings.TrimSpace(s.f.Get("note_"+key))
	if hours == "" && note == "" {
		return nil
	}
	visible, err := store.CanSee(s.ctx, s.tx, s.u, task)
	if err != nil {
		return err
	}
	if !visible {
		return errNotFound
	}
	if hours == "" {
		return store.InputError("Enter hours for " + core.Key(task) + ", or clear the note.")
	}
	minutes, note, err := line(hours, note)
	if err != nil {
		return named(core.Key(task), err)
	}
	var existing int
	if err := s.tx.QueryRowContext(s.ctx, `SELECT count(*) FROM time_entries WHERE user_id = ? AND task_id = ? AND day = ?`,
		s.u.ID, task, s.day).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return store.InputError("Hours for " + core.Key(task) + " were already logged on that day. Reload to edit them.")
	}
	_, err = s.tx.ExecContext(s.ctx, `INSERT INTO time_entries (user_id, task_id, day, minutes, note, created_at)
		VALUES (?,?,?,?,?,?)`, s.u.ID, task, s.day, minutes, note, s.stamp)
	return err
}

// newOther writes a standup, meeting or other row added on the page.
func (s *diaryWrite) newOther(key string) error {
	kind := s.f.Get("kind_" + key)
	hours, note := strings.TrimSpace(s.f.Get("hours_"+key)), strings.TrimSpace(s.f.Get("note_"+key))
	if !otherKind(kind) {
		return errNotFound
	}
	if hours == "" && note == "" {
		if cleanBlock(s.f.Get("act_"+key)+s.f.Get("learn_"+key)) != "" || len(tagged(s.f, "with_"+key)) > 0 {
			return store.InputError("Say how long the " + strings.ToLower(kindLabel(kind)) + " was and what it was about, so its hours can be logged.")
		}
		return nil
	}
	minutes, note, err := line(hours, note)
	if err != nil {
		return named(kindLabel(kind), err)
	}
	project, err := s.project(kind, key, 0)
	if err != nil {
		return named(kindLabel(kind), err)
	}
	res, err := s.tx.ExecContext(s.ctx, `INSERT INTO other_time (user_id, day, kind, project_id, minutes, note, created_at)
		VALUES (?,?,?,?,?,?,?)`, s.u.ID, s.day, kind, project, minutes, note, s.stamp)
	if err != nil {
		return err
	}
	row, err := res.LastInsertId()
	if err != nil {
		return err
	}
	return s.meeting(row, key, kind, minutes, note, project)
}

// blockers saves the box, if it was changed.
func (s *diaryWrite) blockers() error {
	text := cleanBlock(s.f.Get("blockers"))
	if !s.f.Has("blockers") || text == cleanBlock(s.f.Get("was_blockers")) {
		return nil
	}
	if len([]rune(text)) > store.MaxNote {
		return store.InputError("Keep the blockers to 500 characters.")
	}
	_, err := s.tx.ExecContext(s.ctx, `INSERT INTO diary_days (user_id, day, blockers) VALUES (?,?,?)
		ON CONFLICT (user_id, day) DO UPDATE SET blockers = excluded.blockers`, s.u.ID, s.day, text)
	return err
}

// picks applies the ticks that changed under "Tomorrow" to My day's picks.
func (s *diaryWrite) picks(today string) error {
	on, was := s.f["pick"], s.f["was_pick"]
	for _, raw := range on {
		if slices.Contains(was, raw) {
			continue
		}
		visible, err := store.CanSee(s.ctx, s.tx, s.u, id(raw))
		if err != nil {
			return err
		}
		if !visible {
			return errNotFound
		}
		if _, err := s.tx.ExecContext(s.ctx, `INSERT INTO day_plan (user_id, task_id, day) VALUES (?,?,?)
			ON CONFLICT (user_id, task_id) DO NOTHING`, s.u.ID, id(raw), today); err != nil {
			return err
		}
	}
	for _, raw := range was {
		if slices.Contains(on, raw) {
			continue
		}
		if _, err := s.tx.ExecContext(s.ctx, `DELETE FROM day_plan WHERE user_id = ? AND task_id = ?`, s.u.ID, id(raw)); err != nil {
			return err
		}
	}
	return nil
}
