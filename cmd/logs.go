package cmd

import (
	"encoding/json"
	"fmt"
	"io"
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

// logPage describes the lines printLogs printed, for the hints that follow them.
type logPage struct {
	Count int
	// Oldest is the earliest timestamp that parses as RFC3339, or zero if none does.
	Oldest time.Time
	// Latest is the latest timestamp that parses as RFC3339, or zero if none does.
	Latest time.Time
}

// printLogs decodes a JSON log response, prints each entry as a formatted line, and describes what it printed.
func printLogs(w io.Writer, body io.Reader) (logPage, error) {
	var entries []logEntry
	if err := json.NewDecoder(body).Decode(&entries); err != nil {
		return logPage{}, fmt.Errorf("failed to decode logs: %w", err)
	}
	page := logPage{Count: len(entries)}
	for _, e := range entries {
		ts, level, msg := e.parts()
		if ts != "" {
			fmt.Fprintf(w, "%s %s %s\n", ts, level, msg) //nolint:errcheck,gosec
		} else {
			fmt.Fprintf(w, "%s %s\n", level, msg) //nolint:errcheck,gosec
		}
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			continue
		}
		if page.Oldest.IsZero() || t.Before(page.Oldest) {
			page.Oldest = t
		}
		if t.After(page.Latest) {
			page.Latest = t
		}
	}
	return page, nil
}
