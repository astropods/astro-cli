package cmd

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// maxDurationDays keeps a day count inside what time.Duration can hold.
const maxDurationDays = float64(math.MaxInt64) / float64(24*time.Hour)

// daysDuration is a duration flag that also accepts days ("7d", "1d12h"), which
// time.ParseDuration does not. A day is 24 hours.
type daysDuration time.Duration

func (d *daysDuration) Set(s string) error {
	if before, after, found := strings.Cut(s, "d"); found {
		days, err := strconv.ParseFloat(before, 64)
		if err != nil || math.IsNaN(days) || math.Abs(days) > maxDurationDays {
			return errInvalidDuration(s)
		}
		parsed := time.Duration(days * float64(24*time.Hour))
		if after != "" {
			rest, err := time.ParseDuration(after)
			if err != nil {
				return errInvalidDuration(s)
			}
			parsed += rest
		}
		*d = daysDuration(parsed)
		return nil
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return errInvalidDuration(s)
	}
	*d = daysDuration(parsed)
	return nil
}

// String and Type match pflag's duration flag, so GetDuration reads this one.
func (d *daysDuration) String() string { return time.Duration(*d).String() }
func (d *daysDuration) Type() string   { return "duration" }
