package cmd

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// maxDurationDays is a bound well inside time.Duration (about 106,751 days), so
// a day count never reaches the float-to-int conversion edge.
const maxDurationDays = 100000

// daysDuration is a duration flag that also accepts days ("7d", "1d12h"), which
// time.ParseDuration does not. A day is 24 hours.
type daysDuration time.Duration

func (d *daysDuration) Set(s string) error {
	negative := false
	rest := s
	if strings.HasPrefix(rest, "-") {
		negative, rest = true, rest[1:]
	} else if strings.HasPrefix(rest, "+") {
		rest = rest[1:]
	}

	days, remainder, hasDays := strings.Cut(rest, "d")
	if !hasDays {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return errInvalidDuration(s)
		}
		*d = daysDuration(parsed)
		return nil
	}

	if !isDecimal(days) || strings.HasPrefix(remainder, "+") || strings.HasPrefix(remainder, "-") {
		return errInvalidDuration(s)
	}
	count, err := strconv.ParseFloat(days, 64)
	if err != nil || count > maxDurationDays {
		return errInvalidDuration(s)
	}
	total := time.Duration(count * float64(24*time.Hour))
	if remainder != "" {
		extra, err := time.ParseDuration(remainder)
		if err != nil || extra > math.MaxInt64-total {
			return errInvalidDuration(s)
		}
		total += extra
	}
	if negative {
		total = -total
	}
	*d = daysDuration(total)
	return nil
}

// isDecimal reports whether s is a number in time.ParseDuration's syntax:
// digits with at most one decimal point, and at least one digit.
func isDecimal(s string) bool {
	digits, dots := 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '.':
			dots++
		default:
			return false
		}
	}
	return digits > 0 && dots <= 1
}

// String and Type match pflag's duration flag, so GetDuration reads this one.
func (d *daysDuration) String() string { return time.Duration(*d).String() }
func (d *daysDuration) Type() string   { return "duration" }

// parseLogsUntil reads an --until value: an RFC3339 timestamp, with or without
// a fraction, or a duration before now in --since's syntax.
func parseLogsUntil(value string, now time.Time) (time.Time, error) {
	at, ago, err := parseLogBound("until", value)
	if err != nil || !at.IsZero() {
		return at, err
	}
	if ago < 0 {
		return time.Time{}, errLogsUntilNegative(time.Duration(ago))
	}
	return now.Add(-time.Duration(ago)), nil
}

// parseLogBound reads a log window bound for the named flag: an RFC3339
// timestamp, returned as at, or a duration ago in daysDuration's syntax.
func parseLogBound(flag, value string) (at time.Time, ago daysDuration, err error) {
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t, 0, nil
	}
	if err := ago.Set(value); err != nil {
		if looksLikeDate(value) {
			return time.Time{}, 0, errRFC3339TimeFlag(flag, value)
		}
		return time.Time{}, 0, errLogBoundInvalid(flag, value)
	}
	return time.Time{}, ago, nil
}

// looksLikeDate reports whether s starts like an RFC3339 date, such as "2026-".
func looksLikeDate(s string) bool {
	if len(s) < 5 || s[4] != '-' {
		return false
	}
	for _, r := range s[:4] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// logSince is the --since flag: a duration ago or an RFC3339 timestamp.
type logSince struct {
	window daysDuration
	at     time.Time
}

func (s *logSince) Set(value string) error {
	at, window, err := parseLogBound("since", value)
	if err != nil {
		return err
	}
	*s = logSince{window: window, at: at}
	return nil
}

func (s *logSince) String() string {
	if !s.at.IsZero() {
		return formatLogTime(s.at)
	}
	return s.window.String()
}

func (s *logSince) Type() string { return "string" }
