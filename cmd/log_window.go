package cmd

import "time"

// logTimeFlag is the --since or --until flag: a duration before now, in
// daysDuration's syntax, or an RFC3339 time. An empty value unsets it.
type logTimeFlag struct {
	name string
	ago  daysDuration
	at   time.Time
}

func (f *logTimeFlag) Set(value string) error {
	f.ago, f.at = 0, time.Time{}
	if value == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		// A zero at means a duration, so the zero time itself can't be a value.
		if t.IsZero() {
			return errRFC3339TimeFlag(f.name, value)
		}
		f.at = t
		return nil
	}
	if err := f.ago.Set(value); err != nil {
		f.ago = 0
		if looksLikeDate(value) {
			return errRFC3339TimeFlag(f.name, value)
		}
		return errLogTimeInvalid(f.name, value)
	}
	return nil
}

func (f *logTimeFlag) String() string {
	switch {
	case !f.at.IsZero():
		return formatLogTime(f.at)
	case f.ago != 0:
		return f.ago.String()
	default:
		return ""
	}
}

// Type names the flag's kind in help and lets the MCP schema treat it apart from plain strings.
func (f *logTimeFlag) Type() string { return "time" }

// resolve returns the time the value names, counting a duration back from now.
func (f *logTimeFlag) resolve(now time.Time) time.Time {
	if !f.at.IsZero() {
		return f.at
	}
	return now.Add(-time.Duration(f.ago))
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

// logWindow is the time range ast agent logs reads.
type logWindow struct {
	Start time.Time
	// End is zero when the window ends now.
	End time.Time
	// Last is the window's length when it is the stretch before now, which messages call "the last" Last; otherwise zero.
	Last time.Duration
}

// resolveLogWindow builds the window from --since and --until. An unset --since
// holds its default duration, which counts back from --until when only --until is set.
func resolveLogWindow(since, until *logTimeFlag, sinceSet, untilSet bool, now time.Time) (logWindow, error) {
	length := time.Duration(since.ago)
	if since.at.IsZero() {
		if length <= 0 {
			return logWindow{}, errLogsSinceNotPositive(length)
		}
		if length < time.Second {
			return logWindow{}, errLogsSinceTooShort(length)
		}
	}
	var w logWindow
	if untilSet {
		if until.at.IsZero() && until.ago < 0 {
			return logWindow{}, errLogsUntilNegative(time.Duration(until.ago))
		}
		w.End = until.resolve(now)
	}
	switch {
	case !since.at.IsZero():
		w.Start = since.at
	case untilSet && !sinceSet:
		w.Start = w.End.Add(-length)
	default:
		w.Start = now.Add(-length)
	}
	switch {
	case !w.Start.Before(now) && untilSet && !sinceSet:
		return logWindow{}, errLogsUntilInFuture(w.End)
	case !w.Start.Before(now):
		return logWindow{}, errLogsSinceInFuture(w.Start)
	case !w.End.IsZero() && !w.Start.Before(w.End):
		return logWindow{}, errLogsUntilNotAfterSince(w.Start, w.End)
	}
	if since.at.IsZero() && w.End.IsZero() {
		w.Last = length
	}
	return w, nil
}
