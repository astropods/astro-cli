package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"
)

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

// decodeLogs decodes a JSON log response.
func decodeLogs(body io.Reader) ([]logEntry, error) {
	var entries []logEntry
	if err := json.NewDecoder(body).Decode(&entries); err != nil {
		return nil, fmt.Errorf("failed to decode logs: %w", err)
	}
	return entries, nil
}

// printLogs prints each entry as a formatted line.
func printLogs(w io.Writer, entries []logEntry) {
	for _, e := range entries {
		ts, level, msg := e.parts()
		if ts != "" {
			fmt.Fprintf(w, "%s %s %s\n", ts, level, msg) //nolint:errcheck,gosec
		} else {
			fmt.Fprintf(w, "%s %s\n", level, msg) //nolint:errcheck,gosec
		}
	}
}

// logTimeSpan returns the earliest and latest timestamps that parse as RFC3339, or zeros if none does.
func logTimeSpan(entries []logEntry) (oldest, latest time.Time) {
	for _, e := range entries {
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil {
			continue
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
		if t.After(latest) {
			latest = t
		}
	}
	return oldest, latest
}

// logFetch reads the newest n lines before until (now when zero), oldest first.
type logFetch func(until time.Time, n int) ([]logEntry, error)

// logPages is what pageLogs read.
type logPages struct {
	// Entries are the newest lines in the window, oldest first.
	Entries []logEntry
	// More is set when the window may hold older lines than Entries.
	More bool
	// Skipped is an instant with at least a batch of lines, so some of its lines may be missing.
	Skipped time.Time
	// UntilIgnored is set when the server returned lines past until, which the Kubernetes fallback does.
	UntilIgnored bool
}

// pageLogs reads the newest limit lines before until, at most batch lines per request.
//
// Loki's end is exclusive, so each request ends 1ns past the previous batch's
// oldest line and the lines at that instant come back again; seen drops them.
// The step needs the server's full nanosecond timestamps; astro-server writes
// Loki's own time as RFC3339Nano. Every request asks for a full batch, so a batch
// that is all one instant means the instant holds at least a batch of lines, not
// that the limit was near. A short reply to a request for batch lines ends the
// window only once a request adds nothing new, in case the server caps lower.
func pageLogs(fetch logFetch, until time.Time, limit, batch int) (logPages, error) {
	var res logPages
	var pages [][]logEntry
	// seen counts the lines at the boundary instant already kept, by content.
	seen := map[logEntry]int{}
	n := min(limit, batch)
	total := 0
	for {
		entries, err := fetch(until, n)
		if err != nil {
			return res, err
		}
		oldest, latest := logTimeSpan(entries)
		if !until.IsZero() && latest.After(until) {
			res.UntilIgnored = true
			if len(pages) == 0 {
				pages = append(pages, entries)
			} else {
				res.More = true
			}
			break
		}
		fresh := make([]logEntry, 0, len(entries))
		for _, e := range entries {
			if seen[e] > 0 {
				seen[e]--
				continue
			}
			fresh = append(fresh, e)
		}
		pages = append(pages, fresh)
		total += len(fresh)
		if len(entries) < n && (n < batch || len(fresh) == 0) {
			break
		}
		if total >= limit || oldest.IsZero() {
			res.More = true
			break
		}
		if oldest.Equal(latest) {
			// The whole batch is one instant: skip the rest of it rather than read this batch forever.
			if len(entries) == n {
				res.Skipped = oldest
			}
			until = oldest
			clear(seen)
			continue
		}
		clear(seen)
		for _, e := range entries {
			if t, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && t.Equal(oldest) {
				seen[e]++
			}
		}
		until = oldest.Add(time.Nanosecond)
	}
	slices.Reverse(pages)
	res.Entries = slices.Concat(pages...)
	if extra := len(res.Entries) - limit; extra > 0 {
		res.Entries = res.Entries[extra:]
		res.More = true
	}
	return res, nil
}
