// Package dates reads a quick-add line such as
//
//	Call the printer by next fri p1 @mira #website
//
// into a title, due date, priority, assignee names and project. It is pure and
// deliberately conservative: when in doubt, the words stay in the title and no
// date is set.
package dates

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Quick is what a quick-add line says. Zero values mean "not typed": nothing is
// ever invented.
type Quick struct {
	// Title is the line without the parts listed below. It can be "" when the
	// line held nothing else; the caller must then ask for a title.
	Title    string
	Due      string // "YYYY-MM-DD" or ""
	Priority int    // 1 (urgent) to 4, 0 for none
	// Assignees are the "@name" tokens without "@", in order, once each. They are
	// removed from Title whether or not such a person exists, so the caller must
	// report a name it cannot match instead of dropping it.
	Assignees []string
	Project   string // the "#slug" token without "#", or ""; removed from Title like Assignees
}

// India has no daylight saving, so a fixed zone needs no time zone database.
var ist = time.FixedZone("IST", 5*3600+30*60)

var (
	nameRE    = regexp.MustCompile(`^@(\p{L}[\p{L}\p{M}\p{N}._-]*)$`)
	projectRE = regexp.MustCompile(`^#([\p{L}\p{M}\p{N}_-]*\p{L}[\p{L}\p{M}\p{N}_-]*)$`)
	dayRE     = regexp.MustCompile(`^([0-9]{1,2})(st|nd|rd|th)?$`)
	yearRE    = regexp.MustCompile(`^20[0-9]{2}$`)
	oddYearRE = regexp.MustCompile(`^((19|21)[0-9]{2}|['’][0-9]{2})$`)
	slashRE   = regexp.MustCompile(`^([0-9]{1,2})/([0-9]{1,2})(?:/([0-9]{2}|20[0-9]{2}))?$`)
	dashRE    = regexp.MustCompile(`^([0-9]{1,2})-([0-9]{1,2})-(20[0-9]{2})$`)
	isoRE     = regexp.MustCompile(`^(20[0-9]{2})-([0-9]{2})-([0-9]{2})$`)
	countRE   = regexp.MustCompile(`^[0-9]{1,3}$`)
)

var priorities = map[string]int{
	"p1": 1, "p2": 2, "p3": 3, "p4": 4,
	"!p1": 1, "!p2": 2, "!p3": 3, "!p4": 4,
	"!urgent": 1, "!high": 2, "!medium": 3, "!low": 4,
}

var months = map[string]time.Month{
	"jan": 1, "january": 1, "feb": 2, "february": 2, "mar": 3, "march": 3,
	"apr": 4, "april": 4, "may": 5, "jun": 6, "june": 6, "jul": 7, "july": 7,
	"aug": 8, "august": 8, "sep": 9, "sept": 9, "september": 9,
	"oct": 10, "october": 10, "nov": 11, "november": 11, "dec": 12, "december": 12,
}

var fullWeekdays = map[string]time.Weekday{
	"monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday, "sunday": time.Sunday,
}

// Short forms are ordinary words too often to count without "by", "next" etc.
var shortWeekdays = map[string]time.Weekday{
	"mon": time.Monday, "tue": time.Tuesday, "tues": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday, "fri": time.Friday,
	"sat": time.Saturday, "sun": time.Sunday,
}

// A date right after one of these is not a due date: "since monday", "minutes of
// 5 jan", "every friday".
var blockers = map[string]bool{
	"after": true, "from": true, "since": true, "before": true, "until": true, "till": true,
	"last": true, "every": true, "each": true, "for": true, "of": true, "the": true, "a": true, "an": true,
}

var classWords = map[string]bool{"class": true, "classes": true, "grade": true, "grades": true, "std": true}

type token struct {
	raw  string // as typed
	word string // lower case, without trailing punctuation
	used bool   // taken out of the title
}

// bare reports that nothing but letter case separates the token from its word,
// so a phrase may continue past it.
func (t token) bare() bool { return strings.ToLower(t.raw) == t.word }

// Parse reads one line. now decides what "today" is, in India time.
func Parse(line string, now time.Time) Quick {
	now = now.In(ist)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	fields := strings.Fields(line)
	tokens := make([]token, len(fields))
	for i, f := range fields {
		tokens[i] = token{raw: f, word: strings.ToLower(strings.TrimRight(f, ".,;:!?"))}
	}

	var q Quick
	priorityAt, projectAt := -1, -1
	var people []int
	for i, t := range tokens {
		trimmed := strings.TrimRight(t.raw, ".,;:!?")
		if p, ok := priorities[t.word]; ok {
			q.Priority, priorityAt = p, i
		} else if m := nameRE.FindStringSubmatch(trimmed); m != nil {
			people = append(people, i)
			if !slices.ContainsFunc(q.Assignees, func(n string) bool { return strings.EqualFold(n, m[1]) }) {
				q.Assignees = append(q.Assignees, m[1])
			}
		} else if m := projectRE.FindStringSubmatch(trimmed); m != nil {
			q.Project, projectAt = m[1], i
		}
	}
	for _, i := range append(people, priorityAt, projectAt) {
		if i >= 0 {
			tokens[i].used = true
		}
	}

	if d, ok := findDate(tokens, today); ok {
		q.Due = d.date.Format(time.DateOnly)
		for i := d.from; i < d.to; i++ {
			tokens[i].used = true
		}
	}

	var rest []string
	for _, t := range tokens {
		if !t.used {
			rest = append(rest, t.raw)
		}
	}
	// Drop separators left dangling, but keep the hyphen of "-5" or "--verbose".
	title := strings.TrimRight(strings.Join(rest, " "), " ,;:-–—")
	title = strings.TrimLeft(title, " ,;:–—")
	for strings.HasPrefix(title, "- ") {
		title = strings.TrimLeft(title[2:], " ,;:–—")
	}
	q.Title = title
	return q
}

type match struct {
	from, to int // tokens [from, to), including a leading by/on/due
	date     time.Time
	prefixed bool
}

// findDate picks the date the line is due on: the last one introduced by
// by/on/due, else the last one.
func findDate(tokens []token, today time.Time) (match, bool) {
	var best match
	found := false
	for i := 0; i < len(tokens); {
		m, ok := dateAt(tokens, i, today)
		if !ok {
			i++
			continue
		}
		if !found || m.prefixed || !best.prefixed {
			best, found = m, true
		}
		i = m.to
	}
	return best, found
}

// wordAt is the word at i if it is there and still free.
func wordAt(tokens []token, i int) string {
	if i < 0 || i >= len(tokens) || tokens[i].used {
		return ""
	}
	return tokens[i].word
}

// lead looks at the words before a date at i. from is where the matched text
// starts, prefix is "by", "on", "due" or "".
func lead(tokens []token, i int) (from int, prefix string, blocked bool) {
	isPrefix := func(j int) bool {
		w := wordAt(tokens, j)
		if w != "by" && w != "on" && w != "due" {
			return false
		}
		rest := strings.ToLower(tokens[j].raw)
		return rest == w || rest == w+":"
	}
	from = i
	j := i - 1
	if wordAt(tokens, j) == "the" && isPrefix(j-1) { // "by the 5th of jan"
		j--
	}
	if isPrefix(j) {
		from, prefix = j, wordAt(tokens, j)
		if isPrefix(j-1) && wordAt(tokens, j-1) == "due" { // "due on", "due by"
			from, prefix = j-1, "due"
		}
		return from, prefix, false
	}
	return from, "", blockers[wordAt(tokens, i-1)]
}

// atEnd reports that only priority, person and project tokens follow.
func atEnd(tokens []token, i int) bool {
	for ; i < len(tokens); i++ {
		if !tokens[i].used {
			return false
		}
	}
	return true
}

// dateAt reads a date starting at token i.
func dateAt(tokens []token, i int, today time.Time) (match, bool) {
	w := wordAt(tokens, i)
	if w == "" {
		return match{}, false
	}
	from, prefix, blocked := lead(tokens, i)
	ok := func(n int, d time.Time) (match, bool) {
		return match{from: from, to: i + n, date: d, prefixed: prefix != ""}, true
	}
	// phrase is true when the next words are these, unbroken by punctuation.
	phrase := func(words ...string) bool {
		for k, want := range words {
			if wordAt(tokens, i+k) != want || k < len(words)-1 && !tokens[i+k].bare() {
				return false
			}
		}
		return true
	}

	// "the day after tomorrow" starts with a blocker, so it is read first.
	if phrase("the", "day", "after", "tomorrow") {
		return ok(4, today.AddDate(0, 0, 2))
	}
	if blocked {
		return match{}, false
	}
	if phrase("day", "after", "tomorrow") {
		return ok(3, today.AddDate(0, 0, 2))
	}

	switch w {
	case "today", "tonight":
		return ok(1, today)
	case "tomorrow", "tmrw":
		return ok(1, today.AddDate(0, 0, 1))
	case "eow": // Friday of this working week; on a weekend, the coming one
		return ok(1, onOrAfter(today, time.Friday))
	case "eom":
		return ok(1, time.Date(today.Year(), today.Month()+1, 0, 0, 0, 0, 0, time.UTC))
	case "in":
		n, unit := wordAt(tokens, i+1), wordAt(tokens, i+2)
		days := map[string]int{"day": 1, "days": 1, "week": 7, "weeks": 7}[unit]
		// Mid-sentence it is a duration: "fill in 2 days leave".
		if days == 0 || !countRE.MatchString(n) || !phrase("in", n, unit) || prefix != "due" && !atEnd(tokens, i+3) {
			return match{}, false
		}
		count, _ := strconv.Atoi(n)
		if count < 1 || count*days > 366 {
			return match{}, false
		}
		return ok(3, today.AddDate(0, 0, count*days))
	case "next", "this":
		next := wordAt(tokens, i+1)
		day, known := fullWeekdays[next]
		if !known {
			day, known = shortWeekdays[next]
			// "this sun screen", "next sat scores": too doubtful. "next sun" may
			// end a line.
			if (next == "sat" || next == "sun") && prefix != "by" && prefix != "due" &&
				(w == "this" || !atEnd(tokens, i+2)) {
				known = false
			}
		}
		if !known || !tokens[i].bare() {
			return match{}, false
		}
		if w == "this" {
			return ok(2, onOrAfter(today, day))
		}
		// "next friday" is the Friday of next week (weeks start on Monday).
		monday := today.AddDate(0, 0, 7-sinceMonday(today.Weekday()))
		return ok(2, monday.AddDate(0, 0, sinceMonday(day)))
	}

	if day, known := fullWeekdays[w]; known {
		if prefix == "" && !atEnd(tokens, i+1) {
			return match{}, false
		}
		return ok(1, onOrAfter(today.AddDate(0, 0, 1), day))
	}
	if day, known := shortWeekdays[w]; known {
		// "Report on SAT scores" must stay a title.
		if prefix == "" || (w == "sat" || w == "sun") && prefix == "on" {
			return match{}, false
		}
		return ok(1, onOrAfter(today.AddDate(0, 0, 1), day))
	}

	// "5 jan", "5th of january", "5 jan 2027"
	if day, ordinal, valid := dayNumber(w); valid {
		n := 1
		if tokens[i].bare() && wordAt(tokens, i+n) == "of" && tokens[i+n].bare() {
			n++
		}
		name := wordAt(tokens, i+n)
		month, known := months[name]
		if !known || !tokens[i+n-1].bare() && !strings.EqualFold(tokens[i+n-1].raw, w+".") {
			return match{}, false
		}
		year, used, readable := yearAfter(tokens, i+n)
		if (name == "may" || name == "march") && !ordinal && prefix != "by" && prefix != "due" &&
			year == 0 && !atEnd(tokens, i+n+1) {
			return match{}, false
		}
		d, valid := dayMonth(today, day, month, year)
		if !readable || !valid {
			return match{}, false
		}
		return ok(n+1+used, d)
	}

	// "jan 5", "january 5th, 2027"
	if month, known := months[w]; known {
		// In "31 jun 5" the month belongs to the number before it, which was
		// turned down above.
		if dayRE.MatchString(wordAt(tokens, i-1)) && tokens[i-1].bare() {
			return match{}, false
		}
		day, ordinal, valid := dayNumber(wordAt(tokens, i+1))
		if !valid || !tokens[i].bare() && !strings.EqualFold(tokens[i].raw, w+".") {
			return match{}, false
		}
		year, used, readable := yearAfter(tokens, i+1)
		if (w == "may" || w == "march") && !ordinal && prefix != "by" && prefix != "due" &&
			year == 0 && (prefix == "" || !atEnd(tokens, i+2)) {
			return match{}, false
		}
		d, valid := dayMonth(today, day, month, year)
		if !readable || !valid {
			return match{}, false
		}
		return ok(2+used, d)
	}

	// "Class 11/12" names two classes, not 11 December.
	if d, valid := numeric(w, prefix, atEnd(tokens, i+1), today); valid && !classWords[wordAt(tokens, i-1)] {
		return ok(1, d)
	}
	return match{}, false
}

// dayNumber reads "5" or "5th". A wrong ending ("13rd") is not a day.
func dayNumber(w string) (day int, ordinal, ok bool) {
	m := dayRE.FindStringSubmatch(w)
	if m == nil {
		return 0, false, false
	}
	day, _ = strconv.Atoi(m[1])
	suffix := "th"
	if day/10 != 1 {
		switch day % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return day, m[2] != "", m[2] == "" || m[2] == suffix
}

// yearAfter reads an optional four digit year following token i ("5 jan 2027",
// "jan 5, 2027"). readable is false when what follows looks like a year we do
// not read ("1999", "'28", or a closing "28"): a date must not then be given a
// year of our choosing.
func yearAfter(tokens []token, i int) (year, used int, readable bool) {
	y := wordAt(tokens, i+1)
	if !tokens[i].bare() && !strings.EqualFold(tokens[i].raw, tokens[i].word+",") {
		return 0, 0, true
	}
	if yearRE.MatchString(y) {
		year, _ = strconv.Atoi(y)
		return year, 1, true
	}
	// Up to 23 it may be an hour ("5 jan 11").
	short, _ := strconv.Atoi(y)
	if oddYearRE.MatchString(y) || len(y) == 2 && short > 23 && atEnd(tokens, i+2) {
		return 0, 0, false
	}
	return 0, 0, true
}

// numeric reads day-first dates: 05/01, 5/1/27, 05-01-2027, and 2027-01-05.
func numeric(w, prefix string, last bool, today time.Time) (time.Time, bool) {
	if m := isoRE.FindStringSubmatch(w); m != nil {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		return dayMonth(today, day, time.Month(month), year)
	}
	m := slashRE.FindStringSubmatch(w)
	if m == nil {
		m = dashRE.FindStringSubmatch(w)
	}
	if m == nil {
		return time.Time{}, false
	}
	day, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	year, _ := strconv.Atoi(m[3])
	if m[3] != "" && year < 100 {
		year += 2000
	}
	if m[3] == "" && !yearless(m[1], m[2], day, month, prefix, last) {
		return time.Time{}, false
	}
	return dayMonth(today, day, time.Month(month), year)
}

// yearless decides whether "d/m" without a year is a date rather than "24/7",
// "1/2 price", "10/12 tasks" or a score of "12/12". last reports that nothing
// but tags follows it.
func yearless(d, m string, day, month int, prefix string, last bool) bool {
	switch {
	case d == "24" && m == "7":
		return false
	case d[0] == '0' || m[0] == '0' || prefix == "due":
		return true
	case prefix == "on" && len(d) == 1 && len(m) == 1 && day <= month:
		return false // "on 1/2 price", "on 2/2 items"
	case prefix != "":
		return day > month || last // "by 10/12 tickets" is a count
	}
	return len(d) == 2 && len(m) == 2 && day != month && last
}

// dayMonth builds a real calendar date. With no year it is the next time that
// day comes round, today included, if that is this year or next: "29 feb" further
// off is more likely a slip.
func dayMonth(today time.Time, day int, month time.Month, year int) (time.Time, bool) {
	try := func(y int) (time.Time, bool) {
		d := time.Date(y, month, day, 0, 0, 0, 0, time.UTC)
		return d, d.Day() == day && d.Month() == month
	}
	if year != 0 {
		return try(year)
	}
	for y := today.Year(); y <= today.Year()+1; y++ {
		if d, ok := try(y); ok && !d.Before(today) {
			return d, true
		}
	}
	return time.Time{}, false
}

func onOrAfter(from time.Time, day time.Weekday) time.Time {
	return from.AddDate(0, 0, (int(day)-int(from.Weekday())+7)%7)
}

func sinceMonday(d time.Weekday) int { return (int(d) + 6) % 7 }
