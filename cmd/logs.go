package cmd

import (
	"bytes"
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

// logsSourceKubernetes is the source a page names when the cluster's fallback answered.
const logsSourceKubernetes = "kubernetes"

// logsReply is the server's answer to one logs request with paged=true.
type logsReply struct {
	Entries    []logEntry `json:"entries"`
	HasMore    bool       `json:"has_more"`
	NextCursor string     `json:"next_cursor"`
	// Source is "loki", or "kubernetes" for the fallback, which reads only the pod's current log.
	Source string `json:"source"`
	// Truncated is set when the source holds older lines in the window that it can't page to.
	Truncated bool `json:"truncated"`
	// SkippedAt are instants with more lines than one query returns, so some of their lines are missing.
	SkippedAt []string `json:"skipped_at"`
	// Legacy is set when the server answered with a bare array, as servers that predate paging do.
	Legacy bool `json:"-"`
}

// decodeLogsReply reads a paged reply, or the bare array an older server sends instead.
func decodeLogsReply(raw []byte) (logsReply, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '[' {
		var entries []logEntry
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return logsReply{}, fmt.Errorf("failed to decode logs: %w", err)
		}
		return logsReply{Entries: entries, Legacy: true}, nil
	}
	var reply logsReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return logsReply{}, fmt.Errorf("failed to decode logs: %w", err)
	}
	return reply, nil
}

// logsFetch reads up to n lines: the window's newest when cursor is empty, else the page cursor names.
type logsFetch func(cursor string, n int) (logsReply, error)

// logsOutcome is how a read ended, which decides the note it prints.
type logsOutcome int

const (
	// logsWhole read every line in the window.
	logsWhole logsOutcome = iota
	// logsCapped stopped at the limit with older lines left in the window.
	logsCapped
	// logsSourceCannotPage reached the cluster's fallback, whose pod log holds older lines it can't page to.
	logsSourceCannotPage
	// logsServerCannotPage filled the one reply of a server that predates paging.
	logsServerCannotPage
)

// logPages is what readLogs read.
type logPages struct {
	// Entries are the newest lines in the window, oldest first.
	Entries []logEntry
	Outcome logsOutcome
	// Kubernetes is set when the cluster's fallback answered.
	Kubernetes bool
	// Skipped are instants the server could not read in full.
	Skipped []string
}

// maxEmptyPages is how many pages in a row may add no lines before a read stops.
const maxEmptyPages = 8

// readLogs reads the newest limit lines of window w, at most page lines per request, following
// the server's cursor. On an error after the first page, it returns the lines it read with the error.
func readLogs(fetch logsFetch, w logWindow, limit, page int) (logPages, error) {
	var res logPages
	var pages [][]logEntry
	total, cursor := 0, ""
	finish := func(outcome logsOutcome, err error) (logPages, error) {
		slices.Reverse(pages)
		res.Entries, res.Outcome = slices.Concat(pages...), outcome
		if extra := len(res.Entries) - limit; extra > 0 {
			res.Entries, res.Outcome = res.Entries[extra:], logsCapped
		}
		return res, err
	}
	empty := 0
	// sent is every cursor already sent, so a server whose cursors loop is caught, not only one that repeats.
	sent := map[string]bool{}
	for {
		n := min(limit-total, page)
		sent[cursor] = true
		reply, err := fetch(cursor, n)
		if err != nil {
			return finish(logsCapped, err)
		}
		// A bare array after the first page came from a server that predates paging, during a
		// deploy or rollback. It ignored the cursor, so its lines are ones already read.
		if reply.Legacy && cursor != "" {
			return finish(logsCapped, errLogsServerStoppedPaging())
		}
		entries := reply.Entries
		if reply.Legacy {
			entries = inWindow(entries, w)
		}
		pages = append(pages, entries)
		total += len(entries)
		res.Kubernetes = reply.Source == logsSourceKubernetes
		for _, at := range reply.SkippedAt {
			if !slices.Contains(res.Skipped, at) {
				res.Skipped = append(res.Skipped, at)
			}
		}
		full := len(reply.Entries) >= n
		empty++
		if len(reply.Entries) > 0 {
			empty = 0
		}
		switch {
		case reply.Legacy && full && (total < limit || n == page):
			return finish(logsServerCannotPage, nil)
		case reply.Legacy && full:
			return finish(logsCapped, nil)
		case reply.Legacy:
			return finish(logsWhole, nil)
		case reply.Truncated && (total < limit || n == page):
			return finish(logsSourceCannotPage, nil)
		case !reply.HasMore && !reply.Truncated:
			return finish(logsWhole, nil)
		case total >= limit:
			return finish(logsCapped, nil)
		case reply.NextCursor == "" || sent[reply.NextCursor]:
			return finish(logsCapped, errLogsPagingStalled())
		case empty >= maxEmptyPages:
			return finish(logsCapped, errLogsNoProgress(empty))
		}
		cursor = reply.NextCursor
	}
}

// logsNote is the one stderr note for a read that ended with outcome and printed lines lines, or "" for none.
func logsNote(outcome logsOutcome, lines int, w logWindow, kubernetes, atMax bool) string {
	switch {
	case outcome == logsCapped:
		return msgLogsCapped(lines, w, atMax)
	case outcome == logsServerCannotPage && lines == 0:
		return msgNoLogsServerCannotPage()
	case outcome == logsServerCannotPage:
		return msgLogsServerCannotPage(lines)
	case outcome == logsSourceCannotPage && lines > 0:
		return msgLogsCannotPage(lines)
	case lines > 0:
		return ""
	case kubernetes || outcome == logsSourceCannotPage:
		return msgNoLogsInPodLog()
	default:
		return msgNoLogsFound(w)
	}
}

// inWindow drops entries outside w, for an older server whose fallback ignores the window.
// An entry whose timestamp doesn't parse stays.
func inWindow(entries []logEntry, w logWindow) []logEntry {
	kept := entries[:0:0]
	for _, e := range entries {
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err == nil && (t.Before(w.Start) || !w.End.IsZero() && !t.Before(w.End)) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}
