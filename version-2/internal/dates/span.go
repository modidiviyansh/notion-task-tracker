package dates

import (
	"regexp"
	"strconv"
	"strings"
)

// MaxSpan is the longest expected effort, in minutes.
const MaxSpan = 600_000

var (
	spanHoursRE   = regexp.MustCompile(`^([0-9]{1,5})?(?:\.([0-9]{1,2}))?\s*(?:h|hr|hrs|hour|hours)?$`)
	spanBothRE    = regexp.MustCompile(`^([0-9]{1,5})\s*(?:h|hr|hrs|hour|hours)\s*([0-9]{1,2})\s*(?:m|min|mins|minutes)?$`)
	spanClockRE   = regexp.MustCompile(`^([0-9]{1,5}):([0-5][0-9])$`)
	spanMinutesRE = regexp.MustCompile(`^([0-9]{1,6})\s*(?:m|min|mins|minutes)$`)
	// What quick add takes without a "~": hours only, since "5m" may be millions.
	quickSpanRE = regexp.MustCompile(`^[0-9]{1,3}(?:\.[0-9]{1,2})?(?:h|hr|hrs|hour|hours)(?:[0-9]{1,2}(?:m|min|mins)?)?$`)
	numberRE    = regexp.MustCompile(`^[0-9]{1,3}(?:\.[0-9]{1,2})?$`)
)

var hourWords = map[string]bool{"h": true, "hr": true, "hrs": true, "hour": true, "hours": true}

// "Reply within 24h" and "the 24h helpline" are not estimates.
var spanBlockers = map[string]bool{
	"in": true, "within": true, "after": true, "every": true, "each": true, "last": true, "past": true,
	"next": true, "first": true, "the": true, "a": true, "an": true, "of": true, "for": true, "by": true,
	"at": true, "per": true, "x": true,
}

// ParseSpan reads an expected effort: "4", "4h", "2.5h", "2h 30m", "1:30" or
// "90m". A bare number is hours. "" is 0, meaning none.
func ParseSpan(s string) (minutes int, ok bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, true
	}
	num := func(v string) int {
		n, _ := strconv.Atoi(v)
		return n
	}
	switch {
	case spanClockRE.MatchString(s):
		m := spanClockRE.FindStringSubmatch(s)
		minutes = num(m[1])*60 + num(m[2])
	case spanMinutesRE.MatchString(s):
		minutes = num(spanMinutesRE.FindStringSubmatch(s)[1])
	case spanBothRE.MatchString(s):
		m := spanBothRE.FindStringSubmatch(s)
		if num(m[2]) > 59 {
			return 0, false
		}
		minutes = num(m[1])*60 + num(m[2])
	default:
		m := spanHoursRE.FindStringSubmatch(s)
		if m == nil || m[1] == "" && m[2] == "" {
			return 0, false
		}
		minutes = num(m[1])*60 + (num((m[2] + "00")[:2])*60+50)/100
	}
	if minutes < 0 || minutes > MaxSpan {
		return 0, false
	}
	return minutes, true
}

// ParseHours reads time actually spent: what ParseSpan reads, from a minute to
// a day.
func ParseHours(s string) (minutes int, ok bool) {
	m, ok := ParseSpan(s)
	if !ok || m < 1 || m > 24*60 {
		return 0, false
	}
	return m, true
}

// findSpan takes an expected effort out of the tokens: "~4h" anywhere, or hours
// such as "4h" or "4 hours" at the end of what is left.
func findSpan(tokens []token) int {
	for i := range tokens {
		rest, tilde := strings.CutPrefix(tokens[i].word, "~")
		if tokens[i].used || !tilde || !strings.ContainsAny(rest, "hm:") {
			continue
		}
		if m, ok := ParseSpan(rest); ok && m > 0 {
			tokens[i].used = true
			useEstimateWord(tokens, i)
			return m
		}
	}
	return endSpan(tokens)
}

func endSpan(tokens []token) int {
	last := len(tokens) - 1
	for last >= 0 && tokens[last].used {
		last--
	}
	if last < 0 {
		return 0
	}
	from, text := last, tokens[last].word
	if hourWords[text] && last > 0 && !tokens[last-1].used && numberRE.MatchString(tokens[last-1].word) && tokens[last-1].bare() {
		from, text = last-1, tokens[last-1].word+"h"
	} else if !quickSpanRE.MatchString(text) {
		return 0
	}
	if from > 0 && !tokens[from-1].used && spanBlockers[tokens[from-1].word] {
		return 0
	}
	m, ok := ParseSpan(text)
	if !ok || m == 0 {
		return 0
	}
	for i := from; i <= last; i++ {
		tokens[i].used = true
	}
	useEstimateWord(tokens, from)
	return m
}

// useEstimateWord drops the "est" of "est 4h".
func useEstimateWord(tokens []token, at int) {
	if at > 0 {
		switch tokens[at-1].word {
		case "est", "estimate", "eta":
			tokens[at-1].used = true
		}
	}
}
