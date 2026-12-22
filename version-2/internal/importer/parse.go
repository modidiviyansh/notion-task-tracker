package importer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	maxRows      = 10_000
	maxTitle     = 1000    // characters, as the store has it
	maxBody      = 200_000 // bytes, as the store has it
	maxAssignees = 20
	sampleRows   = 15
	examples     = 20 // per kind of warning
)

// The kinds of warning, in the order they are shown.
const (
	warnNoTitle   = "Skipped: blank title"
	warnNoID      = "Skipped: no Notion ID"
	warnDuplicate = "Skipped: Notion ID seen on an earlier row"
	warnStatus    = "Unknown status, kept as To Do"
	warnPriority  = "Unknown priority, left empty"
	warnDate      = "Unreadable date, left empty"
	warnNoDone    = "Done with no completion date: dated the day it is first imported"
	warnParent    = "Parent task not in the file, kept as a top-level task"
	warnAmbiguous = "Several tasks have the parent's title, kept as a top-level task"
	warnDeep      = "Subtasks go one level deep only, kept as a top-level task"
	warnTitle     = "Title shortened"
	warnBody      = "Description shortened"
	warnPeople    = "Too many assignees, extra ones left out"
)

var kinds = []string{warnNoTitle, warnNoID, warnDuplicate, warnStatus, warnPriority, warnDate,
	warnNoDone, warnParent, warnAmbiguous, warnDeep, warnTitle, warnBody, warnPeople}

// note is one warning about one row (numbered as in a spreadsheet: the header is
// row 1).
type note struct {
	Row          int
	Kind, Detail string
}

type group struct {
	Kind     string
	Count    int
	Examples []note
}

type nameCount struct {
	Name  string
	Count int
}

type match struct {
	From, To string
	Count    int
}

type sample struct {
	Title, Status, Due, Completed, People string
	Priority                              int
	Subtask                               bool
}

// plan is a file read and matched against the team, ready for store.Import.
type plan struct {
	rows      []store.ImportTask
	notes     []note
	rowOf     map[string]int // external id to row number
	Read      int            // data rows in the file
	Unmatched []nameCount    // names nobody on the team has
	Matched   []match        // how the other names were understood
	Sample    []sample
}

func (p *plan) warn(row int, kind, detail string) {
	p.notes = append(p.notes, note{row, kind, detail})
}

// unlinked records the rows the store could not attach to their parent.
func (p *plan) unlinked(ids []string) {
	for _, id := range ids {
		p.warn(p.rowOf[id], warnDeep, "")
	}
}

// Groups gathers the warnings by kind.
func (p *plan) Groups() []group {
	var out []group
	for _, kind := range kinds {
		g := group{Kind: kind}
		for _, n := range p.notes {
			if n.Kind == kind {
				g.Count++
				if len(g.Examples) < examples {
					g.Examples = append(g.Examples, n)
				}
			}
		}
		if g.Count > 0 {
			out = append(out, g)
		}
	}
	return out
}

// badFile is a problem with the file as a whole, worded for the admin.
type badFile string

func (e badFile) Error() string { return string(e) }

func clean(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cleanBody(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

var statusWords = map[string]string{
	"": "todo", "backlog": "backlog",
	"todo": "todo", "notstarted": "todo",
	"inprogress": "doing", "doing": "doing",
	"inreview": "review", "review": "review",
	"done": "done", "completed": "done", "complete": "done",
	"archived": "archived", "cancelled": "archived", "canceled": "archived",
}

var priorityCode = regexp.MustCompile(`(?i)\bP\s?([1-4])\b`)

// priority reads "P1 - Urgent", "P2" or "High"; "" is none.
func priority(s string) (int, bool) {
	if m := priorityCode.FindStringSubmatch(s); m != nil {
		return int(m[1][0] - '0'), true
	}
	switch letters(s) {
	case "":
		return 0, strings.TrimSpace(s) == ""
	case "urgent":
		return 1, true
	case "high":
		return 2, true
	case "medium":
		return 3, true
	case "low":
		return 4, true
	}
	return 0, false
}

var (
	rangeSep  = regexp.MustCompile(`\s*(?:→|->)\s*|\s+to\s+`)
	zoneLabel = regexp.MustCompile(`\s*(?:\([^)]*\)|\bIST)\s*$`)
)

// Numeric dates are day first.
var dayLayouts = []string{
	"2006-01-02", "2006/01/02", "January 2, 2006", "Jan 2, 2006", "2 January 2006", "2 Jan 2006",
	"2/1/2006", "2-1-2006",
}

var timeLayouts = []string{
	"2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04",
	"January 2, 2006 3:04 PM", "Jan 2, 2006 3:04 PM", "January 2, 2006 15:04", "2 January 2006 15:04",
	"2/1/2006 15:04", "2/1/2006 3:04 PM",
}

// when reads the first date of a cell ("a to b" gives a) as India time.
func when(s string, loc *time.Location) (t time.Time, hasTime, ok bool) {
	s = rangeSep.Split(strings.TrimSpace(s), 2)[0]
	if at, err := time.Parse(time.RFC3339, s); err == nil {
		t, hasTime, ok = at.In(loc), true, true
	} else {
		s = strings.TrimSpace(zoneLabel.ReplaceAllString(s, ""))
		for i, layouts := range [][]string{dayLayouts, timeLayouts} {
			for _, layout := range layouts {
				if at, err := time.ParseInLocation(layout, s, loc); err == nil && !ok {
					t, hasTime, ok = at, i == 1, true
				}
			}
		}
	}
	if ok && (t.Year() < 2000 || t.Year() > 2100) {
		ok = false
	}
	return t, hasTime, ok
}

// relation drops the address Notion puts after a linked page: "Title
// (https://...)" or "Title (Title%20abc.md)". Of several it keeps the first.
func relation(s string) string {
	if i := strings.Index(s, " (http"); i >= 0 {
		return s[:i]
	}
	if i := strings.LastIndex(s, " ("); i >= 0 && strings.HasSuffix(s, ".md)") {
		return s[:i]
	}
	return s
}

// people splits an assignee cell into names.
func people(cell string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(cell, func(r rune) bool { return r == ',' || r == ';' }) {
		name := clean(part)
		if i := strings.Index(name, " (http"); i >= 0 {
			name = name[:i]
		}
		if name != "" && !strings.HasPrefix(name, "http") {
			out = append(out, name)
		}
	}
	return out
}

type member struct {
	id     int64
	name   string
	active bool
}

// team is everyone, the deactivated too: past work may belong to people who have
// left.
func (im *importer) team(ctx context.Context) ([]member, error) {
	rows, err := im.app.RDB.QueryContext(ctx, `SELECT id, name, active FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []member
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.id, &m.name, &m.active); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// findMember matches a name, ignoring case: the full name, else the first name.
// It never picks between two people, though an active one beats one who left.
func findMember(team []member, name string) (member, bool) {
	first := func(s string) string {
		s, _, _ = strings.Cut(clean(s), " ")
		return s
	}
	for _, same := range []func(member) bool{
		func(m member) bool { return strings.EqualFold(clean(m.name), name) },
		func(m member) bool { return strings.EqualFold(first(m.name), first(name)) },
	} {
		var all, active []member
		for _, m := range team {
			if same(m) {
				all = append(all, m)
				if m.active {
					active = append(active, m)
				}
			}
		}
		switch {
		case len(active) == 1:
			return active[0], true
		case len(active) == 0 && len(all) == 1:
			return all[0], true
		case len(all) > 0:
			return member{}, false
		}
	}
	return member{}, false
}

// table reads the CSV into rows addressed by column name.
func table(r io.Reader) (get func(row []string, column string) string, rows [][]string, err error) {
	br := bufio.NewReader(r)
	if bom, _ := br.Peek(3); bytes.Equal(bom, []byte("\ufeff")) {
		br.Discard(3)
	}
	cr := csv.NewReader(br)
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if errors.Is(err, io.EOF) {
		return nil, nil, badFile("The file is empty.")
	}
	columns := map[string]int{}
	for i, name := range header {
		columns[strings.ToLower(strings.TrimSpace(name))] = i
	}
	for err == nil {
		var row []string
		if row, err = cr.Read(); err == nil {
			if len(rows) == maxRows {
				return nil, nil, badFile("The file has more than 10,000 rows.")
			}
			rows = append(rows, row)
		}
	}
	var syntax *csv.ParseError
	switch {
	case errors.As(err, &syntax):
		return nil, nil, badFile("That is not a readable CSV file: " + syntax.Error() + ".")
	case !errors.Is(err, io.EOF):
		return nil, nil, err
	}
	for _, need := range []string{"task name", "notion id"} {
		if _, ok := columns[need]; !ok {
			return nil, nil, badFile(`The file needs "Task Name" and "Notion ID" columns. Upload the CSV export of the Notion tasks.`)
		}
	}
	return func(row []string, column string) string {
		if i, ok := columns[column]; ok && i < len(row) {
			return strings.TrimSpace(row[i])
		}
		return ""
	}, rows, nil
}

// plan reads a Notion export. It changes nothing.
func (im *importer) plan(ctx context.Context, r io.Reader) (*plan, error) {
	get, records, err := table(r)
	if err != nil {
		return nil, err
	}
	team, err := im.team(ctx)
	if err != nil {
		return nil, err
	}
	p := &plan{rowOf: map[string]int{}, Read: len(records)}
	byTitle := map[string][]int{} // lower-case title to indexes in p.rows
	var parents []string          // parent title of each of p.rows
	unmatched, matched := map[string]int{}, map[[2]string]int{}

	for i, record := range records {
		row := i + 2
		col := func(name string) string { return plain(get(record, name)) }
		title, id := clean(col("task name")), col("notion id")
		switch {
		case title == "":
			p.warn(row, warnNoTitle, "")
			continue
		case id == "" || !utf8.ValidString(id) || len(id) > 200:
			p.warn(row, warnNoID, title)
			continue
		case p.rowOf[id] != 0:
			p.warn(row, warnDuplicate, title)
			continue
		}
		p.rowOf[id] = row
		if len([]rune(title)) > maxTitle {
			p.warn(row, warnTitle, shorten(title, 60))
		}
		t := store.ImportTask{ExternalID: id, Title: shorten(title, maxTitle)}

		var parts []string
		for _, name := range []string{"task details", "page notes"} {
			if text := cleanBody(col(name)); text != "" {
				parts = append(parts, text)
			}
		}
		if t.Body = strings.Join(parts, "\n\n"); len(t.Body) > maxBody {
			t.Body = strings.ToValidUTF8(t.Body[:maxBody], "")
			p.warn(row, warnBody, title)
		}

		status, known := statusWords[letters(col("status"))]
		if !known {
			status = "todo"
			p.warn(row, warnStatus, col("status"))
		}
		t.Status = status
		if n, ok := priority(col("priority")); ok {
			t.Priority = n
		} else {
			p.warn(row, warnPriority, col("priority"))
		}

		date := func(column string) (time.Time, bool, bool) {
			cell := col(column)
			if cell == "" {
				return time.Time{}, false, false
			}
			at, hasTime, ok := when(cell, im.app.IST)
			if !ok {
				p.warn(row, warnDate, column+": "+shorten(cell, 60))
			}
			return at, hasTime, ok
		}
		if at, _, ok := date("due date"); ok {
			t.DueDate = core.Day(at)
		}
		// An archived task keeps when it was finished. Its end date alone says
		// nothing: it may have been cancelled.
		var finished []string
		switch t.Status {
		case "done":
			finished = []string{"end date", "completed at"}
		case "archived":
			finished = []string{"completed at"}
		}
		if finished != nil {
			for _, column := range finished {
				if at, hasTime, ok := date(column); ok {
					if t.CompletedAt = core.Day(at); hasTime {
						t.CompletedAt = core.Stamp(at)
					}
					break
				}
			}
			if t.CompletedAt == "" && t.Status == "done" {
				p.warn(row, warnNoDone, title)
			}
		}

		var names []string
		for _, name := range people(col("assignee")) {
			m, ok := findMember(team, name)
			if !ok {
				unmatched[name]++
				continue
			}
			matched[[2]string{name, m.name}]++
			if slices.Contains(t.Assignees, m.id) {
				continue
			}
			if len(t.Assignees) == maxAssignees {
				p.warn(row, warnPeople, title)
				break
			}
			t.Assignees = append(t.Assignees, m.id)
			names = append(names, m.name)
		}

		parent := clean(relation(col("parent task")))
		parents = append(parents, parent)
		byTitle[strings.ToLower(title)] = append(byTitle[strings.ToLower(title)], len(p.rows))
		p.rows = append(p.rows, t)
		if len(p.Sample) < sampleRows {
			p.Sample = append(p.Sample, sample{Title: shorten(t.Title, 90), Status: t.Status, Priority: t.Priority,
				Due: t.DueDate, Completed: t.CompletedAt, People: strings.Join(names, ", "), Subtask: parent != ""})
		}
	}

	for i := range p.rows {
		if parents[i] == "" {
			continue
		}
		row := p.rowOf[p.rows[i].ExternalID]
		found := slices.DeleteFunc(slices.Clone(byTitle[strings.ToLower(parents[i])]), func(j int) bool { return j == i })
		if len(found) > 1 { // only a top-level task can be a parent
			if top := slices.DeleteFunc(slices.Clone(found), func(j int) bool { return parents[j] != "" }); len(top) == 1 {
				found = top
			}
		}
		switch len(found) {
		case 0:
			p.warn(row, warnParent, shorten(parents[i], 90))
		case 1:
			p.rows[i].ParentExternalID = p.rows[found[0]].ExternalID
		default:
			p.warn(row, warnAmbiguous, shorten(parents[i], 90))
		}
	}

	for name, n := range unmatched {
		p.Unmatched = append(p.Unmatched, nameCount{name, n})
	}
	slices.SortFunc(p.Unmatched, func(a, b nameCount) int { return strings.Compare(a.Name, b.Name) })
	for pair, n := range matched {
		p.Matched = append(p.Matched, match{pair[0], pair[1], n})
	}
	slices.SortFunc(p.Matched, func(a, b match) int { return strings.Compare(a.From, b.From) })
	return p, nil
}
