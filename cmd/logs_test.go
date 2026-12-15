package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintLogs_FormatsEntries(t *testing.T) {
	body := strings.NewReader(`[
		{"timestamp":"2026-04-13T10:00:00Z","level":"INFO","message":"agent started"},
		{"timestamp":"2026-04-13T10:00:01Z","level":"ERROR","message":"connection failed"},
		{"timestamp":"2026-04-13T10:00:02Z","level":"WARN","message":"retry attempt 1"}
	]`)

	var buf bytes.Buffer
	entries, err := decodeLogs(body)
	require.NoError(t, err)
	printLogs(&buf, entries)
	out := buf.String()

	if !strings.Contains(out, "2026-04-13T10:00:00Z INFO agent started") {
		t.Errorf("missing INFO line in output:\n%s", out)
	}
	if !strings.Contains(out, "2026-04-13T10:00:01Z ERROR connection failed") {
		t.Errorf("missing ERROR line in output:\n%s", out)
	}
	if !strings.Contains(out, "2026-04-13T10:00:02Z WARN retry attempt 1") {
		t.Errorf("missing WARN line in output:\n%s", out)
	}
}

func TestPrintLogs_EmptyLevelDefaultsToInfo(t *testing.T) {
	body := strings.NewReader(`[{"timestamp":"2026-04-13T10:00:00Z","level":"","message":"no level set"}]`)

	var buf bytes.Buffer
	entries, err := decodeLogs(body)
	require.NoError(t, err)
	printLogs(&buf, entries)

	if !strings.Contains(buf.String(), "INFO no level set") {
		t.Errorf("expected INFO fallback in output:\n%s", buf.String())
	}
}

func TestPrintLogs_NoTimestampOmitsIt(t *testing.T) {
	body := strings.NewReader(`[{"timestamp":"","level":"INFO","message":"no timestamp"}]`)

	var buf bytes.Buffer
	entries, err := decodeLogs(body)
	require.NoError(t, err)
	printLogs(&buf, entries)

	if !strings.Contains(buf.String(), "INFO no timestamp") {
		t.Errorf("expected line without timestamp in output:\n%s", buf.String())
	}
}

func TestPrintLogs_EmptyArrayPrintsNothing(t *testing.T) {
	var buf bytes.Buffer
	entries, err := decodeLogs(strings.NewReader(`[]`))
	require.NoError(t, err)
	printLogs(&buf, entries)
	assert.Empty(t, buf.String(), "the caller writes the empty-result hint to stderr")
}

func TestDecodeLogs_InvalidJSON(t *testing.T) {
	_, err := decodeLogs(strings.NewReader(`not json`))
	require.Error(t, err)
}

func TestLogTimeSpan(t *testing.T) {
	entries, err := decodeLogs(strings.NewReader(`[
		{"timestamp":"2026-04-13T10:00:00.25Z","level":"INFO","message":"first"},
		{"timestamp":"","level":"INFO","message":"no timestamp"},
		{"timestamp":"2026-04-13T12:00:00+02:00","level":"INFO","message":"in another zone"},
		{"timestamp":"2026-04-13T10:30:00Z","level":"INFO","message":"latest"},
		{"timestamp":"2026-04-13T09:59:00Z","level":"INFO","message":"oldest, out of order"}
	]`))
	require.NoError(t, err)
	oldest, latest := logTimeSpan(entries)
	assert.True(t, oldest.Equal(time.Date(2026, 4, 13, 9, 59, 0, 0, time.UTC)), "oldest is %s", oldest)
	assert.True(t, latest.Equal(time.Date(2026, 4, 13, 10, 30, 0, 0, time.UTC)), "latest is %s", latest)
}

var pageLogsBase = time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)

// logsAt builds one line per offset, in nanoseconds after pageLogsBase, numbered in order.
func logsAt(offsets ...int) []logEntry {
	entries := make([]logEntry, len(offsets))
	for i, ns := range offsets {
		entries[i] = logEntry{Timestamp: formatLogTime(pageLogsBase.Add(time.Duration(ns))), Message: fmt.Sprintf("line %d", i)}
	}
	return entries
}

// fakeLoki serves stored lines, oldest first, as Loki does: the newest n before
// an exclusive until. It shuffles lines that share an instant, since the server's
// sort doesn't keep their order.
func fakeLoki(stored []logEntry, rng *rand.Rand, requests *int) logFetch {
	return func(until time.Time, n int) ([]logEntry, error) {
		*requests++
		var before []logEntry
		for _, e := range stored {
			ts, _ := time.Parse(time.RFC3339, e.Timestamp)
			if until.IsZero() || ts.Before(until) {
				before = append(before, e)
			}
		}
		page := slices.Clone(before[max(0, len(before)-n):])
		for i := 0; i < len(page); {
			j := i
			for j < len(page) && page[j].Timestamp == page[i].Timestamp {
				j++
			}
			rng.Shuffle(j-i, func(a, b int) { page[i+a], page[i+b] = page[i+b], page[i+a] })
			i = j
		}
		return page, nil
	}
}

// inexactLoki is fakeLoki with prod Loki's edge: a reply cut short by n leaves
// out drop lines among the region lines just above its oldest, and returns the
// drop lines below the cut in their place.
func inexactLoki(stored []logEntry, rng *rand.Rand, requests *int, drop, region int) logFetch {
	exact := fakeLoki(stored, rng, requests)
	return func(until time.Time, n int) ([]logEntry, error) {
		wide, err := exact(until, n+drop)
		if err != nil || len(wide) < n+drop {
			*requests--
			return exact(until, n)
		}
		page := slices.Clone(wide)
		for range drop {
			i := 2*drop + rng.IntN(region)
			page = slices.Delete(page, i, i+1)
		}
		return page[len(page)-n:], nil
	}
}

func timestamps(entries []logEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Timestamp
	}
	return out
}

func TestPageLogs(t *testing.T) {
	ties := logsAt(0, 0, 1, 1, 1, 2, 3, 3, 3, 4, 5, 5, 6, 7, 7, 7, 8, 9, 9, 9, 10, 11, 11, 12)
	dupes := logsAt(0, 1, 2, 2, 2, 3)
	dupes[3].Message, dupes[4].Message = dupes[2].Message, dupes[2].Message
	burst := logsAt(0, 1, 2, 5, 5, 5, 5, 5, 5, 5, 5, 5, 6, 7)
	cases := []struct {
		name         string
		stored       []logEntry
		limit, batch int
		// cap is a lower per-request limit the server applies, or zero for none.
		cap          int
		wantCount    int
		wantMore     bool
		wantSkipped  time.Time
		wantRequests int
		// want is the lines expected when they aren't simply the newest stored.
		want []logEntry
	}{
		{name: "one batch that isn't full reads the whole window", stored: ties, limit: 500, batch: 1000, wantCount: len(ties), wantRequests: 1},
		{name: "a short reply to a full-size request is confirmed by one more", stored: ties, limit: 500, batch: 500, wantCount: len(ties), wantRequests: 2},
		{name: "a server that caps below the batch is paged at its cap", stored: ties, limit: 500, batch: 8, cap: 5, wantCount: len(ties)},
		{name: "a full batch at the limit stops and says there may be more", stored: ties, limit: 5, batch: 5, wantCount: 5, wantMore: true, wantRequests: 1},
		{name: "ties across batch ends are neither skipped nor repeated", stored: ties, limit: 500, batch: 4, wantCount: len(ties)},
		{name: "the limit holds when paging stops inside an instant", stored: ties, limit: 15, batch: 4, wantCount: 15, wantMore: true},
		{name: "lines trimmed after a short last batch still say there may be more", stored: logsAt(0, 1, 2, 3, 4, 5), limit: 5, batch: 4, wantCount: 5, wantMore: true, wantRequests: 2},
		{name: "identical lines at one instant all survive", stored: dupes, limit: 500, batch: 4, wantCount: len(dupes)},
		{name: "a batch that is all one instant is skipped past, not reread", stored: burst, limit: 500, batch: 4, wantCount: len(burst) - 5, wantSkipped: pageLogsBase.Add(5), want: slices.Concat(burst[:3], burst[3:5], burst[3:5], burst[12:])},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			fetch := fakeLoki(tc.stored, rand.New(rand.NewPCG(1, 2)), &requests)
			if tc.cap != 0 {
				uncapped := fetch
				fetch = func(until time.Time, n int) ([]logEntry, error) { return uncapped(until, min(n, tc.cap)) }
			}
			res, err := pageLogs(fetch, time.Time{}, tc.limit, tc.batch)
			require.NoError(t, err)
			want := tc.want
			if want == nil {
				want = tc.stored[len(tc.stored)-len(res.Entries):]
			}
			assert.Equal(t, timestamps(want), timestamps(res.Entries), "newest lines, oldest first")
			assert.Len(t, res.Entries, tc.wantCount)
			assert.Equal(t, tc.wantMore, res.More)
			assert.True(t, tc.wantSkipped.Equal(res.Skipped), "skipped %s", res.Skipped)
			assert.False(t, res.UntilIgnored)
			if tc.wantRequests != 0 {
				assert.Equal(t, tc.wantRequests, requests)
			}
			if tc.want == nil {
				assert.ElementsMatch(t, want, res.Entries, "every line once, even when the cut splits an instant's lines")
			}
		})
	}
}

// TestPageLogs_MatchesOneLargeRead checks random logs with heavy ties against a
// single read of the same size, for many seeds.
func TestPageLogs_MatchesOneLargeRead(t *testing.T) {
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 7))
		offsets := make([]int, 50+rng.IntN(200))
		for i := range offsets {
			offsets[i] = rng.IntN(len(offsets) / 3)
		}
		slices.Sort(offsets)
		stored := logsAt(offsets...)
		limit, batch := 1+rng.IntN(len(stored)+20), 8+rng.IntN(20)
		requests := 0
		res, err := pageLogs(fakeLoki(stored, rng, &requests), time.Time{}, limit, batch)
		require.NoError(t, err)
		if !res.Skipped.IsZero() {
			continue // more ties at one instant than a batch holds; covered above
		}
		want := stored[max(0, len(stored)-limit):]
		assert.Equal(t, timestamps(want), timestamps(res.Entries), "seed %d", seed)
		if limit < len(stored) {
			assert.True(t, res.More, "seed %d: lines beyond the limit exist", seed)
		}
		if limit > len(stored) {
			assert.ElementsMatch(t, want, res.Entries, "seed %d", seed)
			assert.False(t, res.More, "seed %d", seed)
		}
	}
}

// TestPageLogs_RecoversLokisInexactEdge checks the overlap against a server that
// leaves out lines near the oldest end of each truncated reply, as prod Loki does.
func TestPageLogs_RecoversLokisInexactEdge(t *testing.T) {
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 11))
		offsets := make([]int, 300+rng.IntN(300))
		for i := range offsets {
			offsets[i] = rng.IntN(len(offsets) * 2)
		}
		slices.Sort(offsets)
		stored := logsAt(offsets...)
		batch := 60 + rng.IntN(60)
		drop := 1 + rng.IntN(2)
		limit := 1 + rng.IntN(len(stored)+20)
		requests := 0
		res, err := pageLogs(inexactLoki(stored, rng, &requests, drop, batch/10-2*drop), time.Time{}, limit, batch)
		require.NoError(t, err)
		want := stored[max(0, len(stored)-limit):]
		assert.Equal(t, timestamps(want), timestamps(res.Entries), "seed %d", seed)
		if limit >= len(stored) {
			assert.ElementsMatch(t, want, res.Entries, "seed %d", seed)
		}
	}
}

func TestPageLogs_MovesPastAnInstantThatFillsAllButTheOverlap(t *testing.T) {
	offsets := []int{0, 1, 2, 3, 4, 5}
	for range 19 {
		offsets = append(offsets, 10)
	}
	for ns := 11; ns <= 20; ns++ {
		offsets = append(offsets, ns)
	}
	stored := logsAt(offsets...)
	requests := 0
	loki := fakeLoki(stored, rand.New(rand.NewPCG(3, 4)), &requests)
	fetch := func(until time.Time, n int) ([]logEntry, error) {
		require.Less(t, requests, 30, "paging must move back each request, not repeat one")
		return loki(until, n)
	}
	res, err := pageLogs(fetch, time.Time{}, 500, 20)
	require.NoError(t, err)
	assert.ElementsMatch(t, stored, res.Entries, "every line once, including all 19 at the crowded instant")
	assert.False(t, res.More)
}

// TestPageLogs_CrowdedInstants checks, over many seeds, an instant holding
// between a batch less the overlap and a full batch of lines, which the
// randomized tests above never build.
func TestPageLogs_CrowdedInstants(t *testing.T) {
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 13))
		batch := 20 + rng.IntN(40)
		overlap := batch / 10
		var offsets []int
		for range 20 + rng.IntN(100) {
			offsets = append(offsets, rng.IntN(1000))
		}
		at := rng.IntN(1000)
		for range batch - overlap + rng.IntN(overlap) {
			offsets = append(offsets, at)
		}
		slices.Sort(offsets)
		stored := logsAt(offsets...)
		requests := 0
		loki := fakeLoki(stored, rng, &requests)
		fetch := func(until time.Time, n int) ([]logEntry, error) {
			require.Less(t, requests, 200, "seed %d: paging must move back each request", seed)
			return loki(until, n)
		}
		res, err := pageLogs(fetch, time.Time{}, len(stored)+50, batch)
		require.NoError(t, err, "seed %d", seed)
		assert.ElementsMatch(t, stored, res.Entries, "seed %d", seed)
	}
}

func TestPageLogs_FallbackIgnoringUntilStops(t *testing.T) {
	newest := logsAt(10, 11, 12, 13)
	requests := 0
	ignoresUntil := func(time.Time, int) ([]logEntry, error) {
		requests++
		return newest, nil
	}
	res, err := pageLogs(ignoresUntil, time.Time{}, 100, 4)
	require.NoError(t, err)
	assert.Equal(t, newest, res.Entries, "the first batch prints; the repeat is dropped")
	assert.True(t, res.UntilIgnored)
	assert.True(t, res.More)
	assert.Equal(t, 2, requests)

	whole := logsAt(10, 11, 12)
	res, err = pageLogs(func(time.Time, int) ([]logEntry, error) { return whole, nil }, time.Time{}, 100, 4)
	require.NoError(t, err)
	assert.Equal(t, whole, res.Entries)
	assert.True(t, res.UntilIgnored, "the confirming request after a short batch meets the fallback")
	assert.False(t, res.More, "a short first batch was the whole log, so nothing older is missing")

	res, err = pageLogs(ignoresUntil, pageLogsBase.Add(13), 5, 100)
	require.NoError(t, err)
	assert.True(t, res.UntilIgnored, "a line at until is past Loki's exclusive end, so the fallback answered the only request")

	res, err = pageLogs(ignoresUntil, pageLogsBase, 100, 10)
	require.NoError(t, err)
	assert.Equal(t, newest, res.Entries)
	assert.True(t, res.UntilIgnored, "lines past a user's --until")
}

func TestPageLogs_FailureKeepsTheLinesAlreadyRead(t *testing.T) {
	stored := logsAt(seqOffsets(30)...)
	boom := errors.New("server returned status 502")
	cases := []struct {
		name     string
		failOn   int
		wantRead []logEntry
	}{
		{name: "a later batch's failure returns the earlier batches, less the inexact overlap", failOn: 2, wantRead: stored[12:]},
		{name: "a first batch's failure returns nothing", failOn: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			loki := fakeLoki(stored, rand.New(rand.NewPCG(5, 6)), &requests)
			fetch := func(until time.Time, n int) ([]logEntry, error) {
				if requests+1 == tc.failOn {
					return nil, boom
				}
				return loki(until, n)
			}
			res, err := pageLogs(fetch, time.Time{}, 100, 20)
			require.ErrorIs(t, err, boom)
			assert.ElementsMatch(t, tc.wantRead, res.Entries)
			assert.Equal(t, tc.wantRead != nil, res.More, "lines read before a failure say more may exist")
		})
	}
}

func seqOffsets(n int) []int {
	offsets := make([]int, n)
	for i := range offsets {
		offsets[i] = i
	}
	return offsets
}

func TestPageLogs_StopsWithoutTimestamps(t *testing.T) {
	noTimes := []logEntry{{Message: "a"}, {Message: "b"}}
	requests := 0
	res, err := pageLogs(func(time.Time, int) ([]logEntry, error) { requests++; return noTimes, nil }, time.Time{}, 100, 2)
	require.NoError(t, err)
	assert.Equal(t, noTimes, res.Entries)
	assert.True(t, res.More, "a full batch with no times can't be paged")
	assert.Equal(t, 1, requests)

	res, err = pageLogs(func(time.Time, int) ([]logEntry, error) { return noTimes, nil }, time.Time{}, 100, 4)
	require.NoError(t, err)
	assert.Equal(t, noTimes, res.Entries)
	assert.False(t, res.More, "a short batch with no times was the whole window")
}
