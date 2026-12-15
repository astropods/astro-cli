package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogTimeFlag(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantAgo time.Duration
		wantAt  time.Time
		wantErr error
	}{
		{name: "a duration", in: "2h", wantAgo: 2 * time.Hour},
		{name: "days", in: "7d", wantAgo: 7 * 24 * time.Hour},
		{name: "zero is now", in: "0s"},
		{name: "a negative duration parses, for the window to refuse", in: "-1h", wantAgo: -time.Hour},
		{name: "a timestamp", in: "2026-01-02T14:00:00Z", wantAt: time.Date(2026, 1, 2, 14, 0, 0, 0, time.UTC)},
		{name: "a printed line's timestamp with nanoseconds", in: "2026-01-02T14:00:00.123456789Z", wantAt: time.Date(2026, 1, 2, 14, 0, 0, 123456789, time.UTC)},
		{name: "a timestamp with an offset", in: "2026-01-02T16:00:00+02:00", wantAt: time.Date(2026, 1, 2, 14, 0, 0, 0, time.UTC)},
		{name: "empty unsets it", in: ""},
		{name: "a malformed timestamp", in: "2026-13-02T14:00:00Z", wantErr: errRFC3339TimeFlag("until", "2026-13-02T14:00:00Z")},
		{name: "a date with no time", in: "2026-01-02", wantErr: errRFC3339TimeFlag("until", "2026-01-02")},
		{name: "the zero time, which would read as unset", in: "0001-01-01T00:00:00Z", wantErr: errRFC3339TimeFlag("until", "0001-01-01T00:00:00Z")},
		{name: "neither", in: "yesterday", wantErr: errLogTimeInvalid("until", "yesterday")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := logTimeFlag{name: "until", ago: daysDuration(time.Minute)}
			err := f.Set(tc.in)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				assert.Equal(t, logTimeFlag{name: "until"}, f, "a value that doesn't parse leaves the flag unset")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, daysDuration(tc.wantAgo), f.ago)
			assert.True(t, tc.wantAt.Equal(f.at), "got %s, want %s", f.at, tc.wantAt)

			echoed := logTimeFlag{name: "until"}
			require.NoError(t, echoed.Set(f.String()), "String round-trips through Set")
			assert.Equal(t, f.ago, echoed.ago)
			assert.True(t, f.at.Equal(echoed.at))
		})
	}
}

func TestResolveLogWindow(t *testing.T) {
	now := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return time.Date(2026, 1, 2, h, 0, 0, 0, time.UTC) }
	cases := []struct {
		name         string
		since, until string // empty leaves the flag unset
		want         logWindow
		wantErr      error
	}{
		{name: "the default is the last 15m", want: logWindow{Start: now.Add(-15 * time.Minute), Last: 15 * time.Minute}},
		{name: "a --since duration is the last stretch", since: "2h", want: logWindow{Start: at(13), Last: 2 * time.Hour}},
		{name: "a --since time runs to now with fixed ends", since: "2026-01-02T12:00:00Z", want: logWindow{Start: at(12)}},
		{name: "--until alone counts the default back from it", until: "1h", want: logWindow{Start: at(14).Add(-15 * time.Minute), End: at(14)}},
		{name: "--until as a time", until: "2026-01-02T10:00:00Z", want: logWindow{Start: at(10).Add(-15 * time.Minute), End: at(10)}},
		{name: "both durations count back from now", since: "3h", until: "1h", want: logWindow{Start: at(12), End: at(14)}},
		{name: "both times", since: "2026-01-02T09:00:00Z", until: "2026-01-02T10:00:00Z", want: logWindow{Start: at(9), End: at(10)}},
		{name: "--until 0s ends now with a fixed end", since: "1h", until: "0s", want: logWindow{Start: at(14), End: now}},
		{name: "--since must be positive", since: "0s", wantErr: errLogsSinceNotPositive(0)},
		{name: "--since must be at least 1s", since: "500ms", wantErr: errLogsSinceTooShort(500 * time.Millisecond)},
		{name: "--until must not be a negative duration", until: "-1h", wantErr: errLogsUntilNegative(-time.Hour)},
		{name: "--since in the future", since: "2026-01-02T16:00:00Z", wantErr: errLogsSinceInFuture(at(16))},
		{name: "--until alone in the future names --until", until: "2027-01-02T15:00:00Z", wantErr: errLogsUntilInFuture(time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC))},
		{name: "a future --until with a past --since reads up to now", since: "1h", until: "2027-01-02T15:00:00Z", want: logWindow{Start: at(14), End: time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)}},
		{name: "--until not after --since", since: "2026-01-02T11:00:00Z", until: "2026-01-02T10:00:00Z", wantErr: errLogsUntilNotAfterSince(at(11), at(10))},
		{name: "a --since duration past --until", since: "1h", until: "2h", wantErr: errLogsUntilNotAfterSince(at(14), at(13))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			since := logTimeFlag{name: "since", ago: daysDuration(agentLogsDefaultWindow)}
			until := logTimeFlag{name: "until"}
			if tc.since != "" {
				require.NoError(t, since.Set(tc.since))
			}
			if tc.until != "" {
				require.NoError(t, until.Set(tc.until))
			}
			got, err := resolveLogWindow(&since, &until, tc.since != "", tc.until != "", now)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
			assert.True(t, tc.want.Start.Equal(got.Start), "start: got %s, want %s", got.Start, tc.want.Start)
			assert.True(t, tc.want.End.Equal(got.End), "end: got %s, want %s", got.End, tc.want.End)
			assert.Equal(t, tc.want.Last, got.Last)
		})
	}
}

func TestAgentLogsTimeFlagsNameThemselvesInErrors(t *testing.T) {
	for _, name := range []string{"since", "until"} {
		flag := agentLogsCmd.Flags().Lookup(name)
		require.NotNil(t, flag)
		before := flag.Value.String()
		require.EqualError(t, flag.Value.Set("yesterday"), errLogTimeInvalid(name, "yesterday").Error())
		require.NoError(t, flag.Value.Set(before))
	}
}

func TestAgentLogsMCPSchemaLeavesTheWindowDefaultOut(t *testing.T) {
	tool, err := buildMCPTool(agentLogsCmd, mcpPolicy{class: mcpRead, excludeFlags: []string{"tail"}})
	require.NoError(t, err)
	since := mcpSchema(t, tool).Properties["since"]
	require.NotNil(t, since)
	assert.Equal(t, "string", since.Type)
	assert.Nil(t, since.Default, "a client that fills in schema defaults would send --since and turn --until alone into an error")
	assert.Equal(t, msgMCPDescriptionWithDefault(agentLogsCmd.Flags().Lookup("since").Usage, "15m"), since.Description)
	assert.Equal(t, "time", agentLogsCmd.Flags().Lookup("until").Value.Type(), "help names both window flags' kind")
}
