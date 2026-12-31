package hours

// Standups and meetings with other people in them. Whoever logs one says how long
// it was and who took part; each of them gets a sign on that day and adds it to
// their own hours, for that length. They share one set of minutes: actionables,
// key learnings and participants.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

// maxMoM is the longest either part of a meeting's minutes can be.
const maxMoM = 4000

// person is someone who can be, or was, in a meeting.
type person struct {
	ID        int64
	Name      string
	On, Added bool // tagged in this meeting; has put it in their hours
}

// shared reports whether a kind of time can have other people in it.
func shared(kind string) bool { return kind == "standup" || kind == "meeting" }

// mergeMinutes puts together what was typed and what is saved now. was is what
// the person started from. Nothing that either of them wrote is dropped.
func mergeMinutes(was, mine, now string) (text string, both bool) {
	switch {
	case mine == was || mine == now:
		return now, false
	case now == was:
		return mine, false
	}
	added := strings.TrimSpace(strings.TrimPrefix(mine, was))
	return strings.TrimSpace(now + "\n" + added), true
}

// tagged reads the people ticked under key, as a sorted set.
func tagged(f url.Values, name string) []int64 {
	var out []int64
	for _, raw := range f[name] {
		if n := id(raw); n > 0 && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// meetingTouched reports whether a saved row's minutes of the meeting, its
// participants included, were changed.
func meetingTouched(f url.Values, key string) bool {
	s := "_" + key
	if f.Has("people"+s) && !slices.Equal(tagged(f, "with"+s), tagged(f, "was_with"+s)) {
		return true
	}
	for _, part := range []string{"act", "learn"} {
		if f.Has(part+s) && cleanBlock(f.Get(part+s)) != cleanBlock(f.Get("was_"+part+s)) {
			return true
		}
	}
	return false
}

// writeMoM puts one form's changes into a meeting's minutes. The form's fields
// end in s. both reports that someone else had written meanwhile.
func writeMoM(ctx context.Context, tx *sql.Tx, u *core.User, meeting int64, f url.Values, s string) (both bool, err error) {
	var act, learn string
	var creator int64
	if err := tx.QueryRowContext(ctx, `SELECT actionables, learnings, created_by FROM meetings WHERE id = ?`,
		meeting).Scan(&act, &learn, &creator); err != nil {
		return false, err
	}
	for _, part := range []struct{ field, name, now, update string }{
		{"act", "actionables", act, `UPDATE meetings SET actionables = ? WHERE id = ?`},
		{"learn", "key learnings", learn, `UPDATE meetings SET learnings = ? WHERE id = ?`},
	} {
		if !f.Has(part.field + s) {
			continue
		}
		text, merged := mergeMinutes(cleanBlock(f.Get("was_"+part.field+s)), cleanBlock(f.Get(part.field+s)), part.now)
		if text == part.now {
			continue
		}
		if len([]rune(text)) > maxMoM {
			return false, store.InputError("Keep the " + part.name + " to 4,000 characters. If someone else was writing too, copy yours, reload and shorten them.")
		}
		if _, err := tx.ExecContext(ctx, part.update, text, meeting); err != nil {
			return false, err
		}
		both = both || merged
	}
	if !f.Has("people" + s) {
		return both, nil
	}
	// Only what this person ticked or unticked is applied, so that two people
	// choosing at once do not undo each other.
	was, now := tagged(f, "was_with"+s), tagged(f, "with"+s)
	for _, n := range now {
		if slices.Contains(was, n) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO meeting_people (meeting_id, user_id)
			SELECT ?, id FROM users WHERE id = ? AND active = 1`, meeting, n); err != nil {
			return false, err
		}
	}
	for _, n := range was {
		if slices.Contains(now, n) || n == u.ID || n == creator {
			continue
		}
		// Someone who has added it to their hours stays in it.
		if _, err := tx.ExecContext(ctx, `DELETE FROM meeting_people WHERE meeting_id = ?1 AND user_id = ?2
			AND NOT EXISTS (SELECT 1 FROM other_time WHERE meeting_id = ?1 AND user_id = ?2)`, meeting, n); err != nil {
			return false, err
		}
	}
	return both, nil
}

// meeting keeps the shared record of the row just written to other_time. A row
// nobody else is in, with no minutes, has none.
func (s *diaryWrite) meeting(row int64, key, kind string, minutes int, title string, project any) error {
	if !shared(kind) {
		return nil
	}
	var id, creator int64
	var length int
	err := s.tx.QueryRowContext(s.ctx, `SELECT m.id, m.created_by, m.minutes FROM other_time o
		JOIN meetings m ON m.id = o.meeting_id WHERE o.id = ?`, row).Scan(&id, &creator, &length)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if id == 0 {
		others := slices.DeleteFunc(tagged(s.f, "with_"+key), func(n int64) bool { return n == s.u.ID })
		if len(others) == 0 && cleanBlock(s.f.Get("act_"+key)+s.f.Get("learn_"+key)) == "" {
			return nil
		}
		res, err := s.tx.ExecContext(s.ctx, `INSERT INTO meetings
			(kind, day, minutes, title, project_id, created_by, created_at) VALUES (?,?,?,?,?,?,?)`,
			kind, s.day, minutes, title, project, s.u.ID, s.stamp)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		creator, length = s.u.ID, minutes
		if _, err := s.tx.ExecContext(s.ctx, `UPDATE other_time SET meeting_id = ? WHERE id = ?`, id, row); err != nil {
			return err
		}
		if _, err := s.tx.ExecContext(s.ctx, `INSERT INTO meeting_people (meeting_id, user_id) VALUES (?,?)`, id, s.u.ID); err != nil {
			return err
		}
	}
	both, err := writeMoM(s.ctx, s.tx, s.u, id, s.f, "_"+key)
	if err != nil {
		return err
	}
	s.merged = s.merged || both

	// Only whoever logged it says what it was and how long.
	if creator != s.u.ID {
		return nil
	}
	if _, err := s.tx.ExecContext(s.ctx, `UPDATE meetings SET minutes = ?, title = ?, project_id = ? WHERE id = ?`,
		minutes, title, project, id); err != nil {
		return err
	}
	if minutes == length {
		return nil
	}
	// A corrected length reaches everyone's open days. A submitted or approved
	// day is locked and keeps what it was locked with.
	_, err = s.tx.ExecContext(s.ctx, `UPDATE other_time SET minutes = ?1 WHERE meeting_id = ?2 AND user_id <> ?3
		AND NOT EXISTS (SELECT 1 FROM diary_days d WHERE d.user_id = other_time.user_id AND d.day = other_time.day
			AND d.status IN ('submitted','approved'))
		AND (SELECT sum(a.minutes) FROM all_time a WHERE a.user_id = other_time.user_id AND a.day = other_time.day)
			- other_time.minutes + ?1 <= ?4`, minutes, id, s.u.ID, store.MaxDayMinutes)
	return err
}

// length is the length of the meeting a saved row belongs to, if someone else
// logged it: their hours come from it. Otherwise 0.
func (s *diaryWrite) length(row int64) (minutes int, err error) {
	err = s.tx.QueryRowContext(s.ctx, `SELECT m.minutes FROM other_time o JOIN meetings m ON m.id = o.meeting_id
		WHERE o.id = ? AND m.created_by <> ?`, row, s.u.ID).Scan(&minutes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return minutes, err
}

// dropRow deletes one of u's standup, meeting or other rows. A meeting nobody
// has in their hours any more is gone, and its logger is not asked to add it back.
func dropRow(ctx context.Context, tx *sql.Tx, u *core.User, row int64, day string) (found bool, err error) {
	var meeting sql.NullInt64
	err = tx.QueryRowContext(ctx, `DELETE FROM other_time WHERE id = ? AND user_id = ? AND day = ? RETURNING meeting_id`,
		row, u.ID, day).Scan(&meeting)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !meeting.Valid {
		return err == nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE meeting_people SET skipped = 1 WHERE meeting_id = ?1 AND user_id = ?2
		AND EXISTS (SELECT 1 FROM meetings WHERE id = ?1 AND created_by = ?2)`, meeting.Int64, u.ID); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM meetings WHERE id = ?1
		AND NOT EXISTS (SELECT 1 FROM other_time WHERE meeting_id = ?1)`, meeting.Int64)
	return err == nil, err
}

// answer is the sign's two buttons: "join" adds a meeting u was tagged in to
// their hours, "skip" passes over it. The rest of the form stays as typed.
func (h *handler) answer(w http.ResponseWriter, r *http.Request, u *core.User, dayStr string, f url.Values) {
	ctx := r.Context()
	join := f.Get("join") != ""
	meeting := id(f.Get("join") + f.Get("skip"))
	var msg string
	err := h.app.Tx(ctx, func(tx *sql.Tx) error {
		var kind, title string
		var minutes int
		var project sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT m.kind, m.title, m.minutes, m.project_id FROM meetings m
			JOIN meeting_people mp ON mp.meeting_id = m.id AND mp.user_id = ?
			WHERE m.id = ? AND m.day = ?`, u.ID, meeting, dayStr).Scan(&kind, &title, &minutes, &project)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if !join {
			msg = "Left out of your hours."
			_, err := tx.ExecContext(ctx, `UPDATE meeting_people SET skipped = 1 WHERE meeting_id = ? AND user_id = ?`, meeting, u.ID)
			return err
		}
		if err := store.OpenDay(ctx, tx, u.ID, dayStr); err != nil {
			return err
		}
		msg = "Added " + core.FormatMinutes(minutes) + " to your hours."
		var mine, total int
		if err := tx.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM other_time WHERE meeting_id = ? AND user_id = ?),
				(SELECT COALESCE(sum(minutes),0) FROM all_time WHERE user_id = ? AND day = ?)`,
			meeting, u.ID, u.ID, dayStr).Scan(&mine, &total); err != nil {
			return err
		}
		if mine > 0 { // a second click
			return nil
		}
		if total+minutes > store.MaxDayMinutes {
			return store.InputError("A day holds 24 hours, and this would pass it.")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE meeting_people SET skipped = 0 WHERE meeting_id = ? AND user_id = ?`, meeting, u.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO other_time (user_id, day, kind, project_id, minutes, note, created_at, meeting_id)
			VALUES (?,?,?,?,?,?,?,?)`, u.ID, dayStr, kind, project, minutes, title, core.Stamp(h.app.Now()), meeting)
		return err
	})
	switch {
	case err != nil:
		h.refuse(w, r, u, dayStr, f, err)
	case unsaved(f):
		h.renderDay(w, r, u, dayStr, dayData{Notice: msg + " The rest is not saved yet."}, f, http.StatusOK)
	default:
		h.done(w, r, u, dayURL(dayStr), msg, nil)
	}
}

// minutesForm saves minutes on their own: hours lock when a day is submitted,
// the minutes of a meeting do not.
func (h *handler) minutesForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	meeting, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || r.ParseForm() != nil {
		h.app.NotFound(w, r, u)
		return
	}
	var day string
	msg := "Minutes saved."
	err = h.app.Tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT m.day FROM meetings m
			JOIN meeting_people mp ON mp.meeting_id = m.id AND mp.user_id = ?
			WHERE m.id = ?`, u.ID, meeting).Scan(&day)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		both, err := writeMoM(ctx, tx, u, meeting, r.PostForm, "")
		if both {
			msg = mergedNotice
		}
		return err
	})
	back := "/hours"
	if day != "" {
		back = dayURL(day)
	}
	h.done(w, r, u, back, msg, err)
}

const mergedNotice = "Someone else wrote minutes while you were writing. Both are kept: tidy them if needed."

// meetingRows fills in, on u's saved rows, the minutes of the meeting and who
// took part. Hours on a meeting someone else logged show its length.
func (h *handler) meetingRows(ctx context.Context, u *core.User, day string, rows []dayRow, team []person) error {
	at := map[int64]int{}
	for i := range rows {
		if shared(rows[i].Kind) {
			rows[i].Team = slices.Clone(team)
			if rows[i].EntryID > 0 {
				at[rows[i].EntryID] = i
			}
		}
	}
	found, err := h.app.RDB.QueryContext(ctx, `SELECT o.id, m.id, m.created_by, c.name, m.minutes, m.actionables, m.learnings,
			mp.user_id, p.name,
			EXISTS (SELECT 1 FROM other_time x WHERE x.meeting_id = m.id AND x.user_id = mp.user_id)
		FROM other_time o
		JOIN meetings m ON m.id = o.meeting_id
		JOIN users c ON c.id = m.created_by
		JOIN meeting_people mp ON mp.meeting_id = m.id
		JOIN users p ON p.id = mp.user_id
		WHERE o.user_id = ? AND o.day = ?
		ORDER BY o.id, p.name COLLATE NOCASE, p.id`, u.ID, day)
	if err != nil {
		return err
	}
	defer found.Close()
	for found.Next() {
		var row, meeting, creator, who int64
		var length int
		var by, act, learn, name string
		var added bool
		if err := found.Scan(&row, &meeting, &creator, &by, &length, &act, &learn, &who, &name, &added); err != nil {
			return err
		}
		i, ok := at[row]
		if !ok {
			continue
		}
		r := &rows[i]
		r.MeetingID, r.Length = meeting, length
		r.Actionables, r.WasActionables = act, act
		r.Learnings, r.WasLearnings = learn, learn
		if creator != u.ID {
			r.By, r.Hours = by, formatHours(length)
			// Whoever logged it is named by By, and cannot be unticked.
			r.Team = slices.DeleteFunc(r.Team, func(p person) bool { return p.ID == creator })
		}
		if who == u.ID || who == creator {
			continue
		}
		r.WasWith = append(r.WasWith, who)
		j := slices.IndexFunc(r.Team, func(p person) bool { return p.ID == who })
		if j < 0 { // they have since left
			r.Team = append(r.Team, person{ID: who, Name: name})
			j = len(r.Team) - 1
		}
		r.Team[j].On, r.Team[j].Added = true, added
	}
	return found.Err()
}

// teammates are everyone who can be tagged.
func (h *handler) teammates(ctx context.Context, u *core.User) ([]person, error) {
	rows, err := h.app.RDB.QueryContext(ctx, `SELECT id, name FROM users WHERE active = 1 AND id <> ?
		ORDER BY name COLLATE NOCASE, id LIMIT 100`, u.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []person
	for rows.Next() {
		var p person
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// typedMeeting lays the minutes of a form that came back over a row.
func typedMeeting(r *dayRow, posted url.Values) {
	s := "_" + r.Key
	if posted.Has("people" + s) {
		on := tagged(posted, "with"+s)
		r.WasWith = tagged(posted, "was_with"+s)
		for i := range r.Team {
			r.Team[i].On = slices.Contains(on, r.Team[i].ID)
		}
	}
	if posted.Has("act" + s) {
		r.Actionables, r.WasActionables = posted.Get("act"+s), posted.Get("was_act"+s)
	}
	if posted.Has("learn" + s) {
		r.Learnings, r.WasLearnings = posted.Get("learn"+s), posted.Get("was_learn"+s)
	}
}
