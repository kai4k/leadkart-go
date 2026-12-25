package query

import "testing"

func TestParsePeriod(t *testing.T) {
	t.Parallel()
	for in, first := range map[string]string{"2026-05": "2026-05", "2026-Q1": "2026-04", "2026-Q3": "2026-10", "2026-Q4": "2027-01"} {
		months, err := parsePeriod(in)
		if err != nil || months[0].Format("2006-01") != first {
			t.Errorf("parsePeriod(%q) = %v, %v; want first month %s", in, months, err, first)
		}
	}
	for _, bad := range []string{"", "2026", "2026-13", "2026-Q0", "2026-Q5", "26-Q1"} {
		if _, err := parsePeriod(bad); err == nil {
			t.Errorf("parsePeriod(%q) passed", bad)
		}
	}
}
