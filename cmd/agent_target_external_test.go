package cmd

import (
	"net/http"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	extAgentPath = "/api/v1/agents/testaccount/ext-agent"
	extAgentUID  = "4329952d-9f5e-4c1a-8f43-2b8f1c7d6e01"
)

var deploymentNotFound = opsReply{http.StatusNotFound, map[string]any{"error": "deployment not found"}}

var extAgentRecord = map[string]any{
	"account": "testaccount", "name": "ext-agent", "uid": extAgentUID,
	"agent_type": "external", "last_trace_at": "2026-12-20T10:00:00Z", "versions": []any{},
}

// setupExternalAgentServer serves the account's one deployment (my-agent),
// the external agent ext-agent, and replies.
func setupExternalAgentServer(t *testing.T, replies map[string]opsReply) *[]opsRequest {
	t.Helper()
	all := map[string]opsReply{"GET " + extAgentPath: {http.StatusOK, extAgentRecord}}
	for k, v := range replies {
		all[k] = v
	}
	got := setupAgentOpsServer(t, all)
	evalServerURLOverride = agentServerURLOverride
	t.Cleanup(func() { evalServerURLOverride = "" })
	return got
}

func paths(reqs []opsRequest) []string {
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.Method + " " + r.Path
	}
	return out
}

func TestResolveAgentTargetFindsAnExternalAgent(t *testing.T) {
	hostedDraft := map[string]any{"account": "testaccount", "name": "draft", "agent_type": "hosted"}
	cases := []struct {
		name     string
		flag     string
		value    string
		replies  map[string]opsReply
		wantExt  bool
		wantErr  error
		wantReqs []string
	}{
		{
			name: "by name", flag: "name", value: "ext-agent", wantExt: true,
			wantReqs: []string{"GET " + extAgentPath},
		},
		{
			name: "by uid", flag: "id", value: extAgentUID, wantExt: true,
			replies: map[string]opsReply{
				"GET /api/v1/deployments/" + extAgentUID: deploymentNotFound,
				"GET /api/v1/agents/testaccount": {http.StatusOK, map[string]any{"agents": []any{
					map[string]any{"name": "my-agent", "agent_type": "hosted", "uid": "5a1d0c6e-0000-4000-8000-000000000001"},
					extAgentRecord,
				}}},
			},
			wantReqs: []string{"GET /api/v1/deployments/" + extAgentUID, "GET /api/v1/agents/testaccount"},
		},
		{
			name: "a uid that fails with another status reads no agent list", flag: "id", value: extAgentUID,
			replies:  map[string]opsReply{"GET /api/v1/deployments/" + extAgentUID: {http.StatusInternalServerError, map[string]any{"error": "boom"}}},
			wantErr:  errAgentDeploymentNotFoundForID(extAgentUID),
			wantReqs: []string{"GET /api/v1/deployments/" + extAgentUID},
		},
		{
			name: "a failed agent list is the error", flag: "id", value: extAgentUID,
			replies: map[string]opsReply{
				"GET /api/v1/deployments/" + extAgentUID: deploymentNotFound,
				"GET /api/v1/agents/testaccount":         {http.StatusInternalServerError, map[string]any{"error": "list failed"}},
			},
			wantErr:  &apiError{},
			wantReqs: []string{"GET /api/v1/deployments/" + extAgentUID, "GET /api/v1/agents/testaccount"},
		},
		{
			name: "a hosted agent with no deployment keeps the not-found error", flag: "name", value: "draft",
			replies:  map[string]opsReply{"GET /api/v1/agents/testaccount/draft": {http.StatusOK, hostedDraft}},
			wantErr:  errAgentDeploymentNotFound("draft"),
			wantReqs: []string{"GET /api/v1/agents/testaccount/draft"},
		},
		{
			name: "no agent of that name", flag: "name", value: "nobody",
			replies:  map[string]opsReply{"GET /api/v1/agents/testaccount/nobody": {http.StatusNotFound, map[string]any{"error": "agent not found"}}},
			wantErr:  errAgentDeploymentNotFound("nobody"),
			wantReqs: []string{"GET /api/v1/agents/testaccount/nobody"},
		},
		{
			name: "a deployment ID that is not found reads no agent", flag: "id", value: "zzz-zzz-zzz",
			wantErr:  errAgentDeploymentNotFoundForID("zzz-zzz-zzz"),
			wantReqs: []string{"GET /api/v1/deployments/zzz-zzz-zzz"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupExternalAgentServer(t, tc.replies)
			cmd := &cobra.Command{}
			registerAgentTargetFlags(cmd)
			require.NoError(t, cmd.Flags().Set(tc.flag, tc.value))

			at := AccountToken{Account: "testaccount", Token: "token"}
			dep, agent, err := resolveAgentOrExternal(cmd, at, false)
			assert.Nil(t, dep)
			if tc.wantExt {
				require.NoError(t, err)
				require.NotNil(t, agent)
				assert.Equal(t, "ext-agent", agent.Name)
				assert.Equal(t, extAgentUID, agent.UID)
			} else {
				assert.Nil(t, agent)
				require.Error(t, err)
				if _, isAPIError := tc.wantErr.(*apiError); isAPIError {
					var apiErr *apiError
					assert.ErrorAs(t, err, &apiErr)
				} else {
					assert.Equal(t, tc.wantErr.Error(), err.Error())
				}
			}
			assert.Equal(t, tc.wantReqs, paths(*got))

			// The deployment-only resolver turns the agent into the 'not run' error.
			*got = nil
			if tc.wantExt {
				_, err := resolveAgentTarget(cmd, at, false)
				assert.Equal(t, errExternalAgentNotRun("ext-agent").Error(), err.Error())
			}
		})
	}
}

func TestDeploymentCommandsRefuseAnExternalAgent(t *testing.T) {
	for _, cmd := range []*cobra.Command{agentEventsCmd, agentRestartCmd, agentRenameCmd, agentAccessSetCmd} {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			got := setupExternalAgentServer(t, nil)
			flags := map[string]string{"name": "ext-agent"}
			if cmd == agentAccessSetCmd {
				flags["web"] = "anyone"
			}
			args := []string{}
			if cmd == agentRenameCmd {
				args = []string{"New name"}
			}
			_, err := runAgentOp(t, cmd, flags, args...)
			require.Error(t, err)
			assert.Equal(t, errExternalAgentNotRun("ext-agent").Error(), err.Error())
			assert.Equal(t, []string{"GET " + extAgentPath}, paths(*got))
		})
	}
}

func TestAgentTraceReadsAnExternalAgent(t *testing.T) {
	traces := map[string]any{"traces": []any{map[string]any{
		"trace_id": "t-1", "name": "POST /api/chat", "latency_ms": 1200, "timestamp": "2026-12-20T10:00:00Z",
	}}, "total": 1, "limit": 50, "offset": 0}
	detail := map[string]any{"trace": map[string]any{"trace_id": "t-1", "name": "POST /api/chat"}, "observations": []any{}, "scores": []any{}, "in_dataset": true}
	evaluation := map[string]any{"evaluation": map[string]any{"status": "completed", "run": map[string]any{"id": "r", "status": "completed", "evaluators": []any{
		map[string]any{"key": "helpfulness", "status": "completed", "value": "pass"},
	}}}}

	t.Run("list", func(t *testing.T) {
		got := setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath + "/observability/traces": {http.StatusOK, traces}})
		out, err := runAgentOp(t, agentTraceCmd, map[string]string{"name": "ext-agent"})
		require.NoError(t, err)
		assert.Contains(t, out, "t-1")
		assert.Contains(t, out, "POST /api/chat")
		assert.Equal(t, []string{"GET " + extAgentPath, "GET " + extAgentPath + "/observability/traces"}, paths(*got))
		assert.Equal(t, "limit=50&offset=0", (*got)[1].Query)
	})

	t.Run("detail with its evaluation", func(t *testing.T) {
		got := setupExternalAgentServer(t, map[string]opsReply{
			"GET " + extAgentPath + "/observability/traces/t-1": {http.StatusOK, detail},
			"GET " + extAgentPath + "/evaluations/t-1":          {http.StatusOK, evaluation},
		})
		out, err := runAgentOp(t, agentTraceCmd, map[string]string{"name": "ext-agent", "trace-id": "t-1"})
		require.NoError(t, err)
		assert.Contains(t, out, "In dataset: yes")
		assert.Contains(t, out, "helpfulness: pass")
		assert.Equal(t, []string{
			"GET " + extAgentPath,
			"GET " + extAgentPath + "/observability/traces/t-1",
			"GET " + extAgentPath + "/evaluations/t-1",
		}, paths(*got))
	})

	t.Run("a trace that is not found", func(t *testing.T) {
		setupExternalAgentServer(t, map[string]opsReply{
			"GET " + extAgentPath + "/observability/traces/t-9": {http.StatusNotFound, map[string]any{"error": "trace not found"}},
		})
		_, err := runAgentOp(t, agentTraceCmd, map[string]string{"name": "ext-agent", "trace-id": "t-9"})
		require.Error(t, err)
		assert.Equal(t, errAgentTraceNotFound("t-9", "ext-agent").Error(), err.Error())
	})
}

func TestAgentUsageReadsAnExternalAgent(t *testing.T) {
	usage := map[string]any{
		"total_traces": 12, "last_trace_at": "2026-12-20T10:00:00Z",
		"request_series": append(make([]int, 29), 12), "token_series": append(make([]int, 29), 3400),
		"cost_series": append(make([]float64, 29), 0.42), "cost_usd": 0.42,
	}
	cases := []struct {
		name    string
		json    bool
		wantOut []string
		notOut  []string
	}{
		{name: "table", wantOut: []string{"ext-agent", msgUsageWindow(30), "Traces:    12", "3,400", msgUsageDollars(0.42)}, notOut: []string{"Compute"}},
		{name: "json is what the server sent", json: true, wantOut: []string{`"total_traces": 12`}, notOut: []string{"compute_cu_hours"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath + "/usage": {http.StatusOK, usage}})
			flags := map[string]string{"name": "ext-agent"}
			if tc.json {
				flags["json"] = "true"
			}
			out, err := runAgentOp(t, agentUsageCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []string{"GET " + extAgentPath, "GET " + extAgentPath + "/usage"}, paths(*got))
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
			for _, unwanted := range tc.notOut {
				assert.NotContains(t, out, unwanted)
			}
		})
	}
}

func TestAgentGetShowsAnExternalAgent(t *testing.T) {
	cases := []struct {
		name    string
		record  map[string]any
		json    bool
		wantOut []string
	}{
		{name: "with traces", record: extAgentRecord, wantOut: []string{"ext-agent", "Type:       external", "Last trace: 2026-12-20T10:00:00Z", extAgentUID, msgExternalAgentGetHint("ext-agent")}},
		{name: "waiting for its first trace", record: map[string]any{"account": "testaccount", "name": "ext-agent", "uid": extAgentUID, "agent_type": "external"}, wantOut: []string{msgExternalAgentWaitingForTrace()}},
		{name: "json", record: extAgentRecord, json: true, wantOut: []string{`"agent_type": "external"`, `"uid": "` + extAgentUID + `"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath: {http.StatusOK, tc.record}})
			flags := map[string]string{"name": "ext-agent"}
			if tc.json {
				flags["json"] = "true"
			}
			out, err := runAgentOp(t, agentGetCmd, flags)
			require.NoError(t, err)
			assert.Equal(t, []string{"GET " + extAgentPath}, paths(*got))
			for _, want := range tc.wantOut {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestAgentAccessGetShowsAnExternalAgentsMembers(t *testing.T) {
	accessPath := "/api/v1/authorization/resources/blueprint/" + extAgentUID + "/access"
	access := map[string]any{"resource_type": "blueprint", "resource_id": extAgentUID, "assignments": []any{
		map[string]any{"subject_type": "member", "subject_id": "user-1", "role": "editor", "source": "direct"},
		map[string]any{"subject_type": "group", "subject_id": "group-1", "desired_role": "viewer", "source": "direct"},
		map[string]any{"subject_type": "member", "subject_id": "user-2", "source": "direct"},
	}}
	got := setupExternalAgentServer(t, map[string]opsReply{"GET " + accessPath: {http.StatusOK, access}})
	out, err := runAgentOp(t, agentAccessGetCmd, map[string]string{"name": "ext-agent"})
	require.NoError(t, err)
	assert.Equal(t, []string{"GET " + extAgentPath, "GET " + accessPath}, paths(*got))
	for _, want := range []string{"Members of ext-agent", msgExternalAgentAccessNote(), "member=user-1", "editor", "group=group-1", msgAccessRolePending("viewer"), msgAccessRoleRemoving()} {
		assert.Contains(t, out, want)
	}
}

func TestAgentAlertsReadsAnExternalAgent(t *testing.T) {
	history := map[string]any{"firings": []any{
		map[string]any{"automation_id": "pol-2", "automation_name": "Agent quiet", "entity_id": extAgentUID, "status": "running", "fired_at": "2026-12-07T08:00:00Z"},
	}, "deployments": []any{}}
	got := setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath + "/alerts/history": {http.StatusOK, history}})
	out, err := runAgentOp(t, agentAlertsCmd, map[string]string{"name": "ext-agent"})
	require.NoError(t, err)
	assert.Equal(t, []string{"GET " + extAgentPath, "GET " + extAgentPath + "/alerts/history"}, paths(*got))
	assert.Contains(t, out, "Agent quiet")
	assert.Contains(t, out, "policy")
	assert.Contains(t, out, "running")
}

func TestEvalTargetTakesAnExternalAgentByName(t *testing.T) {
	setupExternalAgentServer(t, nil)
	cmd := &cobra.Command{}
	registerEvalTargetFlags(cmd)
	require.NoError(t, cmd.Flags().Set("name", "ext-agent"))
	target, err := resolveEvalTarget(cmd, AccountToken{Account: "testaccount", Token: "token"}, false)
	require.NoError(t, err)
	assert.True(t, target.external())
	assert.Equal(t, "ext-agent", target.Name)
}

func TestFindExternalAgentByUIDReadsEveryPage(t *testing.T) {
	var queries []string
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agents/testaccount":
			queries = append(queries, r.URL.RawQuery)
			if r.URL.Query().Get("offset") == "0" {
				jsonHandler(http.StatusOK, map[string]any{"has_more": true, "agents": []any{
					map[string]any{"name": "my-agent", "agent_type": "hosted"},
				}})(w, r)
				return
			}
			jsonHandler(http.StatusOK, map[string]any{"has_more": false, "agents": []any{extAgentRecord}})(w, r)
		default:
			jsonHandler(http.StatusNotImplemented, map[string]any{"error": "unexpected request"})(w, r)
		}
	}))

	agent, err := findExternalAgentByUID(t.Context(), AccountToken{Account: "testaccount", Token: "token"}, extAgentUID, false)
	require.NoError(t, err)
	require.NotNil(t, agent)
	assert.Equal(t, "ext-agent", agent.Name)
	assert.Equal(t, []string{"limit=100&offset=0", "limit=100&offset=1"}, queries)
}

func TestAgentAlertsFallsBackToTheDeploymentRoute(t *testing.T) {
	got := setupAgentOpsServer(t, map[string]opsReply{
		"GET " + opsAgent + "/alerts/history": {http.StatusNotFound, map[string]any{"error": "agent not found"}},
		"GET " + opsDeployment + "/alerts/history": {http.StatusOK, map[string]any{"episodes": []any{
			map[string]any{"name": "oom", "title": "Out of memory", "severity": "warning", "workload": "agent", "firedAt": "2026-12-08T08:00:00Z", "resolvedAt": nil},
		}}},
	})
	out, err := runAgentOp(t, agentAlertsCmd, map[string]string{"name": "my-agent"})
	require.NoError(t, err)
	assert.Equal(t, []string{"GET " + opsAgent + "/alerts/history", "GET " + opsDeployment + "/alerts/history"}, paths(*got))
	assert.Equal(t, "deployment_id=dep-abc-123&window=168h0m0s", (*got)[0].Query)
	assert.Equal(t, "window=168h0m0s", (*got)[1].Query)
	assert.Contains(t, out, "Out of memory")
	assert.Contains(t, out, "health")
}

func TestAgentAccessGetNeedsTheAgentUID(t *testing.T) {
	// Without the uid the access path would be .../blueprint//access, and its
	// 404 would say that the agent does not exist.
	noUID := map[string]any{"account": "testaccount", "name": "ext-agent", "agent_type": "external"}
	got := setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath: {http.StatusOK, noUID}})
	_, err := runAgentOp(t, agentAccessGetCmd, map[string]string{"name": "ext-agent"})
	require.Error(t, err)
	assert.Equal(t, errExternalAgentNoUID("ext-agent").Error(), err.Error())
	assert.Equal(t, []string{"GET " + extAgentPath}, paths(*got))
}

func TestEvalAgentTakesADraftWithNoBuild(t *testing.T) {
	// agent create makes a draft that is hosted until a key exists. It has no
	// build, so --agent takes it.
	draft := map[string]any{"account": "testaccount", "name": "ext-agent", "uid": extAgentUID, "agent_type": "hosted", "versions": []any{}}
	setupExternalAgentServer(t, map[string]opsReply{"GET " + extAgentPath: {http.StatusOK, draft}})
	cmd := &cobra.Command{}
	registerEvalTargetFlags(cmd)
	require.NoError(t, cmd.Flags().Set("agent", "ext-agent"))
	target, err := resolveEvalTarget(cmd, AccountToken{Account: "testaccount", Token: "token"}, false)
	require.NoError(t, err)
	assert.True(t, target.external())
}
