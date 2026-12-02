package cmd

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIngestionJobsFromWorkloads(t *testing.T) {
	cases := []struct {
		name      string
		workloads []workloadDetail
		manual    []string
		want      []ingestionJob
	}{
		{
			name: "only ingestion components, sorted by name",
			workloads: []workloadDetail{
				{Component: "agent", Name: "my-agent"},
				{Component: "ingestion-metrics_rollup", Name: "my-agent-ingestion-metrics-rollup", Schedule: "0 9 * * 1"},
				{Component: "collector", Name: "my-agent-collector"},
				{Component: "ingestion-docs_sync", Name: "my-agent-ingestion-docs-sync", Schedule: "*/15 * * * *"},
			},
			want: []ingestionJob{
				{name: "docs_sync", schedule: "*/15 * * * *"},
				{name: "metrics_rollup", schedule: "0 9 * * 1"},
			},
		},
		{
			name: "a job with no cron is still triggerable",
			workloads: []workloadDetail{
				{Component: "ingestion-on_demand", Name: "my-agent-ingestion-on-demand"},
			},
			want: []ingestionJob{{name: "on_demand"}},
		},
		{
			name: "an agent with no ingestion yields none",
			workloads: []workloadDetail{
				{Component: "agent", Name: "my-agent"},
			},
			want: []ingestionJob{},
		},
		{
			name: "a component merely containing the prefix is not a job",
			workloads: []workloadDetail{
				{Component: "pre-ingestion-hook", Name: "my-agent-pre-ingestion-hook"},
			},
			want: []ingestionJob{},
		},
		{
			name: "manual jobs join the scheduled ones, sorted, with no schedule",
			workloads: []workloadDetail{
				{Component: "ingestion-docs_sync", Name: "my-agent-ingestion-docs-sync", Schedule: "*/15 * * * *"},
			},
			manual: []string{"report_now", "backfill"},
			want: []ingestionJob{
				{name: "backfill"},
				{name: "docs_sync", schedule: "*/15 * * * *"},
				{name: "report_now"},
			},
		},
		{
			name: "a manual job that already ran is listed once",
			workloads: []workloadDetail{
				{Component: "ingestion-report_now", Name: "my-agent-ingestion-report-now"},
			},
			manual: []string{"report_now"},
			want:   []ingestionJob{{name: "report_now"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ingestionJobsFromWorkloads(tc.workloads, tc.manual))
		})
	}
}

func TestIngestionJobNames(t *testing.T) {
	jobs := []ingestionJob{{name: "docs_sync"}, {name: "metrics_rollup"}}

	assert.Equal(t, []string{"docs_sync", "metrics_rollup"}, ingestionJobNames(jobs))
}

func TestAgentTriggerArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "no job lists them", args: nil},
		{name: "one job", args: []string{"docs_sync"}},
		{
			name:    "a second positional is rejected",
			args:    []string{"docs_sync", "metrics_rollup"},
			wantErr: errAgentUnexpectedArgument("metrics_rollup"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := agentTriggerArgs(nil, tc.args)
			if tc.wantErr != nil {
				assert.EqualError(t, err, tc.wantErr.Error())
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestRunAgentTriggerJobSurface(t *testing.T) {
	deployment := map[string]any{
		"id":           "dep-abc-123",
		"name":         "my-bp",
		"display_name": "my-agent",
		"status":       "active",
	}

	cases := []struct {
		name      string
		workloads []any
		manual    []string
		runtime   int
		args      []string
		wantErr   error
		wantOut   string
		wantWarn  string
	}{
		{
			name: "listing prints the jobs header",
			workloads: []any{
				map[string]any{"name": "my-agent-agent", "component": "agent"},
				map[string]any{"name": "my-agent-ingestion-docs-sync", "component": "ingestion-docs_sync", "schedule": "*/15 * * * *"},
			},
			wantOut: msgAgentJobsHeader("my-agent"),
		},
		{
			name:      "an agent that runs none says so",
			workloads: []any{map[string]any{"name": "my-agent-agent", "component": "agent"}},
			wantErr:   errAgentNoJobs("my-agent"),
		},
		{
			name: "an unmatched name lists what is available",
			workloads: []any{
				map[string]any{"name": "my-agent-ingestion-docs-sync", "component": "ingestion-docs_sync"},
			},
			args:    []string{"nightly"},
			wantErr: errAgentUnknownJob("nightly", []string{"docs_sync"}),
		},
		{
			name: "a failed runtime read still lists the scheduled jobs",
			workloads: []any{
				map[string]any{"name": "my-agent-ingestion-docs-sync", "component": "ingestion-docs_sync", "schedule": "*/15 * * * *"},
			},
			runtime:  http.StatusInternalServerError,
			wantOut:  msgAgentJobsHeader("my-agent"),
			wantWarn: msgAgentManualJobsUnlisted(errors.New("runtime unavailable")),
		},
		{
			name:      "a failed runtime read with no scheduled jobs reports the failure",
			workloads: []any{map[string]any{"name": "my-agent-agent", "component": "agent"}},
			runtime:   http.StatusInternalServerError,
			wantErr:   errAgentFetchingRuntime(errors.New("runtime unavailable")),
		},
		{
			name: "an unmatched name after a failed runtime read says manual jobs were not listed",
			workloads: []any{
				map[string]any{"name": "my-agent-ingestion-docs-sync", "component": "ingestion-docs_sync"},
			},
			runtime: http.StatusInternalServerError,
			args:    []string{"report_now"},
			wantErr: errAgentUnknownJobRuntimeUnread("report_now", []string{"docs_sync"}, errors.New("runtime unavailable")),
		},
		{
			name:      "an agent with only a manual job lists it",
			workloads: []any{map[string]any{"name": "my-agent-agent", "component": "agent"}},
			manual:    []string{"report_now"},
			wantOut:   "report_now",
		},
		{
			name:      "an unmatched name also offers the manual jobs",
			workloads: []any{map[string]any{"name": "my-agent-agent", "component": "agent"}},
			manual:    []string{"report_now"},
			args:      []string{"nightly"},
			wantErr:   errAgentUnknownJob("nightly", []string{"report_now"}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupAgentTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/deployments/dep-abc-123/runtime") {
					if tc.runtime != 0 {
						jsonHandler(tc.runtime, map[string]any{"error": "runtime unavailable", "code": "RUNTIME_UNAVAILABLE"})(w, r)
						return
					}
					jsonHandler(http.StatusOK, map[string]any{
						"runtime": map[string]any{"manual_ingestions": tc.manual},
					})(w, r)
					return
				}
				if strings.Contains(r.URL.Path, "/deployments/dep-abc-123") {
					jsonHandler(http.StatusOK, map[string]any{
						"deployment": map[string]any{"id": "dep-abc-123", "workloads": tc.workloads},
					})(w, r)
					return
				}
				jsonHandler(http.StatusOK, map[string]any{"deployments": []any{deployment}, "count": 1})(w, r)
			}))

			buf := &bytes.Buffer{}
			agentTriggerCmd.SetOut(buf)
			errBuf := &bytes.Buffer{}
			agentTriggerCmd.SetErr(errBuf)
			agentTriggerCmd.SetContext(context.Background())
			setAgentTargetName(t, agentTriggerCmd, "my-agent")

			err := runAgentTrigger(agentTriggerCmd, tc.args)
			if tc.wantErr != nil {
				require.EqualError(t, err, tc.wantErr.Error())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, buf.String(), tc.wantOut, "the listing must name jobs, not ingestion jobs")
			if tc.wantWarn == "" {
				assert.Empty(t, errBuf.String())
			} else {
				assert.Contains(t, errBuf.String(), tc.wantWarn)
			}
		})
	}
}
