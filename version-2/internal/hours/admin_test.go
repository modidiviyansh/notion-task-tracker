package hours

import "testing"

func TestNeutral(t *testing.T) {
	for in, want := range map[string]string{
		"=1": "'=1", "+1": "'+1", "-1": "'-1", "@a": "'@a", "  =1": "'  =1", "\t1": "'\t1", "\r1": "'\r1",
		"": "", "a=1": "a=1", "plain": "plain",
	} {
		if got := neutral(in); got != want {
			t.Errorf("neutral(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatHoursReadsBack(t *testing.T) {
	for in, want := range map[int]string{0: "", 15: "0:15", 60: "1", 90: "1:30", 1440: "24"} {
		if got := formatHours(in); got != want {
			t.Errorf("formatHours(%d) = %q, want %q", in, got, want)
		}
	}
}
