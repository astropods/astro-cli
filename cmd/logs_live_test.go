//go:build livelogs

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestLiveLogsPaging checks the logs cursor against a real server: a paged walk
// of a fixed window must return exactly the lines of a reference read made of
// forward queries that each came back under their limit. It reports the
// pagination spec's performance parameters from the X-Astro-Logs-* headers.
//
// Run it against an account and deployment you may read:
//
//	ASTRO_ACCOUNT=<account> LIVE_LOGS_DEPLOYMENT=<id> LIVE_LOGS_WORKLOAD=<name> \
//	LIVE_LOGS_SINCE=<RFC3339> LIVE_LOGS_UNTIL=<RFC3339> [LIVE_LOGS_PAGE=500] \
//	go test -tags livelogs -run TestLiveLogsPaging -v ./cmd/
//
// A test binary may not read the sign-in a release build stored in the keychain;
// set ASTRO_ACCESS_TOKEN to an access token for the account then.
func TestLiveLogsPaging(t *testing.T) {
	dep, workload := os.Getenv("LIVE_LOGS_DEPLOYMENT"), os.Getenv("LIVE_LOGS_WORKLOAD")
	since, errSince := time.Parse(time.RFC3339, os.Getenv("LIVE_LOGS_SINCE"))
	until, errUntil := time.Parse(time.RFC3339, os.Getenv("LIVE_LOGS_UNTIL"))
	if dep == "" || workload == "" || errSince != nil || errUntil != nil {
		t.Skip("set LIVE_LOGS_DEPLOYMENT, LIVE_LOGS_WORKLOAD, LIVE_LOGS_SINCE and LIVE_LOGS_UNTIL")
	}
	page := 500
	if p, err := strconv.Atoi(os.Getenv("LIVE_LOGS_PAGE")); err == nil {
		page = p
	}
	ctx := context.Background()
	at, err := getCurrentAccountToken(ctx)
	require.NoError(t, err)

	// A plain request, since the measurement is in the response headers apiCall doesn't return.
	get := func(q url.Values) ([]byte, http.Header) {
		q.Set("workload", workload)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/deployments/%s/logs?%s", agentBaseURL(), url.PathEscape(dep), q.Encode()), nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+at.Token)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close() //nolint:errcheck
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
		return raw, resp.Header
	}

	// The reference reads forward, splitting any range whose reply reaches the limit.
	var reference []logEntry
	var read func(a, b time.Time)
	read = func(a, b time.Time) {
		raw, _ := get(url.Values{"since": {formatLogTime(a)}, "until": {formatLogTime(b)}, "direction": {"forward"}, "tailLines": {"5000"}})
		var entries []logEntry
		require.NoError(t, json.Unmarshal(raw, &entries))
		if len(entries) < 5000 {
			reference = append(reference, entries...)
			return
		}
		require.Greater(t, b.Sub(a), time.Nanosecond, "an instant holds 5000 lines or more, so no reference can be complete")
		mid := a.Add(b.Sub(a) / 2)
		read(a, mid)
		read(mid, b)
	}
	read(since, until)

	// pageStat is one page of the walk and what its headers measured, or -1 when a header is missing.
	type pageStat struct {
		entries          []logEntry
		queries, scanned int
		latency          time.Duration
	}
	header := func(h http.Header, name string) int {
		n, err := strconv.Atoi(h.Get(name))
		if err != nil {
			return -1
		}
		return n
	}
	var stats []pageStat
	cursor, ended := "", false
	for range 10_000 {
		q := url.Values{"paged": {"true"}, "tailLines": {strconv.Itoa(page)}}
		if cursor == "" {
			q.Set("since", formatLogTime(since))
			q.Set("until", formatLogTime(until))
		} else {
			q.Set("cursor", cursor)
		}
		start := time.Now()
		raw, h := get(q)
		latency := time.Since(start)
		reply, err := decodeLogsReply(raw)
		require.NoError(t, err)
		require.False(t, reply.Legacy, "the server answered with a bare array, so it predates paging")
		require.Empty(t, reply.SkippedAt, "an instant was too crowded to read, so the walk can't be exact")
		stats = append(stats, pageStat{entries: reply.Entries, queries: header(h, "X-Astro-Logs-Queries"), scanned: header(h, "X-Astro-Logs-Scanned"), latency: latency})
		if !reply.HasMore {
			ended = true
			break
		}
		require.NotEqual(t, cursor, reply.NextCursor, "C6: each page moves the cursor")
		cursor = reply.NextCursor
	}
	require.True(t, ended, "the walk didn't end within 10,000 pages")
	var walked []logEntry
	for i := len(stats) - 1; i >= 0; i-- {
		walked = append(walked, stats[i].entries...)
	}

	count := func(es []logEntry) map[logEntry]int {
		c := map[logEntry]int{}
		for _, e := range es {
			c[e]++
		}
		return c
	}
	require.Equal(t, count(reference), count(walked), "C1: the walk returns exactly the reference's lines")
	t.Logf("window %s to %s: %d lines, %d pages of %d", since.Format(time.RFC3339), until.Format(time.RFC3339), len(walked), len(stats), page)
	var queries []int
	var ratios []float64
	var latencies []time.Duration
	for i, st := range stats {
		latencies = append(latencies, st.latency)
		if i > 0 && st.queries >= 0 {
			queries = append(queries, st.queries)
		}
		if st.scanned >= 0 && len(st.entries) > 0 {
			ratios = append(ratios, float64(st.scanned)/float64(len(st.entries)))
		}
	}
	if len(queries) > 0 {
		slices.Sort(queries)
		t.Logf("P1 Loki queries per page after the first: median %d, p95 %d, max %d", queries[len(queries)/2], queries[len(queries)*95/100], queries[len(queries)-1])
	}
	if len(ratios) > 0 {
		slices.Sort(ratios)
		t.Logf("P2 lines scanned per line returned: median %.2f", ratios[len(ratios)/2])
	}
	slices.Sort(latencies)
	t.Logf("P4 page latency: p50 %s, max %s", latencies[len(latencies)/2], latencies[len(latencies)-1])
}
