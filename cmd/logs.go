package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// maxLogBatch is the most lines the server returns for one logs request.
const maxLogBatch = 5000

type logEntry struct {
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Message   string `json:"message"`
}

func (e *logEntry) parts() (ts, level, msg string) {
	level = e.Level
	if level == "" {
		level = "INFO"
	}
	return e.Timestamp, level, e.Message
}

// time reports false when the timestamp does not parse as RFC3339.
func (e *logEntry) time() (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, e.Timestamp)
	return t, err == nil
}

func printLogEntry(w io.Writer, e logEntry) {
	ts, level, msg := e.parts()
	if ts != "" {
		fmt.Fprintf(w, "%s %s %s\n", ts, level, msg) //nolint:errcheck,gosec
	} else {
		fmt.Fprintf(w, "%s %s\n", level, msg) //nolint:errcheck,gosec
	}
}

func decodeLogs(body io.Reader) ([]logEntry, error) {
	var entries []logEntry
	if err := json.NewDecoder(body).Decode(&entries); err != nil {
		return nil, fmt.Errorf("failed to decode logs: %w", err)
	}
	return entries, nil
}

// logSpan is the earliest and latest parseable timestamps in a batch, each zero if none parses.
type logSpan struct {
	Oldest time.Time
	Latest time.Time
}

func spanOf(entries []logEntry) logSpan {
	var s logSpan
	for i := range entries {
		t, ok := entries[i].time()
		if !ok {
			continue
		}
		if s.Oldest.IsZero() || t.Before(s.Oldest) {
			s.Oldest = t
		}
		if t.After(s.Latest) {
			s.Latest = t
		}
	}
	return s
}

// fetchLogs returns up to n of the newest lines before end, oldest first. A zero end means now.
type fetchLogs func(end time.Time, n int) ([]logEntry, error)

type logPages struct {
	// Entries are the newest lines in the window, oldest first.
	Entries []logEntry
	// Capped is set when older lines in the window may remain.
	Capped bool
	// Skipped is the latest instant whose lines were not all read, or zero.
	Skipped time.Time
	// Unpaged is set when the cluster returned lines past a batch's end, so it reads no window.
	Unpaged bool
}

// readLogPages reads backward from until in batches of up to maxBatch lines until it holds limit lines or the window ends.
func readLogPages(fetch fetchLogs, until time.Time, limit, maxBatch int) (logPages, error) {
	var res logPages
	var batches [][]logEntry
	total := 0
	size := min(limit, maxBatch)
	end := until
	var boundary time.Time
	var seen map[logEntry]int
	for total < limit {
		batch, err := fetch(end, size)
		if err != nil {
			return logPages{}, err
		}
		span := spanOf(batch)
		if !end.IsZero() && span.Latest.After(end) {
			res.Unpaged = true
			if total == 0 {
				batches = append(batches, batch)
				total = len(batch)
			}
			break
		}
		fresh := batch[:0:0]
		for _, e := range batch {
			if t, ok := e.time(); ok && t.Equal(boundary) && seen[e] > 0 {
				seen[e]--
				continue
			}
			fresh = append(fresh, e)
		}
		batches = append(batches, fresh)
		total += len(fresh)
		if len(batch) < size {
			break
		}
		if total >= limit || span.Oldest.IsZero() {
			res.Capped = true
			break
		}
		if !span.Oldest.Before(span.Latest) {
			if res.Skipped.IsZero() {
				res.Skipped = span.Oldest
			}
			end, boundary, seen = span.Oldest, time.Time{}, nil
			continue
		}
		end, boundary = span.Oldest.Add(time.Nanosecond), span.Oldest
		seen = map[logEntry]int{}
		for _, e := range batch {
			if t, ok := e.time(); ok && t.Equal(boundary) {
				seen[e]++
			}
		}
	}
	res.Entries = make([]logEntry, 0, total)
	for i := len(batches) - 1; i >= 0; i-- {
		res.Entries = append(res.Entries, batches[i]...)
	}
	if len(res.Entries) > limit {
		res.Entries = res.Entries[len(res.Entries)-limit:]
		res.Capped = true
	}
	return res, nil
}
