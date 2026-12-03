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

	count, err := strconv.ParseFloat(days, 64)
	if err != nil || math.IsNaN(count) || count < 0 || count > maxDurationDays || strings.HasPrefix(remainder, "+") || strings.HasPrefix(remainder, "-") {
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

// String and Type match pflag's duration flag, so GetDuration reads this one.
func (d *daysDuration) String() string { return time.Duration(*d).String() }
func (d *daysDuration) Type() string   { return "duration" }
