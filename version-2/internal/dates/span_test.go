package dates

import (
	"testing"
	"time"
)

func TestParseSpan(t *testing.T) {
	for in, want := range map[string]int{
		"": 0, "0": 0, "4": 240, "4h": 240, " 4 H ": 240, "2.5h": 150, ".5": 30, "2h 30m": 150,
		"2h30": 150, "1:30": 90, "90m": 90, "45 mins": 45, "12 hours": 720,
	} {
		if got, ok := ParseSpan(in); !ok || got != want {
			t.Errorf("ParseSpan(%q) = %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"h", ".", "-1", "four", "1:75", "2h 90m", "999999h", "4d"} {
		if got, ok := ParseSpan(in); ok {
			t.Errorf("ParseSpan(%q) = %d, want refused", in, got)
		}
	}
}

func TestQuickAddReadsExpectedHours(t *testing.T) {
	now := time.Date(2026, 3, 10, 9, 0, 0, 0, ist) // a Tuesday
	for _, c := range []struct {
		line, title, due string
		minutes          int
	}{
		{"Fix the header 4h", "Fix the header", "", 240},
		{"Fix the header 4h friday", "Fix the header", "2026-03-13", 240},
		{"Fix the header by friday 2.5h", "Fix the header", "2026-03-13", 150},
		{"Fix the header 4 hours @mira #web p1", "Fix the header", "", 240},
		{"~90m Call the printer tomorrow", "Call the printer", "2026-03-11", 90},
		{"Write copy est 1h30m", "Write copy", "", 90},
		{"Reply within 24h", "Reply within 24h", "", 0},
		{"Staff the 24h helpline", "Staff the 24h helpline", "", 0},
		{"Book the hall for 2h", "Book the hall for 2h", "", 0},
		{"Reach 5m followers", "Reach 5m followers", "", 0},
		{"Set opening hours", "Set opening hours", "", 0},
		{"Call at 4pm", "Call at 4pm", "", 0},
	} {
		q := Parse(c.line, now)
		if q.Title != c.title || q.Due != c.due || q.Minutes != c.minutes {
			t.Errorf("Parse(%q) = %q %q %d, want %q %q %d", c.line, q.Title, q.Due, q.Minutes, c.title, c.due, c.minutes)
		}
	}
}
