package agent

import (
	"strconv"
	"strings"
	"time"
)

// An unparsable schedule expression returns ErrInvalid, a fixed message that
// never reflects the rejected input.

// cronSchedule is a parsed five-field cron expression: minute hour
// day-of-month month day-of-week, each held as a bitmask of matching values.
type cronSchedule struct {
	minute, hour, dom, month, dow uint64
	// domStar/dowStar remember whether the field was a bare "*", which the
	// day rule needs to distinguish "any day" from an explicit list.
	domStar, dowStar bool
}

// cronPresets map the common @-shortcuts onto their five-field equivalents.
var cronPresets = map[string]string{
	"@hourly":   "0 * * * *",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@weekly":   "0 0 * * 0",
	"@monthly":  "0 0 1 * *",
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
}

// ValidCron reports whether expr is an accepted schedule expression.
func ValidCron(expr string) bool {
	_, err := parseCron(expr)
	return err == nil
}

func parseCron(expr string) (cronSchedule, error) {
	expr = strings.TrimSpace(expr)
	if len(expr) > 128 {
		return cronSchedule{}, ErrInvalid
	}
	if preset, ok := cronPresets[expr]; ok {
		expr = preset
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return cronSchedule{}, ErrInvalid
	}
	var c cronSchedule
	var err error
	if c.minute, err = parseCronField(fields[0], 0, 59); err != nil {
		return cronSchedule{}, err
	}
	if c.hour, err = parseCronField(fields[1], 0, 23); err != nil {
		return cronSchedule{}, err
	}
	if c.dom, err = parseCronField(fields[2], 1, 31); err != nil {
		return cronSchedule{}, err
	}
	if c.month, err = parseCronField(fields[3], 1, 12); err != nil {
		return cronSchedule{}, err
	}
	// Day-of-week accepts 0-7, where both 0 and 7 mean Sunday.
	if c.dow, err = parseCronField(fields[4], 0, 7); err != nil {
		return cronSchedule{}, err
	}
	if c.dow&(1<<7) != 0 {
		c.dow = (c.dow &^ (1 << 7)) | 1
	}
	c.domStar, c.dowStar = fields[2] == "*", fields[4] == "*"
	return c, nil
}

// parseCronField parses one field: "*", a single value, "a-b", "a,b,c",
// optionally with a "/step" suffix on any of them.
func parseCronField(field string, min, max int) (uint64, error) {
	var mask uint64
	for part := range strings.SplitSeq(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, ErrInvalid
		}
		base, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			v, err := strconv.Atoi(stepStr)
			if err != nil || v < 1 {
				return 0, ErrInvalid
			}
			step = v
		}
		lo, hi := min, max
		if base != "*" {
			var err error
			if a, b, ok := strings.Cut(base, "-"); ok {
				if lo, err = strconv.Atoi(a); err != nil {
					return 0, ErrInvalid
				}
				if hi, err = strconv.Atoi(b); err != nil {
					return 0, ErrInvalid
				}
			} else {
				if lo, err = strconv.Atoi(base); err != nil {
					return 0, ErrInvalid
				}
				hi = lo
			}
		}
		if lo < min || hi > max || lo > hi {
			return 0, ErrInvalid
		}
		for v := lo; v <= hi; v += step {
			mask |= 1 << uint(v)
		}
	}
	if mask == 0 {
		return 0, ErrInvalid
	}
	return mask, nil
}

// Next returns the first fire time strictly after the given time. ok is false
// when no match exists within the horizon (about five years).
func (c cronSchedule) Next(after time.Time) (time.Time, bool) {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.AddDate(5, 0, 1)
	for t.Before(limit) {
		year, month, day := t.Date()
		if c.month&(1<<uint(month)) == 0 {
			t = time.Date(year, month+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.dayMatches(t) {
			t = time.Date(year, month, day+1, 0, 0, 0, 0, loc)
			continue
		}
		if c.hour&(1<<uint(t.Hour())) == 0 {
			t = time.Date(year, month, day, t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if c.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

// dayMatches applies the standard cron rule: when both day fields are
// restricted, a day matches if either does; a bare "*" means "any day".
func (c cronSchedule) dayMatches(t time.Time) bool {
	dom := c.dom&(1<<uint(t.Day())) != 0
	dow := c.dow&(1<<uint(int(t.Weekday()))) != 0
	switch {
	case c.domStar && c.dowStar:
		return true
	case c.domStar:
		return dow
	case c.dowStar:
		return dom
	default:
		return dom || dow
	}
}
