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

const opsAgent = "/api/v1/agents/testaccount/my-agent"

func TestAgentAlerts(t *testing.T) {
	history := map[string]any{
		"firings": []any{
			map[string]any{"automation_id": "pol-1", "automation_name": "Error spike", "entity_id": "dep-abc-123", "subject": "Errors over 5%", "status": "succeeded", "fired_at": "2026-12-09T09:00:00Z", "ended_at": "2026-12-09T09:01:00Z"},
			map[string]any{"automation_id": "pol-2", "automation_name": "Agent quiet", "entity_id": "agent-uid-1", "status": "running", "fired_at": "2026-12-07T08:00:00Z"},
			map[string]any{"automation_id": "pol-3", "automation_name": "Other env policy", "entity_id": "dep-other", "status": "failed", "fired_at": "2026-12-06T08:00:00Z"},
		},
		"deployments": []any{
			map[string]any{"deployment_id": "dep-abc-123", "episodes": []any{
				map[string]any{"name": "crashloop", "title": "Container restarting", "severity": "critical", "workload": "agent", "firedAt": "2026-12-09T08:00:00Z", "resolvedAt": nil},
				map[string]any{"name": "oom", "title": "Out of memory", "severity": "warning", "workload": "agent", "firedAt": "2026-12-08T08:00:00Z", "resolvedAt": "2026-12-08T09:00:00Z"},
			}},
			map[string]any{"deployment_id": "dep-other", "episodes": []any{
				map[string]any{"name": "oom", "title": "Other env OOM", "severity": "warning", "workload": "agent", "firedAt": "2026-12-05T08:00:00Z", "resolvedAt": nil},
			}},
		},
	}
	agent := map[string]any{"account": "testaccount", "name": "my-agent", "uid": "agent-uid-1", "agent_type": "hosted"}
	empty := map[string]any{"firings": []any{}, "deployments": []any{}}
	cases := []struct {
		name      string
		window    string
		reply     any
		wantQuery string
		wantOut   []string
		notOut    []string
	}{
		{
			name: "defaults to seven days, and keeps the target deployment and the agent", reply: history, wantQuery: "window=168h0m0s",
			wantOut: []string{"FIRED", "TYPE", "Container restarting", "firing", "Out of memory", "2026-12-08T09:00:00Z", "Errors over 5%", "Error spike", "Agent quiet"},
			notOut:  []string{"Other env OOM", "Other env policy"},
		},
		{name: "window in days", window: "2d", reply: history, wantQuery: "window=48h0m0s", wantOut: []string{"Container restarting"}},
		{name: "none", window: "24h", reply: empty, wantQuery: "window=24h0m0s", wantOut: []string{"No alerts fired on my-agent in the last 1d."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupAgentOpsServer(t, map[string]opsReply{
				"GET " + opsAgent + "/alerts/history": {http.StatusOK, tc.reply},
				"GET " + opsAgent:                     {http.StatusOK, agent},
			})
			flags := map[string]string{"name": "my-agent"}
			if tc.window != "" {
				flags["window"] = tc.window
			}
			out, err := runAgentOp(t, agentAlertsCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []opsRequest{
				{Method: http.MethodGet, Path: opsAgent + "/alerts/history", Query: tc.wantQuery},
				{Method: http.MethodGet, Path: opsAgent},
			}, *got)
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
			for _, unwanted := range tc.notOut {
				assert.NotContains(t, out, unwanted)
			}
		})
	}
}

func TestAgentAlertsOrdersNewestFirst(t *testing.T) {
	rows := agentAlertHistoryResponse{
		Firings: []agentPolicyFiring{{AutomationName: "Policy", Status: "running", FiredAt: "2026-12-09T09:00:00Z"}},
		Deployments: []agentDeploymentAlertHistory{{DeploymentID: "d", Episodes: []deploymentAlertEpisode{
			{Name: "oom", FiredAt: "2026-12-08T08:00:00Z"},
			{Name: "crash", Title: "Crash", FiredAt: "2026-12-10T08:00:00Z"},
		}}},
	}.rows()
	require.Len(t, rows, 3)
	assert.Equal(t, []string{"Crash", "Policy", "oom"}, []string{rows[0].title, rows[1].title, rows[2].title})
	assert.Equal(t, "-", rows[1].severity)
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
