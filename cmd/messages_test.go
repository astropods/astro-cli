package cmd

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrAgentTargetMessages(t *testing.T) {
	require.EqualError(t, errAgentUnexpectedArgument("my-agent"), `unexpected argument "my-agent" — use --name or --id`)
	require.EqualError(t, errAgentDeploymentNotFoundForID("ze5-r2l-m16"), `no deployment found for ID "ze5-r2l-m16"`)
	require.EqualError(t, errAgentDeploymentNotFound("Pirate Parrot EU!"), `no deployment found for "Pirate Parrot EU!"`)
	require.EqualError(t, errNonNegativeIntFlag("limit"), "--limit must be zero or greater")
	require.EqualError(t, errPositiveIntFlag("limit"), "--limit must be greater than zero")
	require.EqualError(t, errRFC3339TimeFlag("start", "not-a-date"), `--start "not-a-date" is not a valid RFC3339 timestamp`)
	require.EqualError(t, errTraceStartAfterEnd(), "--start must be before --end")
	require.EqualError(t, errAgentTraceNotFound("abc123", "coach"), `no trace "abc123" found for "coach"`)
	require.EqualError(t, errAgentUnknownRestartComponent("collector"), `unknown component "collector" — must be: agent`)
	require.EqualError(t, errAgentNoComponent("agent", "coach"), `no "agent" component found for coach — use 'agent get --name coach' to see available components`)
	require.EqualError(t, errAgentNoRunningPod("agent", "coach"), `the "agent" component of coach has no running pod to restart — use 'agent get --name coach' to check its status`)
	require.Equal(t, msgNoTracesForAgent("coach"), "No traces found for coach")
	require.Equal(t, msgLoginPriorAccountUnavailable("acme-corp"), "  Note: previous account \"acme-corp\" is no longer available; using personal account.\n")
	require.EqualError(t, errLoginAccountsLoadEmpty(), "could not load your accounts from the server (empty response). Try again in a moment")
	require.Equal(t, msgAdapterSkipped("slack", "SLACK_BOT_TOKEN"),
		"⚠ slack adapter listed but SLACK_BOT_TOKEN not set, skipping (run 'ast-dev project configure' to add it)")
}

func TestErrBlueprintNameConflictNamesTheArchiveOnlyWhenArchived(t *testing.T) {
	require.EqualError(t, errBlueprintNameConflict("my-agent", "acme", false),
		"\"my-agent\" already exists in \"acme\"\n\n"+
			"To push under a different name, change name in astropods.yml, or run:\n  "+buildinfo.BinaryName+" push <new blueprint name>\n\n"+
			"If \"my-agent\" in \"acme\" is yours, push to it anyway with --yes")
	require.EqualError(t, errBlueprintNameConflict("my-agent", "acme", true),
		"\"my-agent\" already exists (archived) in \"acme\"\n\n"+
			"To push under a different name, change name in astropods.yml, or run:\n  "+buildinfo.BinaryName+" push <new blueprint name>\n\n"+
			"If \"my-agent\" in \"acme\" is yours, push to it anyway with --yes — this will restore it")
}

func TestErrBlueprintExistenceCheckFailedSuggestsRetryOnlyWhenRetrying(t *testing.T) {
	require.EqualError(t, errBlueprintExistenceCheckFailed("my-agent", "acme", &apiError{StatusCode: 403, Body: "forbidden"}),
		`could not check whether "my-agent" already exists in "acme", so the push stopped: server returned status 403: forbidden`,
		"a 403 fails the same way every time, so retrying is not useful advice")
	require.EqualError(t, errBlueprintExistenceCheckFailed("my-agent", "acme", &apiError{StatusCode: 500, Body: "boom"}),
		"could not check whether \"my-agent\" already exists in \"acme\", so the push stopped: server returned status 500: boom\nRetry the push")
	require.EqualError(t, errBlueprintExistenceCheckFailed("my-agent", "acme", errors.New("dial tcp: connection refused")),
		"could not check whether \"my-agent\" already exists in \"acme\", so the push stopped: dial tcp: connection refused\nRetry the push",
		"an unstructured error is a network failure, which can succeed on retry")
}

func TestPrintCanceledWritesDimCanceledLine(t *testing.T) {
	var buf bytes.Buffer
	printCanceled(&buf)
	require.Equal(t, colorDim+"Canceled."+colorReset+"\n", buf.String())
}

func TestFormatLogWindow(t *testing.T) {
	cases := []struct {
		window time.Duration
		want   string
	}{
		{15 * time.Minute, "15m"},
		{2 * time.Hour, "2h"},
		{24 * time.Hour, "1d"},
		{7 * 24 * time.Hour, "7d"},
		{36 * time.Hour, "36h"},
		{90 * time.Minute, "1h30m"},
		{45 * time.Second, "45s"},
		{time.Hour + 30*time.Second, "1h0m30s"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			assert.Equal(t, tc.want, formatLogWindow(tc.window))
		})
	}
}

func TestMsgNoLogsFound(t *testing.T) {
	cases := []struct {
		name   string
		window time.Duration
		want   string
	}{
		{"default window suggests a wider one", 15 * time.Minute, "No logs found in the last 15m. Widen the window with --since, for example --since 2h."},
		{"just under two hours still suggests 2h", 119 * time.Minute, "No logs found in the last 1h59m. Widen the window with --since, for example --since 2h."},
		{"two hours drops the example", 2 * time.Hour, "No logs found in the last 2h. Widen the window with --since."},
		{"just under a day still suggests a wider window", 23 * time.Hour, "No logs found in the last 23h. Widen the window with --since."},
		{"a day stops suggesting a wider window", 24 * time.Hour, "No logs found in the last 1d."},
		{"whole days read as days", 7 * 24 * time.Hour, "No logs found in the last 7d."},
		{"a month stops suggesting a wider window", 720 * time.Hour, "No logs found in the last 30d."},
		{"a partial day stays in hours", 36 * time.Hour, "No logs found in the last 36h."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, msgNoLogsFound(logWindow{Last: tc.window}))
		})
	}
}

func TestMsgNoLogsFound_FixedEnds(t *testing.T) {
	start := time.Date(2026, 1, 2, 12, 4, 5, 0, time.UTC)
	until := time.Date(2026, 1, 2, 15, 4, 5, 500_000_000, time.FixedZone("", 3600))
	assert.Equal(t, "No logs found from 2026-01-02T12:04:05Z to 2026-01-02T14:04:05.5Z. Widen the window with --since.", msgNoLogsFound(logWindow{Start: start, End: until}))
	assert.Equal(t, "No logs found from 2026-01-02T12:04:05Z to now. Widen the window with --since.", msgNoLogsFound(logWindow{Start: start}))
}

func TestMsgContainerRestartWarning(t *testing.T) {
	assert.Equal(t, "! app is waiting after 12 restarts: The container keeps crashing on startup. Earlier crashes may be missing from these logs.",
		msgContainerRestartWarning("app", "Waiting", 12, "The container keeps crashing on startup"))
	assert.Equal(t, "! app is waiting. Earlier crashes may be missing from these logs.", msgContainerRestartWarning("app", "Waiting", 0, ""))
}

func TestMsgLogsCapped(t *testing.T) {
	start := time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)
	until := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		name       string
		lastWindow time.Duration
		until      time.Time
		want       string
	}{
		{"a window back from now names its length", 7 * 24 * time.Hour, time.Time{}, "Showed the newest 500 lines, so older lines in the last 7d may be missing. Raise --limit to read more."},
		{"with --until it names the window's ends", 0, until, "Showed the newest 500 lines before 2026-01-02T15:00:00Z, so older lines since 2026-01-02T13:00:00Z may be missing. Raise --limit to read more."},
		{"a timestamp --since with no --until ends now", 0, time.Time{}, "Showed the newest 500 lines before now, so older lines since 2026-01-02T13:00:00Z may be missing. Raise --limit to read more."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, msgLogsCapped(500, logWindow{Start: start, End: tc.until, Last: tc.lastWindow}, false))
		})
	}
}

func TestMsgLogsCapped_AtTheMostLimitAllows(t *testing.T) {
	assert.Equal(t, "Showed the newest 50000 lines, so older lines in the last 7d may be missing. To read older lines, narrow the window with --since and --until.",
		msgLogsCapped(50000, logWindow{Last: 7 * 24 * time.Hour}, true), "a higher --limit would be refused, so the hint names --until")
}

func TestMsgMCPDescriptionWithDefault(t *testing.T) {
	assert.Equal(t, "How far back to read. Default 15m; omit it to use the default.", msgMCPDescriptionWithDefault("How far back to read", "15m"))
	assert.Equal(t, "How far back to read. Default 15m; omit it to use the default.", msgMCPDescriptionWithDefault("How far back to read.", "15m"))
}

func TestLogsPagingMessages(t *testing.T) {
	assert.Equal(t, "Showed the newest 4000 lines. This cluster keeps only the pod's current log, so older lines can't be read.", msgLogsCannotPage(4000))
	assert.Equal(t, "No logs found in the window. This cluster keeps only the pod's current log.", msgNoLogsInPodLog())
	assert.Equal(t, "No logs found in the window among the newest lines this server returned. It can't page logs, so older lines can't be read.", msgNoLogsServerCannotPage())
	assert.Equal(t, "No logs found in the window among the newest lines this server returned. Raise --limit to read further back.", msgNoLogsRaiseLimit())
	assert.Equal(t, "How many of the newest lines to print, up to 5000", msgLogsLimitUsage(5000))
	assert.EqualError(t, errLogsNoProgress(8), "the server returned 8 pages of logs in a row with no lines, so the CLI stopped; please report this")
	assert.Equal(t, "Showed the newest 5000 lines. This server can't page logs, so older lines can't be read.", msgLogsServerCannotPage(5000))
	assert.Equal(t, "Some lines at 2026-01-02T15:00:00.5Z are missing: more lines share that instant than one read returns.", msgLogsInstantSkipped("2026-01-02T15:00:00.5Z"))
	assert.EqualError(t, errLogsLimitOutOfRange(0, 50000), "--limit must be from 1 to 50000, got 0")
	assert.EqualError(t, errMCPInputAboveMax("limit", 5000), `input "limit" must be at most 5000`)
	assert.EqualError(t, errLogsPagingStalled(), "the server's logs cursor stopped moving back, so the CLI stopped; please report this")
	assert.EqualError(t, errLogsServerStoppedPaging(), "the server stopped paging partway through, which happens while it's being updated; try again in a few minutes")
	assert.EqualError(t, errLogsLimitWithTail(), "--limit cannot be used with --tail, which streams every new line")
}

func TestLogsUntilMessages(t *testing.T) {
	until := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	assert.EqualError(t, errLogTimeInvalid("until", "yesterday"), `--until "yesterday" is neither a duration such as 2h or 7d nor an RFC3339 timestamp such as 2026-01-02T15:04:05Z`)
	assert.EqualError(t, errLogsUntilNegative(-time.Hour), "--until must not be a negative duration, got -1h")
	assert.EqualError(t, errLogsUntilWithTail(), "--until cannot be used with --tail, which streams from now")
	assert.EqualError(t, errLogsUntilNotAfterSince(until.Add(time.Minute), until), "--until 2026-01-02T15:00:00Z is not after --since 2026-01-02T15:01:00Z. Use an earlier --since, or omit it to read the 15m before --until")
	assert.EqualError(t, errLogsSinceInFuture(until), "--since 2026-01-02T15:00:00Z is in the future")
	assert.EqualError(t, errLogsUntilInFuture(until), "--until 2026-01-02T15:00:00Z is in the future, so the 15m before it holds no logs yet")
	assert.EqualError(t, errLogTimeInvalid("since", "yesterday"), `--since "yesterday" is neither a duration such as 2h or 7d nor an RFC3339 timestamp such as 2026-01-02T15:04:05Z`)
}

func TestErrLogsSinceTooShort(t *testing.T) {
	cases := []struct {
		since time.Duration
		want  string
	}{
		{500 * time.Millisecond, "--since must be at least 1s, got 500ms"},
		{time.Nanosecond, "--since must be at least 1s, got 1ns"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			assert.EqualError(t, errLogsSinceTooShort(tc.since), tc.want)
		})
	}
}

func TestErrLogsSinceNotPositive(t *testing.T) {
	cases := []struct {
		since time.Duration
		want  string
	}{
		{0, "--since must be a positive duration, got 0s"},
		{-5 * time.Minute, "--since must be a positive duration, got -5m"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			assert.EqualError(t, errLogsSinceNotPositive(tc.since), tc.want)
		})
	}
}
