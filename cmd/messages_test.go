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
	require.EqualError(t, errAgentRestartNotFound("agent", "coach"), `could not restart the "agent" component of coach — its pod was not found (it may have just been replaced); run the command again`)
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
			assert.Equal(t, tc.want, msgNoLogsFound(tc.window))
		})
	}
}

func TestMsgContainerRestartWarning(t *testing.T) {
	assert.Equal(t, "! app is waiting after 12 restarts: The container keeps crashing on startup. Earlier crashes may be missing from these logs.",
		msgContainerRestartWarning("app", "Waiting", 12, "The container keeps crashing on startup"))
	assert.Equal(t, "! app is waiting. Earlier crashes may be missing from these logs.", msgContainerRestartWarning("app", "Waiting", 0, ""))
}

func TestMsgLogsCapped(t *testing.T) {
	assert.Equal(t, "Showed the newest 500 lines, so older lines in the last 7d may be missing.", msgLogsCapped(500, 7*24*time.Hour))
	assert.Equal(t, "Showed the newest 500 lines, so older lines in the last 2h may be missing.", msgLogsCapped(500, 2*time.Hour))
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
