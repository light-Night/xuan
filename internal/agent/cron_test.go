package agent

import (
	"testing"
	"time"
)

func TestCronRejectsInvalidExpressions(t *testing.T) {
	for _, expr := range []string{
		"", " ", "* * * *", "* * * * * *", "60 0 * * *", "0 24 * * *", "0 0 0 * *",
		"0 0 * 13 *", "0 0 * * 8", "*/0 * * * *", "a * * * *", "0 0 * *", "5-1 * * * *",
		"0 0 32 * *", "1,2, * * * *", "@sometimes",
	} {
		if ValidCron(expr) {
			t.Errorf("accepted invalid expression %q", expr)
		}
	}
	for _, expr := range []string{"0 9 * * *", "*/15 * * * *", "@daily", "@hourly", "@weekly", "@monthly", "@yearly", "0 0 1 1 *"} {
		if !ValidCron(expr) {
			t.Errorf("rejected valid expression %q", expr)
		}
	}
}

func TestCronNextIsStrictlyAfter(t *testing.T) {
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct{ expr, after, want string }{
		{"0 9 * * *", "2026-01-01T08:00:00Z", "2026-01-01T09:00:00Z"},
		// A time equal to the match is not "after", so the next day fires.
		{"0 9 * * *", "2026-01-01T09:00:00Z", "2026-01-02T09:00:00Z"},
		{"*/15 * * * *", "2026-01-01T08:07:00Z", "2026-01-01T08:15:00Z"},
		{"@hourly", "2026-01-01T08:07:00Z", "2026-01-01T09:00:00Z"},
		{"0 0 1 * *", "2026-01-15T00:00:00Z", "2026-02-01T00:00:00Z"},
		{"0 0 * * 0", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		// 7 also means Sunday.
		{"0 0 * * 7", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		// When both day fields are restricted, either match is accepted.
		{"0 0 1 * 1", "2026-01-02T00:00:00Z", "2026-01-05T00:00:00Z"},
	} {
		got, ok := nextRun(tc.expr, at(tc.after))
		if !ok || !got.Equal(at(tc.want)) {
			t.Errorf("%q after %s = %s (%v), want %s", tc.expr, tc.after, got, ok, tc.want)
		}
	}
}

func TestCronNextGivesUpOnImpossibleDates(t *testing.T) {
	// February never has a 30th, so no match exists within the horizon.
	if _, ok := nextRun("0 0 30 2 *", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); ok {
		t.Fatal("returned a fire time for an impossible date")
	}
}
