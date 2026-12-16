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

const logsSourceKubernetes = "kubernetes"

type logsReply struct {
	Entries    []logEntry `json:"entries"`
	HasMore    bool       `json:"has_more"`
	NextCursor string     `json:"next_cursor"`
	Source     string     `json:"source"`
	// Truncated is set when older lines in the window can't be paged to.
	Truncated bool     `json:"truncated"`
	SkippedAt []string `json:"skipped_at"`
	Legacy    bool     `json:"-"`
}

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

type logsFetch func(cursor string, n int) (logsReply, error)

type logsOutcome int

const (
	logsWhole logsOutcome = iota
	logsCapped
	logsSourceCannotPage
	logsServerCannotPage
)

type logPages struct {
	// Entries are the newest lines in the window, oldest first.
	Entries    []logEntry
	Outcome    logsOutcome
	Kubernetes bool
	Skipped    []string
}

const maxEmptyPages = 8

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
	sent := map[string]bool{}
	for {
		n := min(limit-total, page)
		sent[cursor] = true
		reply, err := fetch(cursor, n)
		if err != nil {
			return finish(logsCapped, err)
		}
		// An older server answering mid-deploy ignored the cursor, so its lines were already read.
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
		case reply.Legacy && reachesBefore(reply.Entries, w.Start):
			return finish(logsWhole, nil)
		case reply.Legacy && full && n == page:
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

func logsNote(outcome logsOutcome, lines int, w logWindow, kubernetes, atMax bool) string {
	switch {
	case outcome == logsCapped && lines == 0:
		return msgNoLogsRaiseLimit()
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

func reachesBefore(entries []logEntry, start time.Time) bool {
	return slices.ContainsFunc(entries, func(e logEntry) bool {
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		return err == nil && t.Before(start)
	})
}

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
