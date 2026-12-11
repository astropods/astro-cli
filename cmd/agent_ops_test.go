package cmd

import (
	"net/http"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const opsDeployment = "/api/v1/deployments/dep-abc-123"

func TestAgentRename(t *testing.T) {
	got := setupAgentOpsServer(t, map[string]opsReply{
		"PATCH " + opsDeployment: {http.StatusOK, map[string]any{"display_name": "Support bot"}},
	})

	out, err := runAgentOp(t, agentRenameCmd, map[string]string{"name": "my-agent"}, "Support bot")
	require.NoError(t, err)

	assert.Equal(t, []opsRequest{{Method: http.MethodPatch, Path: opsDeployment, Body: map[string]any{"display_name": "Support bot"}}}, *got)
	assert.Contains(t, out, msgAgentRenamed("my-agent", "Support bot"))
}

func TestAgentCancel(t *testing.T) {
	cases := []struct {
		name    string
		reply   opsReply
		wantErr error
		wantOut string
	}{
		{name: "cancels a deploy in progress", reply: opsReply{http.StatusAccepted, map[string]any{"status": "failed"}}, wantOut: msgAgentCanceled("my-agent")},
		{name: "a 400 says nothing is deploying", reply: opsReply{http.StatusBadRequest, map[string]any{"error": "deployment is not deploying"}}, wantErr: errAgentNothingDeploying("my-agent")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"POST " + opsDeployment + "/cancel": tc.reply})
			out, err := runAgentOp(t, agentCancelCmd, map[string]string{"name": "my-agent"})
			assert.Equal(t, []opsRequest{{Method: http.MethodPost, Path: opsDeployment + "/cancel"}}, *got)
			if tc.wantErr != nil {
				require.Error(t, err)
				assert.Equal(t, tc.wantErr.Error(), err.Error())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, tc.wantOut)
		})
	}
}

func TestAgentEvents(t *testing.T) {
	events := map[string]any{"events": []any{map[string]any{
		"type": "Warning", "reason": "BackOff", "message": "Back-off restarting failed container",
		"object_kind": "Pod", "object_name": "my-agent-0", "count": 4,
		"last_timestamp": "2026-12-10T10:00:00Z", "title": "The agent keeps crashing",
	}}}
	cases := []struct {
		name    string
		reply   any
		json    bool
		wantOut []string
	}{
		{name: "table", reply: events, wantOut: []string{"LAST SEEN", "REASON", "2026-12-10T10:00:00Z", "Warning", "BackOff", "Pod/my-agent-0", "The agent keeps crashing"}},
		{name: "json", reply: events, json: true, wantOut: []string{`"reason": "BackOff"`, `"object_name": "my-agent-0"`}},
		{name: "none", reply: map[string]any{"events": []any{}}, wantOut: []string{msgAgentNoEvents("my-agent")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"GET " + opsDeployment + "/events": {http.StatusOK, tc.reply}})
			flags := map[string]string{"name": "my-agent"}
			if tc.json {
				flags["json"] = "true"
			}
			out, err := runAgentOp(t, agentEventsCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []opsRequest{{Method: http.MethodGet, Path: opsDeployment + "/events"}}, *got)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestAgentAlerts(t *testing.T) {
	history := map[string]any{"episodes": []any{
		map[string]any{"name": "crashloop", "title": "Container restarting", "severity": "critical", "workload": "agent", "firedAt": "2026-12-09T08:00:00Z", "resolvedAt": nil},
		map[string]any{"name": "oom", "title": "Out of memory", "severity": "warning", "workload": "agent", "firedAt": "2026-12-08T08:00:00Z", "resolvedAt": "2026-12-08T09:00:00Z"},
	}}
	cases := []struct {
		name      string
		window    string
		reply     any
		wantQuery string
		wantOut   []string
	}{
		{name: "defaults to seven days", reply: history, wantQuery: "window=168h0m0s", wantOut: []string{"FIRED", "Container restarting", "firing", "Out of memory", "2026-12-08T09:00:00Z"}},
		{name: "window in days", window: "2d", reply: history, wantQuery: "window=48h0m0s", wantOut: []string{"Container restarting"}},
		{name: "none", window: "24h", reply: map[string]any{"episodes": []any{}}, wantQuery: "window=24h0m0s", wantOut: []string{"No alerts fired on my-agent in the last 1d."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{"GET " + opsDeployment + "/alerts/history": {http.StatusOK, tc.reply}})
			flags := map[string]string{"name": "my-agent"}
			if tc.window != "" {
				flags["window"] = tc.window
			}
			out, err := runAgentOp(t, agentAlertsCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []opsRequest{{Method: http.MethodGet, Path: opsDeployment + "/alerts/history", Query: tc.wantQuery}}, *got)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestAgentOpsRequireATarget(t *testing.T) {
	cases := []struct {
		name string
		cmd  *cobra.Command
	}{
		{"rename", agentRenameCmd},
		{"deployment cancel", agentCancelCmd},
		{"events", agentEventsCmd},
		{"alerts", agentAlertsCmd},
		{"connections list", agentConnectionsListCmd},
		{"connections allow", agentConnectionsAllowCmd},
		{"connections revoke", agentConnectionsRevokeCmd},
		{"sandbox delete", sandboxDeleteCmd},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAgentOp(t, tc.cmd, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "at least one of the flags in the group [name id env] is required")
		})
	}
}

func TestAgentAlertsRefusesAWindowOutOfRange(t *testing.T) {
	cases := []struct {
		window string
		want   string
	}{
		{"0s", "0s"},
		{"-1d", "-24h"},
		{"31d", "31d"},
	}
	for _, tc := range cases {
		t.Run(tc.window, func(t *testing.T) {
			got := setupAgentOpsServer(t, nil)
			_, err := runAgentOp(t, agentAlertsCmd, map[string]string{"name": "my-agent", "window": tc.window})
			require.Error(t, err)
			assert.Equal(t, errAgentAlertsWindowOutOfRange(tc.want).Error(), err.Error())
			assert.Empty(t, *got)
		})
	}
}
