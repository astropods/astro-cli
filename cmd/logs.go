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

// logCut returns the time of the line k places above the oldest, or the oldest time when fewer lines parse.
func logCut(entries []logEntry, k int) time.Time {
	times := make([]time.Time, 0, len(entries))
	for _, e := range entries {
		if t, err := time.Parse(time.RFC3339, e.Timestamp); err == nil {
			times = append(times, t)
		}
	}
	if len(times) == 0 {
		return time.Time{}
	}
	slices.SortFunc(times, time.Time.Compare)
	return times[min(k, len(times)-1)]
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
// Loki's end is exclusive, so each request ends 1ns past the cut it chose and
// the lines at that instant come back again; seen drops them. The step needs the
// server's full nanosecond timestamps; astro-server writes Loki's own time as
// RFC3339Nano.
//
// Loki's newest-n reply is not exact near its oldest line: on prod it left out up
// to about a hundred of the true newest lines there and returned older ones in
// their place. So each full batch drops its oldest overlap lines (a tenth of a
// batch) and the next request reads them again, and a request asks for overlap
// more lines than the limit needs. Every request asks for a full batch, so a batch
// that is all one instant means the instant holds at least a batch of lines, not
// that the limit was near. A short reply to a request for batch lines ends the
// window only once a request adds nothing new, in case the server caps lower.
func pageLogs(fetch logFetch, until time.Time, limit, batch int) (logPages, error) {
	var res logPages
	var pages [][]logEntry
	// seen counts the lines at the boundary instant already kept, by content.
	seen := map[logEntry]int{}
	overlap := batch / 10
	n := min(limit+overlap, batch)
	total := 0
	// held is the previous batch's oldest lines, which the next batch reads again.
	var held []logEntry
	var prevUntil time.Time
	// prevFull is whether the previous batch was full, so older lines may remain.
	prevFull := false
	// partial returns the lines read so far with err, for a failure after the first batch.
	// held is left out: it is Loki's inexact edge, which only the failed request would have fixed.
	partial := func(err error) (logPages, error) {
		if len(pages) == 0 {
			return logPages{}, err
		}
		res.More = true
		return finishLogPages(res, pages, limit), err
	}
	for requests := 0; ; requests++ {
		if requests > 0 && !prevUntil.IsZero() && !until.Before(prevUntil) {
			return partial(errLogsPagingStalled(until))
		}
		prevUntil = until
		entries, err := fetch(until, n)
		if err != nil {
			return partial(err)
		}
		oldest, latest := logTimeSpan(entries)
		// Loki's end is exclusive, so a line at or after until came from the Kubernetes fallback.
		if !until.IsZero() && !latest.Before(until) {
			res.UntilIgnored = true
			if len(pages) == 0 {
				pages = append(pages, entries)
			} else {
				pages = append(pages, held)
				res.More = prevFull
			}
			break
		}
		full := len(entries) == n
		prevFull = full
		cut := oldest
		if full {
			cut = logCut(entries, overlap)
		}
		fresh := make([]logEntry, 0, len(entries))
		held = nil
		for _, e := range entries {
			if seen[e] > 0 {
				seen[e]--
				continue
			}
			if t, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && t.Before(cut) {
				held = append(held, e)
				continue
			}
			fresh = append(fresh, e)
		}
		pages = append(pages, fresh)
		total += len(fresh)
		if !full && (n < batch || len(fresh) == 0) {
			break
		}
		if total >= limit || oldest.IsZero() {
			pages = append(pages, held)
			res.More = full || total >= limit
			break
		}
		if oldest.Equal(latest) {
			// The whole batch is one instant: skip the rest of it rather than read this batch forever.
			if full {
				res.Skipped = oldest
			}
			until = oldest
			clear(seen)
			continue
		}
		clear(seen)
		if cut.Equal(latest) {
			// Older lines came back too, so this batch holds every line at cut.
			until = cut
			continue
		}
		for _, e := range entries {
			if t, err := time.Parse(time.RFC3339, e.Timestamp); err == nil && t.Equal(cut) {
				seen[e]++
			}
		}
		until = cut.Add(time.Nanosecond)
	}
	return finishLogPages(res, pages, limit), nil
}

// finishLogPages joins pages, which run newest first, into oldest-first Entries trimmed to limit.
func finishLogPages(res logPages, pages [][]logEntry, limit int) logPages {
	pages = slices.Clone(pages)
	slices.Reverse(pages)
	res.Entries = slices.Concat(pages...)
	if extra := len(res.Entries) - limit; extra > 0 {
		res.Entries = res.Entries[extra:]
		res.More = true
	}
	return res
}
