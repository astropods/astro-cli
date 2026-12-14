package cmd

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintLogEntry(t *testing.T) {
	cases := []struct {
		name  string
		entry logEntry
		want  string
	}{
		{"timestamp, level and message", logEntry{Timestamp: "2026-04-13T10:00:01Z", Level: "ERROR", Message: "connection failed"}, "2026-04-13T10:00:01Z ERROR connection failed\n"},
		{"an empty level prints as INFO", logEntry{Timestamp: "2026-04-13T10:00:00Z", Message: "no level set"}, "2026-04-13T10:00:00Z INFO no level set\n"},
		{"no timestamp omits it", logEntry{Level: "INFO", Message: "no timestamp"}, "INFO no timestamp\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			printLogEntry(&buf, tc.entry)
			assert.Equal(t, tc.want, buf.String())
		})
	}
}

func TestDecodeLogs(t *testing.T) {
	entries, err := decodeLogs(strings.NewReader(`[{"timestamp":"2026-04-13T10:00:00Z","level":"WARN","message":"retry"}]`))
	require.NoError(t, err)
	assert.Equal(t, []logEntry{{Timestamp: "2026-04-13T10:00:00Z", Level: "WARN", Message: "retry"}}, entries)

	_, err = decodeLogs(strings.NewReader(`not json`))
	require.Error(t, err)
}

func TestSpanOf(t *testing.T) {
	span := spanOf([]logEntry{
		{Timestamp: "2026-04-13T10:00:00.25Z"},
		{Timestamp: ""},
		{Timestamp: "2026-04-13T12:00:00+02:00"},
		{Timestamp: "2026-04-13T10:30:00Z"},
		{Timestamp: "2026-04-13T09:59:00Z"},
	})
	assert.True(t, span.Oldest.Equal(time.Date(2026, 4, 13, 9, 59, 0, 0, time.UTC)), "oldest is %s", span.Oldest)
	assert.True(t, span.Latest.Equal(time.Date(2026, 4, 13, 10, 30, 0, 0, time.UTC)), "latest is %s", span.Latest)
	assert.Equal(t, logSpan{}, spanOf([]logEntry{{Timestamp: "soon"}}))
}

// fakeLogStore answers like the server's Loki path: the newest n lines before end, oldest first.
type fakeLogStore struct {
	lines []logEntry
	sizes []int
}

func (s *fakeLogStore) fetch(end time.Time, n int) ([]logEntry, error) {
	s.sizes = append(s.sizes, n)
	var before []logEntry
	for _, e := range s.lines {
		if t, _ := e.time(); end.IsZero() || t.Before(end) {
			before = append(before, e)
		}
	}
	if len(before) > n {
		before = before[len(before)-n:]
	}
	return before, nil
}

var pageBase = time.Date(2026, 4, 13, 10, 0, 0, 0, time.UTC)

func logAt(ms int, msg string) logEntry {
	return logEntry{Timestamp: pageBase.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano), Level: "INFO", Message: msg}
}

func logRun(from, to int) []logEntry {
	out := make([]logEntry, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, logAt(i, fmt.Sprintf("line %d", i)))
	}
	return out
}

func TestReadLogPages(t *testing.T) {
	tied := append(logRun(0, 3), logAt(3, "same"), logAt(3, "same"), logAt(3, "other"))
	tied = append(tied, logRun(4, 8)...)

	burst := logRun(0, 2)
	for range 6 {
		burst = append(burst, logAt(5, "burst"))
	}
	burst = append(burst, logRun(6, 8)...)
	burstRead := logRun(0, 2)
	for range 4 {
		burstRead = append(burstRead, logAt(5, "burst"))
	}
	burstRead = append(burstRead, logRun(6, 8)...)

	noTimes := make([]logEntry, 5)
	for i := range noTimes {
		noTimes[i] = logEntry{Message: fmt.Sprintf("untimed %d", i)}
	}

	cases := []struct {
		name      string
		lines     []logEntry
		limit     int
		batch     int
		want      []logEntry
		wantSizes []int
		capped    bool
		skipped   time.Time
	}{
		{name: "a short batch reads the window to its start", lines: logRun(0, 3), limit: 5, batch: 5, want: logRun(0, 3), wantSizes: []int{5}},
		{name: "a full batch at the limit is capped", lines: logRun(0, 8), limit: 5, batch: 5, want: logRun(3, 8), wantSizes: []int{5}, capped: true},
		{name: "batches meet at the oldest line without repeating it", lines: logRun(0, 8), limit: 7, batch: 5, want: logRun(1, 8), wantSizes: []int{5, 5}, capped: true},
		{name: "identical lines at the seam all survive", lines: tied, limit: 100, batch: 4, want: tied, wantSizes: []int{4, 4, 4, 4}},
		{name: "a batch at one instant is skipped past", lines: burst, limit: 100, batch: 4, want: burstRead, wantSizes: []int{4, 4, 4}, skipped: pageBase.Add(5 * time.Millisecond)},
		{name: "a full batch with no timestamp cannot page", lines: noTimes, limit: 10, batch: 5, want: noTimes, wantSizes: []int{5}, capped: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeLogStore{lines: tc.lines}
			got, err := readLogPages(store.fetch, time.Time{}, tc.limit, tc.batch)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Entries)
			assert.Equal(t, tc.capped, got.Capped, "capped")
			assert.True(t, tc.skipped.Equal(got.Skipped), "skipped %s, want %s", got.Skipped, tc.skipped)
			assert.False(t, got.Unpaged)
			assert.Equal(t, tc.wantSizes, store.sizes)
		})
	}
}

func TestReadLogPagesOnAClusterThatReadsNoWindow(t *testing.T) {
	tailOnly := func(time.Time, int) ([]logEntry, error) { return logRun(5, 10), nil }
	cases := []struct {
		name  string
		until time.Time
	}{
		{name: "a repeated tail stops paging and keeps the first batch"},
		{name: "a first batch past --until is kept", until: pageBase.Add(3 * time.Millisecond)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readLogPages(tailOnly, tc.until, 8, 5)
			require.NoError(t, err)
			assert.Equal(t, logRun(5, 10), got.Entries)
			assert.True(t, got.Unpaged)
			assert.False(t, got.Capped)
		})
	}
}
