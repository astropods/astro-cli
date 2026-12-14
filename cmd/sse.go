package cmd

import (
	"bufio"
	"io"
	"strings"
)

// sseEvent is one Server-Sent Event as the server framed it.
type sseEvent struct {
	ID    string
	Event string
	Data  string
}

// readSSE calls fn with each event on r, in order, until r ends or fn returns
// an error. It follows the SSE framing rules: a blank line ends an event, data
// lines join with newlines, and a line that starts with a colon is a comment.
// An event without data is not passed on, nor is one cut off by the end of r.
func readSSE(r io.Reader, fn func(sseEvent) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	var ev sseEvent
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				ev.Data = strings.Join(data, "\n")
				if err := fn(ev); err != nil {
					return err
				}
			}
			ev, data = sseEvent{}, data[:0]
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "id":
			ev.ID = value
		case "event":
			ev.Event = value
		case "data":
			data = append(data, value)
		}
	}
	return scanner.Err()
}
