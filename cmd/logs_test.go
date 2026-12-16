package cmd

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/astropods/astro-cli/internal/envvar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintLogs(t *testing.T) {
	cases := []struct {
		name    string
		entries []logEntry
		want    string
	}{
		{name: "one line per entry", entries: []logEntry{{Timestamp: "2026-04-13T10:00:00Z", Level: "ERROR", Message: "connection failed"}, {Timestamp: "2026-04-13T10:00:01Z", Level: "WARN", Message: "retry attempt 1"}},
			want: "2026-04-13T10:00:00Z ERROR connection failed\n2026-04-13T10:00:01Z WARN retry attempt 1\n"},
		{name: "an empty level prints as INFO", entries: []logEntry{{Timestamp: "2026-04-13T10:00:00Z", Message: "no level set"}}, want: "2026-04-13T10:00:00Z INFO no level set\n"},
		{name: "no timestamp leaves it out", entries: []logEntry{{Level: "INFO", Message: "no timestamp"}}, want: "INFO no timestamp\n"},
		{name: "no entries print nothing, since the caller writes the empty hint to stderr", entries: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			printLogs(&buf, tc.entries)
			assert.Equal(t, tc.want, buf.String())
		})
	}
}

func TestDecodeLogsReply(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    logsReply
		wantErr bool
	}{
		{name: "a page", raw: `{"entries":[{"timestamp":"t","level":"info","message":"m"}],"has_more":true,"next_cursor":"c","source":"loki","truncated":true,"skipped_at":["s"]}`,
			want: logsReply{Entries: []logEntry{{Timestamp: "t", Level: "info", Message: "m"}}, HasMore: true, NextCursor: "c", Source: "loki", Truncated: true, SkippedAt: []string{"s"}}},
		{name: "an older server's bare array", raw: "  \n[{\"timestamp\":\"t\",\"level\":\"\",\"message\":\"m\"}]", want: logsReply{Entries: []logEntry{{Timestamp: "t", Message: "m"}}, Legacy: true}},
		{name: "not JSON", raw: `not json`, wantErr: true},
		{name: "a broken array", raw: `[{`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeLogsReply([]byte(tc.raw))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

type pagedServer struct {
	stored       []logEntry
	kubernetes   bool
	skippedAt    string
	skippedEvery bool
	stuck        bool
	cycle        bool
	// failOn and legacyOn count requests from 1.
	failOn   int
	legacyOn int
	asked    []int
}

var errPagedServer = errors.New("server returned status 502")

func (s *pagedServer) fetch(cursor string, n int) (logsReply, error) {
	s.asked = append(s.asked, n)
	if len(s.asked) == s.failOn {
		return logsReply{}, errPagedServer
	}
	end := len(s.stored)
	if cursor == "stuck" {
		end -= n
	} else if cursor != "" && !s.cycle {
		var err error
		if end, err = strconv.Atoi(cursor); err != nil {
			return logsReply{}, err
		}
	}
	if len(s.asked) == s.legacyOn {
		return logsReply{Entries: s.stored[max(0, len(s.stored)-n):], Legacy: true}, nil
	}
	start := max(0, end-n)
	reply := logsReply{Entries: s.stored[start:end], Source: "loki"}
	if (len(s.asked) == 1 || s.skippedEvery) && s.skippedAt != "" {
		reply.SkippedAt = []string{s.skippedAt}
	}
	switch {
	case s.kubernetes:
		reply.Source, reply.Truncated = logsSourceKubernetes, start > 0
	case start > 0:
		reply.HasMore, reply.NextCursor = true, strconv.Itoa(start)
		if s.stuck {
			reply.NextCursor = "stuck"
		}
		if s.cycle {
			reply.NextCursor = "cycle-a"
			if cursor == "cycle-a" {
				reply.NextCursor = "cycle-b"
			}
		}
	}
	return reply, nil
}

func entriesN(n int) []logEntry {
	entries := make([]logEntry, n)
	for i := range entries {
		entries[i] = logEntry{Timestamp: fmt.Sprintf("t%05d", i), Message: fmt.Sprintf("line %d", i)}
	}
	return entries
}

func TestReadLogs(t *testing.T) {
	stored := entriesN(25)
	cases := []struct {
		name         string
		server       pagedServer
		limit, page  int
		wantEntries  []logEntry
		wantOutcome  logsOutcome
		wantAsked    []int
		wantSkipped  []string
		wantK8s      bool
		wantErr      error
		wantErrStall bool
	}{
		{name: "one page reads a window that fits", server: pagedServer{stored: stored}, limit: 100, page: 50, wantEntries: stored, wantAsked: []int{50}},
		{name: "pages follow the cursor and the last asks only for what's left", server: pagedServer{stored: stored}, limit: 22, page: 10, wantEntries: stored[3:], wantOutcome: logsCapped, wantAsked: []int{10, 10, 2}},
		{name: "the window running out ends paging", server: pagedServer{stored: stored}, limit: 100, page: 10, wantEntries: stored, wantAsked: []int{10, 10, 10}},
		{name: "skipped instants are reported", server: pagedServer{stored: stored, skippedAt: "t00010"}, limit: 100, page: 50, wantEntries: stored, wantAsked: []int{50}, wantSkipped: []string{"t00010"}},
		{name: "a truncated fallback can't page", server: pagedServer{stored: stored, kubernetes: true}, limit: 100, page: 5, wantEntries: stored[20:], wantOutcome: logsSourceCannotPage, wantAsked: []int{5}, wantK8s: true},
		{name: "a whole fallback log has nothing older", server: pagedServer{stored: stored[:5], kubernetes: true}, limit: 100, page: 10, wantEntries: stored[:5], wantAsked: []int{10}, wantK8s: true},
		{name: "a truncated fallback at the limit is capped", server: pagedServer{stored: stored, kubernetes: true}, limit: 5, page: 10, wantEntries: stored[20:], wantOutcome: logsCapped, wantAsked: []int{5}, wantK8s: true},
		{name: "a truncated fallback that fills a page at the limit can't page", server: pagedServer{stored: stored, kubernetes: true}, limit: 5, page: 5, wantEntries: stored[20:], wantOutcome: logsSourceCannotPage, wantAsked: []int{5}, wantK8s: true},
		{name: "a cursor that doesn't move stops paging with an error", server: pagedServer{stored: stored, stuck: true}, limit: 100, page: 10, wantEntries: stored[5:], wantOutcome: logsCapped, wantAsked: []int{10, 10}, wantErrStall: true},
		{name: "cursors that loop stop paging with an error", server: pagedServer{stored: stored, cycle: true}, limit: 100, page: 10, wantEntries: slices.Concat(stored[15:], stored[15:], stored[15:]), wantOutcome: logsCapped, wantAsked: []int{10, 10, 10}, wantErrStall: true},
		{name: "an instant reported on several pages is named once", server: pagedServer{stored: stored, skippedAt: "t00010", skippedEvery: true}, limit: 100, page: 10, wantEntries: stored, wantAsked: []int{10, 10, 10}, wantSkipped: []string{"t00010"}},
		{name: "an older server answering a later page stops paging with an error", server: pagedServer{stored: stored, legacyOn: 2}, limit: 100, page: 10, wantEntries: stored[15:], wantOutcome: logsCapped, wantAsked: []int{10, 10}, wantErr: errLogsServerStoppedPaging()},
		{name: "a failure after the first page keeps the lines read", server: pagedServer{stored: stored, failOn: 2}, limit: 100, page: 10, wantEntries: stored[15:], wantOutcome: logsCapped, wantAsked: []int{10, 10}, wantErr: errPagedServer},
		{name: "a failure on the first page reads nothing", server: pagedServer{stored: stored, failOn: 1}, limit: 100, page: 10, wantOutcome: logsCapped, wantAsked: []int{10}, wantErr: errPagedServer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := readLogs(tc.server.fetch, logWindow{}, tc.limit, tc.page)
			switch {
			case tc.wantErrStall:
				require.EqualError(t, err, errLogsPagingStalled().Error())
			case tc.wantErr != nil:
				require.EqualError(t, err, tc.wantErr.Error())
			default:
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantEntries, res.Entries, "the newest lines, oldest first")
			assert.Equal(t, tc.wantOutcome, res.Outcome)
			assert.Equal(t, tc.wantAsked, tc.server.asked, "lines asked for per request")
			assert.Equal(t, tc.wantSkipped, res.Skipped)
			assert.Equal(t, tc.wantK8s, res.Kubernetes)
		})
	}
}

func TestReadLogs_StopsAfterEmptyPagesInARow(t *testing.T) {
	requests := 0
	res, err := readLogs(func(string, int) (logsReply, error) {
		requests++
		return logsReply{HasMore: true, NextCursor: strconv.Itoa(requests)}, nil
	}, logWindow{}, 10, 5)
	require.EqualError(t, err, errLogsNoProgress(maxEmptyPages).Error(), "empty pages with a moving cursor end at the limit")
	assert.Equal(t, maxEmptyPages, requests)
	assert.Empty(t, res.Entries)
}

func TestReadLogs_ShortPagesKeepGoing(t *testing.T) {
	requests := 0
	res, err := readLogs(func(string, int) (logsReply, error) {
		requests++
		return logsReply{Entries: []logEntry{{Message: strconv.Itoa(requests)}}, HasMore: requests < 40, NextCursor: strconv.Itoa(requests)}, nil
	}, logWindow{}, 500, 5000)
	require.NoError(t, err, "a moving cursor that adds lines is progress, however short its pages")
	assert.Equal(t, 40, requests)
	assert.Len(t, res.Entries, 40)
	assert.Equal(t, logsWhole, res.Outcome)
}

func TestReadLogs_AnOlderServersReplyIsJudgedAfterTheWindowFilter(t *testing.T) {
	w := logWindow{Start: time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC), End: time.Date(2026, 1, 2, 16, 0, 0, 0, time.UTC)}
	outside := []logEntry{{Timestamp: "2026-01-02T17:00:00Z", Message: "after"}, {Timestamp: "2026-01-02T17:00:01Z", Message: "after"}}
	inside := []logEntry{{Timestamp: "2026-01-02T15:30:00Z", Message: "in"}, {Timestamp: "2026-01-02T15:31:00Z", Message: "in"}}
	cases := []struct {
		name        string
		served      []logEntry
		limit       int
		page        int
		wantEntries []logEntry
		wantOutcome logsOutcome
	}{
		{name: "a full reply outside the window leaves nothing and can't page", served: outside, limit: 10, wantOutcome: logsServerCannotPage},
		{name: "a full reply partly outside the window can't page", served: append(slices.Clone(inside), outside...), limit: 10, wantEntries: inside, wantOutcome: logsServerCannotPage},
		{name: "a full page inside the window at the limit can't page", served: inside, limit: 2, wantEntries: inside, wantOutcome: logsServerCannotPage},
		{name: "a reply under a page that the window filter shortened can grow with a higher limit", served: append(slices.Clone(inside[:1]), outside[0]), limit: 2, page: 4, wantEntries: inside[:1], wantOutcome: logsCapped},
		{name: "a full reply that reaches back past the window's start read the whole window", served: []logEntry{{Timestamp: "2026-01-02T14:59:00Z", Message: "before"}, inside[0]}, limit: 10, wantEntries: inside[:1], wantOutcome: logsWhole},
		{name: "a reply past the window's start is still capped when it holds more than the limit", served: []logEntry{{Timestamp: "2026-01-02T14:59:00Z", Message: "before"}, inside[0], inside[1]}, limit: 1, wantEntries: inside[1:], wantOutcome: logsCapped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			page := cmp.Or(tc.page, 2)
			res, err := readLogs(func(string, int) (logsReply, error) { return logsReply{Entries: tc.served, Legacy: true}, nil }, w, tc.limit, page)
			require.NoError(t, err)
			assert.Equal(t, tc.wantEntries, res.Entries)
			assert.Equal(t, tc.wantOutcome, res.Outcome)
		})
	}
}

func TestInWindow(t *testing.T) {
	start := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	entries := []logEntry{
		{Timestamp: "2026-01-02T14:59:59.999999999Z", Message: "before"},
		{Timestamp: "2026-01-02T15:00:00Z", Message: "at start"},
		{Timestamp: "2026-01-02T16:00:00+01:00", Message: "at start, in another zone"},
		{Timestamp: "2026-01-02T15:30:00Z", Message: "inside"},
		{Timestamp: "2026-01-02T16:00:00Z", Message: "at end"},
		{Timestamp: "", Message: "no time"},
	}
	messages := func(es []logEntry) []string {
		var out []string
		for _, e := range es {
			out = append(out, e.Message)
		}
		return out
	}
	assert.Equal(t, []string{"at start", "at start, in another zone", "inside", "no time"}, messages(inWindow(entries, logWindow{Start: start, End: start.Add(time.Hour)})), "the start is in, the end is out")
	assert.Equal(t, []string{"at start", "at start, in another zone", "inside", "at end", "no time"}, messages(inWindow(entries, logWindow{Start: start})), "no end reads to now")
}

func TestReadLogs_AnOlderServerIsReadOnce(t *testing.T) {
	cases := []struct {
		name        string
		served      []logEntry
		limit       int
		wantEntries []logEntry
		wantOutcome logsOutcome
	}{
		{name: "a reply under the request is the whole window", served: entriesN(3), limit: 10, wantEntries: entriesN(3)},
		{name: "a full reply under the limit can't page", served: entriesN(4), limit: 10, wantEntries: entriesN(4), wantOutcome: logsServerCannotPage},
		{name: "a full reply at a limit under a page is capped", served: entriesN(3), limit: 3, wantEntries: entriesN(3), wantOutcome: logsCapped},
		{name: "a full page at the limit can't page, since a higher limit asks for the same page", served: entriesN(4), limit: 4, wantEntries: entriesN(4), wantOutcome: logsServerCannotPage},
		{name: "a reply past the limit is trimmed to the newest", served: entriesN(12), limit: 10, wantEntries: entriesN(12)[2:], wantOutcome: logsCapped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			res, err := readLogs(func(string, int) (logsReply, error) {
				requests++
				return logsReply{Entries: tc.served, Legacy: true}, nil
			}, logWindow{}, tc.limit, 4)
			require.NoError(t, err)
			assert.Equal(t, 1, requests, "a server that can't page is asked once")
			assert.Equal(t, tc.wantEntries, res.Entries)
			assert.Equal(t, tc.wantOutcome, res.Outcome)
		})
	}
}

func TestLogsNote(t *testing.T) {
	w := logWindow{Start: time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC), Last: 2 * time.Hour}
	cases := []struct {
		name       string
		outcome    logsOutcome
		lines      int
		kubernetes bool
		atMax      bool
		want       string
	}{
		{name: "a whole window with lines needs no note", outcome: logsWhole, lines: 3, want: ""},
		{name: "an empty window names itself", outcome: logsWhole, want: msgNoLogsFound(w)},
		{name: "an empty fallback window names the pod log", outcome: logsWhole, kubernetes: true, want: msgNoLogsInPodLog()},
		{name: "a capped read suggests a higher limit", outcome: logsCapped, lines: 500, want: msgLogsCapped(500, w, false)},
		{name: "a capped read at the cap suggests the window", outcome: logsCapped, lines: 4000, atMax: true, want: msgLogsCapped(4000, w, true)},
		{name: "a fallback that can't page says so", outcome: logsSourceCannotPage, lines: 40, kubernetes: true, want: msgLogsCannotPage(40)},
		{name: "an empty fallback that can't page names the pod log", outcome: logsSourceCannotPage, kubernetes: true, want: msgNoLogsInPodLog()},
		{name: "an older server that can't page says so", outcome: logsServerCannotPage, lines: 4000, want: msgLogsServerCannotPage(4000)},
		{name: "an older server with nothing in the window says both", outcome: logsServerCannotPage, want: msgNoLogsServerCannotPage()},
		{name: "a capped read with nothing in the window says a higher limit reads further back", outcome: logsCapped, want: msgNoLogsRaiseLimit()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, logsNote(tc.outcome, tc.lines, w, tc.kubernetes, tc.atMax))
		})
	}
}

func TestAgentLogsLimitCap(t *testing.T) {
	assert.Equal(t, agentLogsMaxLines, agentLogsLimitCap())
	t.Setenv(envvar.Via, "mcp")
	assert.Equal(t, agentLogsPageLines, agentLogsLimitCap(), "under ast mcp, --limit stops at one page")
}
