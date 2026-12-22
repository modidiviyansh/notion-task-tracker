package hours

import "testing"

func TestParseMinutes(t *testing.T) {
	for in, want := range map[string]int{
		"1": 60, "1.5": 90, ".25": 15, "0.1": 6, "0.33": 20, " 2 ": 120, "1:30": 90, "0:01": 1, "24": 1440, "24:00": 1440,
		"0": 0, "": 0, ".": 0, "0:00": 0, "24.01": 0, "24:01": 0, "1.234": 0, "1,5": 0, "1:5": 0, "-1": 0, "1e2": 0, "100": 0,
	} {
		got, err := parseMinutes(in)
		if got != want || (err == nil) != (want > 0) {
			t.Errorf("parseMinutes(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
}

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
