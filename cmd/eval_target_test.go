package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/buildinfo"
)

// serveExternalAgent records the request an external agent command makes and
// answers with status and body.
func serveExternalAgent(t *testing.T, status int, body any) (path *string, got *map[string]any) {
	t.Helper()
	var gotPath string
	var gotBody map[string]any
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		jsonHandler(status, body)(w, r)
	}))
	evalServerURLOverride = agentServerURLOverride
	t.Cleanup(func() { evalServerURLOverride = "" })
	return &gotPath, &gotBody
}

func setCmdFlag(t *testing.T, cmd *cobra.Command, name, value, reset string) {
	t.Helper()
	require.NoError(t, cmd.Flags().Set(name, value))
	t.Cleanup(func() { _ = cmd.Flags().Set(name, reset) })
}

func TestEvalTargetExternalAgent(t *testing.T) {
	cases := []struct {
		name     string
		cmd      *cobra.Command
		run      func(*cobra.Command, []string) error
		flags    map[string]string
		status   int
		body     any
		wantPath string
		wantBody map[string]any
		wantOut  string
	}{
		{name: "run queues the agent's traces without a deployment", cmd: evalRunCmd, run: runEvalRun,
			status: http.StatusAccepted, body: map[string]any{"enqueued_trace_ids": []string{"t1"}, "failed_trace_ids": []string{}},
			wantPath: "POST /api/v1/agents/testaccount/bot/evaluations",
			wantBody: map[string]any{"deployment_id": "", "include_outdated_runs": false},
			wantOut:  msgEvalRunQueued(1, 0, evalRunBatchLimit, "eval status --agent bot")},
		{name: "run one trace points at eval status", cmd: evalRunCmd, run: runEvalRun, flags: map[string]string{"trace-id": "t1"},
			status: http.StatusAccepted, body: map[string]any{"evaluation_run_id": "run-1", "status": "queued"},
			wantPath: "POST /api/v1/agents/testaccount/bot/evaluations/t1",
			wantBody: map[string]any{"deployment_id": ""},
			wantOut:  msgEvalRunTraceQueued("t1", "run-1", "queued", buildinfo.BinaryName+" eval status --agent bot")},
		{name: "status reads the agent's own summary", cmd: evalStatusCmd, run: runEvalStatus,
			status: http.StatusOK, body: map[string]any{"queued": 0, "in_progress": 0, "completed": 2, "failed": 0, "outdated_count": 0},
			wantPath: "GET /api/v1/agents/testaccount/bot/evaluations/summary", wantOut: "Evaluations for bot\n  Queued:       0\n  In progress:  0\n  Completed:    2\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotBody := serveExternalAgent(t, tc.status, tc.body)
			setCmdFlag(t, tc.cmd, "agent", "bot", "")
			for k, v := range tc.flags {
				setCmdFlag(t, tc.cmd, k, v, "")
			}
			buf := &bytes.Buffer{}
			tc.cmd.SetOut(buf)
			tc.cmd.SetContext(context.Background())

			require.NoError(t, tc.run(tc.cmd, nil))
			assert.Equal(t, tc.wantPath, *gotPath)
			if tc.wantBody != nil {
				assert.Equal(t, tc.wantBody, *gotBody)
			}
			assert.Contains(t, buf.String(), tc.wantOut)
		})
	}
}

func TestEvalReviewExternalAgent(t *testing.T) {
	var calls []string
	var review map[string]any
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			_ = json.NewDecoder(r.Body).Decode(&review)
			jsonHandler(http.StatusOK, map[string]any{"human_review": map[string]any{"evaluator_outputs": []any{map[string]any{"key": "helpful", "value": true}}}})(w, r)
			return
		}
		jsonHandler(http.StatusOK, map[string]any{"evaluation": map[string]any{"evaluation_ref": "preset/default-evaluation", "run": map[string]any{"id": "run-1"}}})(w, r)
	}))
	evalServerURLOverride = agentServerURLOverride
	t.Cleanup(func() { evalServerURLOverride = "" })
	setCmdFlag(t, evalReviewCmd, "agent", "bot", "")
	setCmdFlag(t, evalReviewCmd, "trace-id", "t1", "")
	require.NoError(t, evalReviewCmd.Flags().Set("set", "helpful=true"))
	t.Cleanup(func() { _ = evalReviewCmd.Flags().Lookup("set").Value.(pflag.SliceValue).Replace(nil) })
	evalReviewCmd.SetOut(&bytes.Buffer{})
	evalReviewCmd.SetContext(context.Background())

	require.NoError(t, runEvalReview(evalReviewCmd, nil))

	assert.Equal(t, []string{
		"GET /api/v1/agents/testaccount/bot",
		"GET /api/v1/agents/testaccount/bot/evaluations/t1",
		"PUT /api/v1/agents/testaccount/bot/evaluations/t1/human-review",
	}, calls)
	assert.NotContains(t, review, "deployment_id", "an external agent has no deployment")
	assert.Equal(t, "run-1", review["evaluation_run_id"])
}

func TestEvalTargetFlagsRejectMixedTargets(t *testing.T) {
	cases := []struct {
		args    []string
		wantErr bool
	}{
		{args: []string{}, wantErr: true},
		{args: []string{"--agent", "bot", "--name", "coach"}, wantErr: true},
		{args: []string{"--agent", "bot", "--id", "d1"}, wantErr: true},
		{args: []string{"--agent", "bot", "-b", "coach"}, wantErr: true},
		{args: []string{"--agent", "bot"}},
		{args: []string{"--name", "coach"}},
	}
	for _, tc := range cases {
		cmd := &cobra.Command{Use: "x", RunE: func(*cobra.Command, []string) error { return nil }}
		registerEvalTargetFlags(cmd)
		cmd.SetArgs(tc.args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if tc.wantErr {
			assert.Error(t, cmd.Execute(), "args %v", tc.args)
		} else {
			assert.NoError(t, cmd.Execute(), "args %v", tc.args)
		}
	}
}

func TestEvalTargetNotFoundNamesTheRightThing(t *testing.T) {
	assert.Equal(t, errExternalAgentNotFound("bot", "acme"), evalTarget{Name: "bot", Label: "bot"}.notFound("acme"))
	assert.Equal(t, errAgentDeploymentNotFound("coach-dev"), evalTarget{Name: "coach", DeploymentID: "d1", Label: "coach-dev"}.notFound("acme"))

	serveExternalAgent(t, http.StatusNotFound, map[string]any{"error": "not found"})
	setCmdFlag(t, evalStatusCmd, "agent", "bot", "")
	evalStatusCmd.SetOut(&bytes.Buffer{})
	evalStatusCmd.SetContext(context.Background())
	require.EqualError(t, runEvalStatus(evalStatusCmd, nil), errExternalAgentNotFound("bot", "testaccount").Error())
}

// serveAgentWithBlueprint serves an agent "coach" with one build, the account's
// deployments, and an empty evaluation summary for the agent routes.
func serveAgentWithBlueprint(t *testing.T, deployments []any) {
	t.Helper()
	setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/deployments":
			jsonHandler(http.StatusOK, map[string]any{"deployments": deployments, "count": len(deployments)})(w, r)
		case strings.HasSuffix(r.URL.Path, "/agents/testaccount/coach"):
			jsonHandler(http.StatusOK, map[string]any{"name": "coach", "versions": []any{map[string]any{"build_id": "b1"}}})(w, r)
		default:
			jsonHandler(http.StatusOK, map[string]any{})(w, r)
		}
	}))
	evalServerURLOverride = agentServerURLOverride
	t.Cleanup(func() { evalServerURLOverride = "" })
}

func TestEvalTargetAgentFlagOnAgentWithBlueprint(t *testing.T) {
	cases := []struct {
		name        string
		deployments []any
		wantErr     error
	}{
		{name: "not deployed", deployments: []any{map[string]any{"id": "d9", "name": "other"}}},
		{name: "deployed", deployments: []any{map[string]any{"id": "d1", "name": "coach"}}, wantErr: errAgentHasDeployment("coach")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			serveAgentWithBlueprint(t, tc.deployments)
			setCmdFlag(t, evalStatusCmd, "agent", "coach", "")
			evalStatusCmd.SetOut(&bytes.Buffer{})
			evalStatusCmd.SetContext(context.Background())
			err := runEvalStatus(evalStatusCmd, nil)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestEvalTargetAgentFlagRejectsBadNames(t *testing.T) {
	serveExternalAgent(t, http.StatusOK, map[string]any{"name": "coach", "versions": []any{}})
	evalStatusCmd.SetOut(&bytes.Buffer{})
	evalStatusCmd.SetContext(context.Background())

	setCmdFlag(t, evalStatusCmd, "agent", "a/b", "")
	require.ErrorContains(t, runEvalStatus(evalStatusCmd, nil), `agent name "a/b"`)
}
