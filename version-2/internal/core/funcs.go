package core

import (
	"database/sql"
	"errors"
	"fmt"
	"html/template"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// India has no daylight saving, so a fixed zone needs no time zone database.
var ist = time.FixedZone("IST", 5*3600+30*60)

// Statuses in board order, and priorities from most urgent (0 means none).
var (
	Statuses   = []string{"backlog", "todo", "doing", "review", "done", "archived"}
	Priorities = []int{1, 2, 3, 4}
	Repeats    = []string{"daily", "weekdays", "weekly", "monthly"}
)

var statusLabels = map[string]string{
	"backlog": "Backlog", "todo": "To Do", "doing": "In Progress", "review": "In Review",
	"done": "Done", "archived": "Archived",
}

var priorityLabels = [...]string{"", "P1 Urgent", "P2 High", "P3 Medium", "P4 Low"}

var repeatLabels = map[string]string{
	"daily": "Daily", "weekdays": "Weekdays", "weekly": "Weekly", "monthly": "Monthly",
}

// CommentKinds are what a comment can be; the first is the plain one.
var CommentKinds = []string{"update", "blocker", "link", "client", "feedback", "notice"}

var commentKindLabels = map[string]string{
	"update": "Update", "blocker": "Blocker", "link": "Link", "client": "Client note",
	"feedback": "Internal feedback", "notice": "Task notice",
}

// CommentKindLabel names a stored comment type.
func CommentKindLabel(k string) string {
	if l, ok := commentKindLabels[k]; ok {
		return l
	}
	return k
}

// StatusLabel names a stored status.
func StatusLabel(s string) string {
	if l, ok := statusLabels[s]; ok {
		return l
	}
	return s
}

// PriorityLabel names a priority; 0 and unknown values are "".
func PriorityLabel(p int) string {
	if p < 1 || p >= len(priorityLabels) {
		return ""
	}
	return priorityLabels[p]
}

// RepeatLabel names a stored repeat rule.
func RepeatLabel(s string) string {
	if l, ok := repeatLabels[s]; ok {
		return l
	}
	return s
}

// Key is the public name of a task, "UP-12".
func Key(id int64) string { return "UP-" + strconv.FormatInt(id, 10) }

var keyRE = regexp.MustCompile(`UP-[1-9][0-9]{0,9}`)

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}

// keySpans finds "UP-12" mentions that stand alone as words.
func keySpans(s []byte, from, to int) [][2]int {
	var out [][2]int
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for _, m := range keyRE.FindAllIndex(s[from:to], -1) {
		start, end := from+m[0], from+m[1]
		if start > 0 && (word(s[start-1]) || s[start-1] == '-') || end < len(s) && word(s[end]) {
			continue
		}
		out = append(out, [2]int{start, end})
	}
	return out
}

// TaskRefs lists the task ids mentioned as UP-12 in s, once each, in order.
// Matching is case sensitive: upper-case a branch name first.
func TaskRefs(s string) []int64 {
	var out []int64
	seen := map[int64]bool{}
	for _, m := range keySpans([]byte(s), 0, len(s)) {
		id, err := strconv.ParseInt(s[m[0]+3:m[1]], 10, 64)
		if err == nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// Slug turns a project name into what is typed after "#".
func Slug(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !isWordRune(r) })
	return strings.Join(words, "-")
}

// Initials is up to two letters for an avatar.
func Initials(name string) string {
	words := strings.Fields(name)
	if len(words) == 0 {
		return "?"
	}
	out := []rune(words[0])[:1]
	if len(words) > 1 {
		out = append(out, []rune(words[len(words)-1])[0])
	}
	return strings.ToUpper(string(out))
}

// Stamp formats a timestamp as stored: RFC 3339, UTC, to the second.
func Stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Day is the calendar date in India, "YYYY-MM-DD".
func Day(t time.Time) string { return t.In(ist).Format(time.DateOnly) }

// ParseDay reads "YYYY-MM-DD" as midnight in India.
func ParseDay(s string) (time.Time, error) {
	t, err := time.ParseInLocation(time.DateOnly, s, ist)
	if err != nil {
		return time.Time{}, errors.New("not a date: " + s)
	}
	return t, nil
}

// Today is today's date in India.
func (a *App) Today() string { return Day(a.Now()) }

// FormatDate shows a stored day or timestamp as "5 Jan", with the year when it
// is not now's year. Empty or unreadable input gives "".
func FormatDate(s string, now time.Time) string {
	t, ok := parseStored(s)
	if !ok {
		return ""
	}
	if t.Year() != now.In(ist).Year() {
		return t.Format("2 Jan 2006")
	}
	return t.Format("2 Jan")
}

func parseStored(s string) (time.Time, bool) {
	if t, err := ParseDay(s); err == nil {
		return t, true
	}
	t, err := time.Parse(time.RFC3339, s)
	return t.In(ist), err == nil
}

// FormatMinutes shows a duration: "45m", "2h", "2h 30m".
func FormatMinutes(m int) string {
	switch {
	case m < 60:
		return fmt.Sprintf("%dm", m)
	case m%60 == 0:
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dh %dm", m/60, m%60)
}

// The template funcs take any so that named types (a store's Priority) and
// NULLable columns work without conversion in templates.
func intOf(v any) int {
	switch x := v.(type) {
	case sql.NullInt64:
		return int(x.Int64)
	}
	r := reflect.Indirect(reflect.ValueOf(v))
	switch {
	case r.CanInt():
		return int(r.Int())
	case r.CanUint():
		return int(r.Uint())
	}
	return 0
}

func stringOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case *time.Time:
		if x == nil {
			return ""
		}
		return stringOf(*x)
	case time.Time:
		if x.IsZero() {
			return ""
		}
		return Stamp(x)
	case sql.NullString:
		return x.String
	}
	r := reflect.Indirect(reflect.ValueOf(v))
	if r.Kind() == reflect.String {
		return r.String()
	}
	return ""
}

// LateLabel says how far past its due date something is.
func LateLabel(days int) string {
	if days == 1 {
		return "1 day late"
	}
	return strconv.Itoa(days) + " days late"
}

// deliveryClass colours a task's delivery pill.
func deliveryClass(daysLate int, delivery string) string {
	switch {
	case daysLate > 0:
		return "pill-bad"
	case delivery == "On time":
		return "pill-ok"
	case delivery == "On track":
		return "pill-info"
	}
	return ""
}

func (a *App) funcs() template.FuncMap {
	return template.FuncMap{
		"date": func(v any) string { return FormatDate(stringOf(v), a.Now()) },
		"datetime": func(v any) string {
			t, ok := parseStored(stringOf(v))
			if !ok {
				return ""
			}
			return FormatDate(Stamp(t), a.Now()) + ", " + t.Format("15:04")
		},
		"today": a.Today,
		"late":  LateLabel,
		"duelabel": func(v any) string {
			switch day := stringOf(v); day {
			case "":
				return ""
			case a.Today():
				return "Today"
			default:
				return FormatDate(day, a.Now())
			}
		},
		"deliveryclass": deliveryClass,
		"commentkinds":  func() []string { return CommentKinds },
		"commentkind":   func(v any) string { return CommentKindLabel(stringOf(v)) },
		"status":        func(v any) string { return StatusLabel(stringOf(v)) },
		"statuses":      func() []string { return Statuses },
		"priority":      func(v any) string { return PriorityLabel(intOf(v)) },
		"priorities":    func() []int { return Priorities },
		"initials":      func(v any) string { return Initials(stringOf(v)) },
		"tone":          func(v any) string { return tone(stringOf(v)) },
		"taskkey":       func(v any) string { return Key(int64(intOf(v))) },
		"duration":      func(v any) string { return FormatMinutes(intOf(v)) },
		"markdown":      func(v any) template.HTML { return a.Markdown(stringOf(v)) },
		"asset":         a.assetURL,
		"add":           func(x, y any) int { return intOf(x) + intOf(y) },
		"sub":           func(x, y any) int { return intOf(x) - intOf(y) },
		// pct is part of total as a whole percentage, for CSS bar widths.
		"pct": func(part, total any) int {
			p, t := intOf(part), intOf(total)
			if t <= 0 || p <= 0 {
				return 0
			}
			return min(100, max(1, p*100/t))
		},
		"dict": func(pairs ...any) (map[string]any, error) {
			if len(pairs)%2 != 0 {
				return nil, errors.New("dict wants key value pairs")
			}
			m := map[string]any{}
			for i := 0; i < len(pairs); i += 2 {
				k, ok := pairs[i].(string)
				if !ok {
					return nil, errors.New("dict keys are strings")
				}
				m[k] = pairs[i+1]
			}
			return m, nil
		},
	}
}

// tone gives each name one of six avatar colours, the same on every page.
func tone(name string) string {
	var n uint32
	for _, r := range name {
		n = n*31 + uint32(r)
	}
	return "av-" + strconv.Itoa(int(n%6))
}
